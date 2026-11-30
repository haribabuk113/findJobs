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

// SubscriptionRepository is the PostgreSQL adapter for candidate premium subscriptions.
type SubscriptionRepository struct {
	pool *pgxpool.Pool
}

// NewSubscriptionRepository creates the PostgreSQL adapter for subscriptions.
func NewSubscriptionRepository(pool *pgxpool.Pool) ports.SubscriptionRepository {
	return &SubscriptionRepository{pool: pool}
}

func (r *SubscriptionRepository) Create(ctx context.Context, s *admin.Subscription) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if uuid.Validate(s.UserID) != nil {
		return &admin.ValidationError{Field: "user_id", Message: "invalid user ID"}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := lockAuditActor(ctx, tx, s.CreatedBy); err != nil {
		return err
	}
	created := *s
	err = tx.QueryRow(ctx, `INSERT INTO subscriptions (user_id, duration_days, expires_at, status, created_by)
		SELECT id, $2::int, NOW() + $2::int * INTERVAL '24 hours', COALESCE(NULLIF($3, ''), 'active'), NULLIF($4, '')::uuid
		FROM users WHERE id = $1 AND status <> 'deleted'
		RETURNING id, started_at, expires_at, status, created_at`, s.UserID, s.DurationDays, s.Status, s.CreatedBy).
		Scan(&created.ID, &created.StartedAt, &created.ExpiresAt, &created.Status, &created.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return &admin.NotFoundError{Message: "user not found"}
	}
	if err != nil {
		return err
	}
	if err := insertAudit(ctx, tx, &admin.AuditLog{
		ActorID: s.CreatedBy, ActorType: admin.ActorAdmin, Action: "subscription.created",
		TargetID: created.ID, TargetType: admin.TargetSubscription,
		Changes: map[string]any{"user_id": s.UserID, "duration_days": s.DurationDays, "status": created.Status},
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	*s = created
	return nil
}

func (r *SubscriptionRepository) Extend(ctx context.Context, id, actorID string, durationDays int) error {
	if uuid.Validate(id) != nil {
		return &admin.ValidationError{Field: "id", Message: "invalid subscription ID"}
	}
	if durationDays < 1 || durationDays > 365 {
		return &admin.ValidationError{Field: "duration_days", Message: "duration_days must be between 1 and 365"}
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := lockAuditActor(ctx, tx, actorID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE subscriptions
		SET expires_at = expires_at + $2::int * INTERVAL '24 hours', duration_days = duration_days + $2::int
		WHERE id = $1 AND status = 'active' AND expires_at > NOW()`, id, durationDays)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM subscriptions WHERE id = $1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return &admin.NotFoundError{Message: "subscription not found"}
		}
		return &admin.ConflictError{Message: "only active subscriptions can be extended"}
	}
	if err := insertAudit(ctx, tx, &admin.AuditLog{
		ActorID: actorID, ActorType: admin.ActorAdmin, Action: "subscription.extended",
		TargetID: id, TargetType: admin.TargetSubscription, Changes: map[string]any{"duration_days": durationDays},
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *SubscriptionRepository) ListByUser(ctx context.Context, userID string, page, pageSize int) (*admin.SubscriptionPage, error) {
	if userID != "" && uuid.Validate(userID) != nil {
		return nil, &admin.ValidationError{Field: "user_id", Message: "invalid user ID"}
	}
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}

	const from = `FROM subscriptions WHERE $1 = '' OR user_id = NULLIF($1, '')::uuid`
	rows, err := r.pool.Query(ctx, `SELECT id, user_id, duration_days, started_at, expires_at, status,
		COALESCE(created_by::text, ''), created_at, COUNT(*) OVER() `+from+`
		ORDER BY started_at DESC, id DESC LIMIT $2 OFFSET $3`, userID, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := &admin.SubscriptionPage{Subscriptions: []admin.Subscription{}, Page: page, PageSize: pageSize}
	for rows.Next() {
		var sub admin.Subscription
		if err := rows.Scan(&sub.ID, &sub.UserID, &sub.DurationDays, &sub.StartedAt, &sub.ExpiresAt, &sub.Status,
			&sub.CreatedBy, &sub.CreatedAt, &result.Total); err != nil {
			return nil, err
		}
		result.Subscriptions = append(result.Subscriptions, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result.Subscriptions) == 0 && page > 1 {
		err = r.pool.QueryRow(ctx, `SELECT COUNT(*) `+from, userID).Scan(&result.Total)
	}
	return result, err
}

func (r *SubscriptionRepository) ExpireSubscriptions(ctx context.Context) ([]string, error) {
	rows, err := r.pool.Query(ctx, `
		WITH expired AS (
			UPDATE subscriptions SET status = 'expired' WHERE status = 'active' AND expires_at <= NOW()
			RETURNING user_id
		)
		SELECT DISTINCT user_id::text FROM expired e
		WHERE NOT EXISTS (SELECT 1 FROM subscriptions s
			WHERE s.user_id = e.user_id AND s.status = 'active' AND s.expires_at > NOW())`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
