package postgres

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"findJobs/internal/domain/admin"
	"findJobs/internal/ports"
)

// JobReportRepository is the PostgreSQL adapter for job reports / moderation.
type JobReportRepository struct {
	pool *pgxpool.Pool
}

// NewJobReportRepository creates the PostgreSQL adapter for job reports.
func NewJobReportRepository(pool *pgxpool.Pool) ports.JobReportRepository {
	return &JobReportRepository{pool: pool}
}

func (r *JobReportRepository) Create(ctx context.Context, rep *admin.JobReport) error {
	const query = `
		INSERT INTO job_reports (job_id, reporter_id, reason)
		VALUES ($1, NULLIF($2, '')::uuid, $3)
		RETURNING id, status, created_at`
	return r.pool.QueryRow(ctx, query, rep.JobID, rep.ReporterID, rep.Reason).
		Scan(&rep.ID, &rep.Status, &rep.CreatedAt)
}

const reportFields = `id, job_id, COALESCE(reporter_id::text, ''), reason, status,
	COALESCE(moderation_note, ''), created_at, resolved_at`

func (r *JobReportRepository) List(ctx context.Context, status string, page, pageSize int) (*admin.JobReportPage, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	if status != "" && status != admin.ReportNew && status != admin.ReportAcknowledged && status != admin.ReportResolved {
		return nil, &admin.ValidationError{Field: "status", Message: "status must be new, acknowledged or resolved"}
	}

	const from = `FROM job_reports WHERE $1 = '' OR status = $1`
	rows, err := r.pool.Query(ctx, `SELECT `+reportFields+`, COUNT(*) OVER() `+from+`
		ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`, status, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := &admin.JobReportPage{Reports: []admin.JobReport{}, Page: page, PageSize: pageSize}
	for rows.Next() {
		var report admin.JobReport
		if err := rows.Scan(&report.ID, &report.JobID, &report.ReporterID, &report.Reason, &report.Status,
			&report.ModerationNote, &report.CreatedAt, &report.ResolvedAt, &result.Total); err != nil {
			return nil, err
		}
		result.Reports = append(result.Reports, report)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result.Reports) == 0 && page > 1 {
		err = r.pool.QueryRow(ctx, `SELECT COUNT(*) `+from, status).Scan(&result.Total)
	}
	return result, err
}

func (r *JobReportRepository) Resolve(ctx context.Context, id, moderatorID string, reject bool, note string) (*admin.JobReport, error) {
	if uuid.Validate(id) != nil {
		return nil, &admin.ValidationError{Field: "id", Message: "invalid report ID"}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if err := lockAuditActor(ctx, tx, moderatorID); err != nil {
		return nil, err
	}
	var report admin.JobReport
	err = tx.QueryRow(ctx, `UPDATE job_reports SET status = 'resolved', moderation_note = $1, resolved_at = NOW()
		WHERE id = $2 RETURNING `+reportFields, note, id).
		Scan(&report.ID, &report.JobID, &report.ReporterID, &report.Reason, &report.Status, &report.ModerationNote,
			&report.CreatedAt, &report.ResolvedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &admin.NotFoundError{Message: "report not found"}
	}
	if err != nil {
		return nil, err
	}
	if reject {
		if _, err := tx.Exec(ctx, `UPDATE jobs SET is_visible = FALSE WHERE id = $1`, report.JobID); err != nil {
			return nil, err
		}
	}
	if err := insertAudit(ctx, tx, &admin.AuditLog{
		ActorID: moderatorID, ActorType: admin.ActorAdmin, Action: "report.resolved",
		TargetID: id, TargetType: admin.TargetReport,
		Changes: map[string]any{"job_id": report.JobID, "reject": reject},
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &report, nil
}
