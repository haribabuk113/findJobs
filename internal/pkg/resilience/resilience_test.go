package resilience

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDoKeepsContextUntilResponseBodyCloses(t *testing.T) {
	sendBody := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case <-sendBody:
			if _, err := io.WriteString(w, "complete"); err != nil {
				return
			}
		case <-r.Context().Done():
		}
	}))
	defer server.Close()

	ctx := t.Context()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Do(ctx, server.Client(), req, NewCircuitBreaker(5, time.Second, 1), &RetryConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	close(sendBody)
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil || string(body) != "complete" {
		t.Fatalf("body %q, read error %v, close error %v", body, readErr, closeErr)
	}
}
