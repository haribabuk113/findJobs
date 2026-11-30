package postgres

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"time"

	"findJobs/internal/pkg/config"
	"findJobs/internal/pkg/logger"
	"findJobs/internal/telemetry"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

var pool *pgxpool.Pool

const statementTimeoutParam = "statement_timeout"

// New creates a new PostgreSQL connection pool using the provided configuration.
// It validates the connection by pinging the database before returning.
// Returns the pool on success, or an error if connection fails.
func New(cfg *config.Config) (*pgxpool.Pool, error) {
	dsn := fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		cfg.Database.Host,
		cfg.Database.Port,
		cfg.Database.Username,
		cfg.Database.Password,
		cfg.Database.DBName,
		cfg.Database.SSLMode,
	)

	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to parse postgres config: %w", err)
	}

	maxConns := cfg.Database.MaxConns
	if maxConns < 1 || maxConns > math.MaxInt32 {
		return nil, fmt.Errorf("DB_MAX_CONNS must be 1 to %d, got %d", math.MaxInt32, maxConns)
	}
	minConns := cfg.Database.MinConns
	if minConns < 0 || minConns > math.MaxInt32 || minConns > maxConns {
		return nil, fmt.Errorf("DB_MIN_CONNS must be 0 to DB_MAX_CONNS (%d), got %d", maxConns, minConns)
	}
	poolConfig.MaxConns = int32(maxConns)
	poolConfig.MinConns = int32(minConns)
	poolConfig.MaxConnLifetime = cfg.Database.ConnMaxLifetime
	// Server-side backstop: a slow query or a long lock wait can't hold a
	// connection past this, even when no request context is cancelled.
	poolConfig.ConnConfig.RuntimeParams[statementTimeoutParam] = fmt.Sprint(cfg.Database.StatementTimeout.Milliseconds())

	// Record query latency and errors in the shared metrics collector.
	telemetry.ConfigureTracer(poolConfig, telemetry.GetMetrics(), logger.Get())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	newPool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create postgres pool: %w", err)
	}

	// Verify the connection works
	if err := newPool.Ping(ctx); err != nil {
		newPool.Close()
		return nil, fmt.Errorf("failed to ping postgres: %w", err)
	}

	// Store the pool in the package-level variable for the Get() function
	pool = newPool

	return newPool, nil
}

// Migrate applies pending migrations from fsys. A Postgres advisory lock
// serialises concurrent starts, so only one instance migrates at a time.
// Migrations use their own connections without the pool's statement_timeout,
// so a long index build isn't cancelled halfway.
func Migrate(ctx context.Context, db *pgxpool.Pool, fsys fs.FS) error {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("failed to create migration lock: %w", err)
	}
	connConfig := db.Config().ConnConfig
	delete(connConfig.RuntimeParams, statementTimeoutParam)
	sqlDB := stdlib.OpenDB(*connConfig)
	defer func() {
		if err := sqlDB.Close(); err != nil {
			log := logger.Get()
			log.Warn().Err(err).Msg("could not close migration database")
		}
	}()

	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("failed to create migration provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("failed to apply migrations: %w", err)
	}
	return nil
}

// Get returns the global PostgreSQL connection pool.
// It panics if the pool has not been initialized via New().
func Get() *pgxpool.Pool {
	if pool == nil {
		panic("postgres pool not initialized - call postgres.New(cfg) first")
	}
	return pool
}

// Close closes the PostgreSQL connection pool and releases all resources.
func Close() {
	if pool != nil {
		pool.Close()
		pool = nil
	}
}
