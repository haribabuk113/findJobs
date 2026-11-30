package scheduler

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"findJobs/internal/pkg/background"
)

func TestNextRun(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, ist)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct{ now, want string }{
		{"2026-10-29 00:10", "2026-10-29 00:20"}, // later today
		{"2026-10-29 00:20", "2026-10-30 00:20"}, // exactly now: tomorrow, never twice
		{"2026-10-29 18:00", "2026-10-30 00:20"},
		{"2026-12-31 23:59", "2027-01-01 00:20"}, // year end
	} {
		if got := nextRun(at(tc.now), 0, 20); !got.Equal(at(tc.want)) {
			t.Errorf("after %s: got %s, want %s", tc.now, got.In(ist), tc.want)
		}
	}
	// The host's zone doesn't matter: 18:50 UTC is 00:20 IST the next day.
	utc := time.Date(2026, 10, 28, 18, 0, 0, 0, time.UTC)
	if got := nextRun(utc, 0, 20); !got.Equal(time.Date(2026, 10, 28, 18, 50, 0, 0, time.UTC)) {
		t.Errorf("from UTC: %s", got.UTC())
	}
}

func TestScheduledLockDoesNotConsumeWorkloadConnection(t *testing.T) {
	dsn := os.Getenv("POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("requires POSTGRES_TEST_DSN")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns, cfg.MinConns = 1, 0
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}

	first := New(background.New(), pool)
	second := New(background.New(), pool)
	name := "test-" + uuid.NewString()
	runs := 0
	work := func(ctx context.Context) error {
		runs++
		return pool.Ping(ctx)
	}
	first.runLocked(ctx, name, func(ctx context.Context) error {
		second.runLocked(ctx, name, work)
		err := work(ctx)
		if err != nil {
			t.Error(err)
		}
		return err
	})
	if runs != 1 {
		t.Fatalf("overlapping schedulers ran the job %d times, want 1", runs)
	}
	second.runLocked(ctx, name, work)
	if runs != 2 {
		t.Fatalf("after releasing the advisory lock, ran %d times, want 2", runs)
	}
}
