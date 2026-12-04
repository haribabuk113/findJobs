package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"findJobs/internal/application/routers"
	"findJobs/internal/pkg/background"
	"findJobs/internal/pkg/config"
	"findJobs/internal/pkg/logger"
	postgrefacade "findJobs/internal/pkg/postgres"
	"findJobs/internal/pkg/redis"
	"findJobs/internal/pkg/resilience"
	"findJobs/migrations"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

//go:generate go run github.com/swaggo/swag/cmd/swag@v1.16.4 init -q -g main.go -d .,../internal/adapters,../internal/domain/account,../internal/domain/admin,../internal/domain/applications,../internal/domain/auth,../internal/domain/companies,../internal/domain/jobs,../internal/domain/payments,../internal/domain/profiles,../internal/domain/reference,../internal/domain/settings,../internal/domain/stats,../internal/ports,../internal/telemetry --parseInternal --outputTypes json,yaml -o ../docs/swagger

// main wires and starts the API. The lines below are the swag API header.
//
//	@title						Referise Backend API
//	@version					1.1.0
//	@BasePath					/
//	@securityDefinitions.apikey	sessionCookie
//	@in							header
//	@name						Cookie
//	@description				Send the portal session cookie as jp_session=<session ID>. In a browser, use the cookie set by login.
func main() {
	if err := run(); err != nil {
		log := logger.Get()
		log.Fatal().Err(err).Msg("API server failed")
	}
}

func run() error {
	log := logger.Get()

	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to load IST timezone")
	}
	time.Local = ist

	// Load application configuration
	cfg, err := config.Load()
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to load configuration")
	}
	var http3TLS *tls.Config
	if cfg.Server.HTTP3CertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.Server.HTTP3CertFile, cfg.Server.HTTP3KeyFile)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to load HTTP/3 TLS certificate and key")
		}
		http3TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}
	}

	// Configure shared resilience defaults (circuit breakers + retries) from env
	resilience.SetDefaultConfig(cfg.Resilience)

	// Initialize PostgreSQL connection pool
	db, err := postgrefacade.New(cfg)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to initialize PostgreSQL connection pool")
	}
	defer postgrefacade.Close()

	if err := postgrefacade.Migrate(context.Background(), db, migrations.FS); err != nil {
		log.Fatal().Err(err).Msg("Failed to apply database migrations")
	}

	rdb, err := redis.New(cfg)
	if err != nil {
		// Not fatal: session lookups fall through to Postgres until Redis is back.
		log.Warn().Err(err).Msg("Redis unavailable at startup; continuing without session cache")
	} else {
		defer redis.Close()
	}

	log.Info().Msg("PostgreSQL and Redis connection pools initialized successfully")

	host := strings.Trim(cfg.Server.Host, "[]")
	addr := net.JoinHostPort(host, cfg.Server.Port)
	listener, packetConn, err := listenAPI(addr, http3TLS != nil)
	if err != nil {
		return err
	}
	defer listener.Close()
	if packetConn != nil {
		defer packetConn.Close()
	}
	bg := background.New()
	routes, err := routers.InitRoutes(cfg, db, rdb, bg)

	if err != nil {
		log.Fatal().Err(err).Msg("Failed to initialize routes")
	}

	// Start server
	server := &http.Server{
		Addr:         addr,
		Handler:      routes,
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
		IdleTimeout:  60 * time.Second,
	}

	stop, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	return serveAPI(stop, server, listener, packetConn, http3TLS, cfg.Server.ShutdownTimeout, bg)
}

func listenAPI(addr string, enableHTTP3 bool) (net.Listener, net.PacketConn, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen for HTTP on %s: %w", addr, err)
	}
	if !enableHTTP3 {
		return listener, nil, nil
	}

	// Reuse the TCP port, including when SERVER_PORT=0 selects it dynamically.
	host, _, _ := net.SplitHostPort(addr)
	udpAddr := net.JoinHostPort(host, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	packetConn, err := net.ListenPacket("udp", udpAddr)
	if err != nil {
		_ = listener.Close()
		return nil, nil, fmt.Errorf("listen for HTTP/3 on %s: %w", udpAddr, err)
	}
	return listener, packetConn, nil
}

func serveAPI(stop context.Context, server *http.Server, listener net.Listener, packetConn net.PacketConn, http3TLS *tls.Config, shutdownTimeout time.Duration, bg *background.Group) error {
	log := logger.Get()
	serveErrors := make(chan error, 2)
	log.Info().Str("addr", listener.Addr().String()).Msg("HTTP server starting")
	go func() { serveErrors <- server.Serve(listener) }()

	var quicServer *http3.Server
	if packetConn != nil {
		quicServer = newHTTP3Server(server, http3TLS)
		log.Info().Str("addr", packetConn.LocalAddr().String()).Msg("HTTP/3 server starting")
		go func() { serveErrors <- quicServer.Serve(packetConn) }()
	}

	var serveErr error
	select {
	case <-stop.Done():
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
	}
	log.Info().Msg("Shutting down server...")

	// Order matters: finish in-flight requests (they may start background
	// work), then stop the background work, and only then let the deferred
	// closes shut the Redis and Postgres pools. All within SERVER_SHUTDOWN_TIMEOUT.
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	var quicShutdown chan error
	if quicServer != nil {
		quicShutdown = make(chan error, 1)
		go func() { quicShutdown <- quicServer.Shutdown(ctx) }()
	}
	if err := server.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("HTTP server didn't drain in time; open requests were cut off")
		_ = server.Close()
	}
	if quicShutdown != nil {
		select {
		case err := <-quicShutdown:
			if err != nil {
				log.Error().Err(err).Msg("HTTP/3 server didn't drain in time")
			}
		case <-ctx.Done():
			// Close the UDP socket even if a handler is still unwinding.
			_ = packetConn.Close()
			log.Error().Err(ctx.Err()).Msg("HTTP/3 server didn't drain in time")
		}
	}
	deadline, _ := ctx.Deadline()
	if !bg.Stop(max(0, time.Until(deadline))) {
		log.Error().Msg("Background work still running at the shutdown deadline")
	}

	log.Info().Msg("API shutdown finished")
	return serveErr
}

func newHTTP3Server(server *http.Server, tlsConfig *tls.Config) *http3.Server {
	return &http3.Server{
		TLSConfig: tlsConfig,
		// Disable replayable early data for the shared API routes.
		QUICConfig:        &quic.Config{MaxIdleTimeout: server.IdleTimeout, Allow0RTT: false},
		IdleTimeout:       server.IdleTimeout,
		MaxHeaderBytes:    server.MaxHeaderBytes,
		ReadHeaderTimeout: server.ReadTimeout,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			controller := http.NewResponseController(w)
			now := time.Now()
			if server.ReadTimeout > 0 {
				_ = controller.SetReadDeadline(now.Add(server.ReadTimeout))
			}
			if server.WriteTimeout > 0 {
				_ = controller.SetWriteDeadline(now.Add(server.WriteTimeout))
			}
			server.Handler.ServeHTTP(w, r)
		}),
	}
}
