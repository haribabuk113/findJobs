package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"findJobs/internal/domain/admin"
	"findJobs/internal/ports"
)

// AuditRepository is the PostgreSQL adapter for the God Mode audit trail.
type AuditRepository struct {
	pool *pgxpool.Pool
}

// NewAuditRepository creates the PostgreSQL adapter for the audit log.
func NewAuditRepository(pool *pgxpool.Pool) ports.AuditRepository {
	return &AuditRepository{pool: pool}
}

func (r *AuditRepository) Append(ctx context.Context, a *admin.AuditLog) error {
	return insertAudit(ctx, r.pool, a)
}

// lockAuditActor matches account deletion's user-before-resource lock order.
// The audit insert still enforces the actor foreign key at the end of the transaction.
func lockAuditActor(ctx context.Context, tx pgx.Tx, actorID string) error {
	_, err := tx.Exec(ctx, `SELECT id FROM users WHERE id = NULLIF($1, '')::uuid FOR KEY SHARE`, actorID)
	return err
}

func insertAudit(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, a *admin.AuditLog) error {
	_, err := db.Exec(ctx, `
		INSERT INTO audit_log (actor_id, actor_type, action, target_id, target_type, changes_json)
		VALUES (NULLIF($1, '')::uuid, $2, $3, $4, $5, $6)`,
		a.ActorID, a.ActorType, a.Action, a.TargetID, a.TargetType, a.Changes)
	return err
}

func (r *AuditRepository) List(ctx context.Context, limit int) ([]admin.AuditLog, error) {
	limit = min(max(limit, 0), 100)
	rows, err := r.pool.Query(ctx, `
		SELECT id, COALESCE(actor_id::text, ''), actor_type, action, target_id, target_type, changes_json, created_at
		FROM audit_log ORDER BY created_at DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[admin.AuditLog])
}
