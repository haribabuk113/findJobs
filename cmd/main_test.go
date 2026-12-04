package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"findJobs/internal/pkg/background"

	"github.com/quic-go/quic-go/http3"
)

func TestHTTP3UsesConfiguredReadTimeoutForHeaders(t *testing.T) {
	server := &http.Server{ReadTimeout: 3 * time.Second}
	if got := newHTTP3Server(server, nil).ReadHeaderTimeout; got != server.ReadTimeout {
		t.Fatalf("HTTP/3 header timeout = %v, want %v", got, server.ReadTimeout)
	}
}

func TestAPIListensOnTCPAndHTTP3(t *testing.T) {
	certServer := httptest.NewTLSServer(nil)
	certServer.Close()
	rootCAs := x509.NewCertPool()
	rootCAs.AddCert(certServer.Certificate())
	serverTLS := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: certServer.TLS.Certificates}

	tcp, udp, err := listenAPI("127.0.0.1:0", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcp.Close() })
	t.Cleanup(func() { _ = udp.Close() })
	if tcp.Addr().String() != udp.LocalAddr().String() {
		t.Fatalf("TCP address %s and UDP address %s differ", tcp.Addr(), udp.LocalAddr())
	}
	server := &http.Server{
		ReadTimeout: time.Second, WriteTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ProtoMajor == 3 && (r.TLS == nil || r.TLS.Version != tls.VersionTLS13) {
				http.Error(w, "missing HTTP/3 TLS state", http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, r.URL.Path)
		}),
	}
	stop, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveAPI(stop, server, tcp, udp, serverTLS, time.Second, background.New()) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("API did not stop")
		}
	})

	tcpClient := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(tcpClient.CloseIdleConnections)
	quicTransport := &http3.Transport{TLSClientConfig: &tls.Config{RootCAs: rootCAs, MinVersion: tls.VersionTLS13}}
	t.Cleanup(func() { _ = quicTransport.Close() })
	quicClient := &http.Client{Transport: quicTransport, Timeout: 5 * time.Second}
	for _, tc := range []struct {
		client *http.Client
		scheme string
		major  int
	}{
		{tcpClient, "http", 1},
		{quicClient, "https", 3},
	} {
		t.Run(tc.scheme, func(t *testing.T) {
			resp, err := tc.client.Get(tc.scheme + "://" + tcp.Addr().String() + "/healthz")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.ProtoMajor != tc.major || resp.StatusCode != http.StatusOK || string(body) != "/healthz" {
				t.Fatalf("received %s %s with body %q, want HTTP/%d 200 and /healthz", resp.Proto, resp.Status, body, tc.major)
			}
		})
	}
}
