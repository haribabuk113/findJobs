package telemetry

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"
)

func TestPostgresTracerExportsQueryDuration(t *testing.T) {
	metrics := newMetrics(nil)
	tracer := NewPostgresTracer(metrics, zerolog.Nop())
	ctx := tracer.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})

	hist := metrics.snapshot().pgLatency["SELECT"]
	if hist == nil || hist.total != 1 || hist.sum < 0 || hist.sum >= 60 {
		t.Fatalf("unexpected query duration histogram: %+v", hist)
	}
	recorder := httptest.NewRecorder()
	request, _ := gin.CreateTestContext(recorder)
	metrics.Handler()(request)
	if !strings.Contains(recorder.Body.String(), "pg_query_duration_seconds_bucket{type=\"SELECT\",le=\"+Inf\"} 1") {
		t.Fatalf("missing query duration series")
	}
}
