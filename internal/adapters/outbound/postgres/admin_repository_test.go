package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"findJobs/internal/domain/admin"
	"findJobs/internal/domain/companies"
	"findJobs/internal/ports"
)

func testAdminActor(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	actor := testUser(t, pool, "admin-"+uuid.NewString()[:8])
	t.Cleanup(func() {
		ctx := context.Background()
		tx, err := pool.Begin(ctx)
		if err == nil {
			defer tx.Rollback(ctx)
			// As with account-event tests, only fixture cleanup bypasses the audit trigger.
			_, err = tx.Exec(ctx, `SET LOCAL session_replication_role = replica`)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `DELETE FROM audit_log WHERE actor_id = $1`, actor)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			t.Errorf("clean up test audit rows: %v", err)
		}
	})
	return actor
}

func TestAdminCompanyAndReportLifecycle(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	actor := testAdminActor(t, pool)
	candidate := testUser(t, pool, "candidate-"+uuid.NewString()[:8])
	repo := NewCompanyRepository(pool)
	slug := "admin-" + uuid.NewString()[:8]
	company, err := repo.Create(ctx, testCompanyInput(t, slug), "IN", actor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM companies WHERE id = $1`, company.ID) })

	page, err := repo.AdminListCompanies(ctx, slug, 1, 20)
	if err != nil || page.Total != 1 || len(page.Companies) != 1 || page.Companies[0].ID != company.ID {
		t.Fatalf("company search: %+v, %v", page, err)
	}
	page, err = repo.AdminListCompanies(ctx, slug, 2, 20)
	if err != nil || page.Total != 1 || len(page.Companies) != 0 {
		t.Fatalf("past-end company search: %+v, %v", page, err)
	}
	tagline := "new tagline"
	updated, err := repo.AdminPatchCompany(ctx, slug, actor, &ports.CompanyAdminPatch{Tagline: &tagline})
	if err != nil || updated.Tagline != tagline || updated.Name != company.Name || updated.Website != company.Website || len(updated.Members) != 1 {
		t.Fatalf("partial company patch: %+v, %v", updated, err)
	}
	if err := repo.AdminSetMemberDecision(ctx, slug, actor, actor, &ports.MemberAdminDecision{
		Role: companies.RoleEmployee, Status: companies.StatusPast,
	}); !companies.IsConflict(err) {
		t.Fatalf("platform admin must preserve the sole current company admin, got %v", err)
	}
	if err := repo.RequestMembership(ctx, company.ID, candidate, "Employee", nil); err != nil {
		t.Fatal(err)
	}
	if err := repo.AdminSetMemberDecision(ctx, slug, actor, candidate, &ports.MemberAdminDecision{
		Role: companies.RoleHR, Status: companies.StatusCurrent,
	}); err != nil {
		t.Fatal(err)
	}

	job := "admin-job-" + uuid.NewString()[:8]
	_, err = pool.Exec(ctx, `INSERT INTO jobs (id, title, tier, application, share_hash, recruiter_id, company_id, is_visible)
		VALUES ($1::text, 'Company job', 'Premium', 'Easy apply', $1::text, $2, $3, TRUE)`, job, actor, company.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM jobs WHERE id = $1`, job) })
	if _, err := pool.Exec(ctx, `INSERT INTO applications (user_id, job_id) VALUES ($1, $2)`, candidate, job); err != nil {
		t.Fatal(err)
	}
	reports := NewJobReportRepository(pool)
	report := &admin.JobReport{JobID: job, Reason: "wrong listing"}
	if err := reports.Create(ctx, report); err != nil {
		t.Fatal(err)
	}
	list, err := reports.List(ctx, "", 1, 100)
	if err != nil || !slices.ContainsFunc(list.Reports, func(got admin.JobReport) bool {
		return got.ID == report.ID && got.ReporterID == "" && got.ModerationNote == ""
	}) {
		t.Fatalf("unfiltered report with nullable fields missing: %+v, %v", list, err)
	}

	if _, err := reports.Resolve(ctx, report.ID, uuid.NewString(), true, "rejected"); err == nil {
		t.Fatal("expected an audit foreign-key error for the nonexistent moderator")
	}
	var reportStatus string
	var visible bool
	if err := pool.QueryRow(ctx, `SELECT r.status, j.is_visible FROM job_reports r JOIN jobs j ON j.id = r.job_id
		WHERE r.id = $1`, report.ID).Scan(&reportStatus, &visible); err != nil || reportStatus != admin.ReportNew || !visible {
		t.Fatalf("moderation must roll back when the audit insert fails: %s, %t, %v", reportStatus, visible, err)
	}
	resolved, err := reports.Resolve(ctx, report.ID, actor, true, "rejected")
	if err != nil || resolved.Status != admin.ReportResolved || resolved.ModerationNote != "rejected" {
		t.Fatalf("resolved report: %+v, %v", resolved, err)
	}
	if err := pool.QueryRow(ctx, `SELECT is_visible FROM jobs WHERE id = $1`, job).Scan(&visible); err != nil || visible {
		t.Fatalf("rejected job remained visible: %t, %v", visible, err)
	}

	if err := repo.AdminDeleteCompany(ctx, slug, actor); err != nil {
		t.Fatal(err)
	}
	var deleted bool
	var jobStatus, applicationStatus string
	if err := pool.QueryRow(ctx, `SELECT c.deleted_at IS NOT NULL, j.status, a.status
		FROM companies c JOIN jobs j ON j.company_id = c.id JOIN applications a ON a.job_id = j.id
		WHERE c.id = $1 AND a.user_id = $2`, company.ID, candidate).Scan(&deleted, &jobStatus, &applicationStatus); err != nil ||
		!deleted || jobStatus != "closed" || applicationStatus != "cancelled" {
		t.Fatalf("company and dependents: %t, %s, %s, %v", deleted, jobStatus, applicationStatus, err)
	}
	if _, err := repo.AdminGetCompany(ctx, slug); !admin.IsNotFound(err) {
		t.Fatalf("deleted company should leave admin reads, got %v", err)
	}
	if err := repo.RequestMembership(ctx, company.ID, candidate, "Employee", nil); !companies.IsNotFound(err) {
		t.Fatalf("deleted company must reject membership claims, got %v", err)
	}
	audit, err := NewAuditRepository(pool).List(ctx, 100)
	if err != nil || !slices.ContainsFunc(audit, func(row admin.AuditLog) bool {
		return row.ActorID == actor && row.TargetID == report.ID && row.Action == "report.resolved"
	}) {
		t.Fatalf("missing audited moderation: %+v, %v", audit, err)
	}
}

func TestAdminSubscriptionLifecycle(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	actor := testAdminActor(t, pool)
	candidate := testUser(t, pool, "candidate-"+uuid.NewString()[:8])
	repo := NewSubscriptionRepository(pool)
	sub := &admin.Subscription{UserID: candidate, DurationDays: 3, CreatedBy: actor}
	if err := repo.Create(ctx, sub); err != nil || sub.ID == "" || sub.Status != admin.SubActive || sub.ExpiresAt.Sub(sub.StartedAt) != 3*24*time.Hour {
		t.Fatalf("create subscription: %+v, %v", sub, err)
	}
	if err := repo.Extend(ctx, sub.ID, actor, 2); err != nil {
		t.Fatal(err)
	}
	page, err := repo.ListByUser(ctx, candidate, 1, 20)
	if err != nil || page.Total != 1 || len(page.Subscriptions) != 1 || page.Subscriptions[0].DurationDays != 5 ||
		!page.Subscriptions[0].ExpiresAt.Equal(sub.ExpiresAt.Add(2*24*time.Hour)) {
		t.Fatalf("extend from existing expiry: %+v, %v", page, err)
	}
	if err := repo.Extend(ctx, uuid.NewString(), actor, 1); !admin.IsNotFound(err) {
		t.Fatalf("missing subscription: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET expires_at = NOW() - INTERVAL '1 hour' WHERE id = $1`, sub.ID); err != nil {
		t.Fatal(err)
	}
	if expired, err := repo.ExpireSubscriptions(ctx); err != nil || !slices.Contains(expired, candidate) {
		t.Fatalf("expire subscription: %v, %v", expired, err)
	}
	if err := repo.Extend(ctx, sub.ID, actor, 1); !admin.IsConflict(err) {
		t.Fatalf("expired subscription extension: %v", err)
	}
	all, err := repo.ListByUser(ctx, "", 1, 100)
	if err != nil || !slices.ContainsFunc(all.Subscriptions, func(row admin.Subscription) bool {
		return row.ID == sub.ID && row.Status == admin.SubExpired && row.CreatedBy == actor
	}) {
		t.Fatalf("unfiltered subscription list missing row: %+v, %v", all, err)
	}
}

func TestCompanyAdminMustRecheckMembershipAfterLock(t *testing.T) {
	pool := testPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	actor := testUser(t, pool, "former-admin-"+uuid.NewString()[:8])
	other := testUser(t, pool, "current-admin-"+uuid.NewString()[:8])
	repo := NewCompanyRepository(pool)
	slug := "admin-" + uuid.NewString()[:8]
	company, err := repo.Create(ctx, testCompanyInput(t, slug), "IN", actor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM companies WHERE id = $1`, company.ID) })
	if _, err := pool.Exec(ctx, `INSERT INTO company_members (company_id, user_id, role, status)
		VALUES ($1, $2, 'admin', 'current')`, company.ID, other); err != nil {
		t.Fatal(err)
	}
	blocking, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocking.Rollback(context.Background())
	var blocker int32
	if err := blocking.QueryRow(ctx, `SELECT pg_backend_pid() FROM companies WHERE id = $1 FOR UPDATE`, company.ID).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := repo.SetImage(ctx, slug, actor, "logo", "new-logo")
		result <- err
	}()
	waitForTransactionLock(t, ctx, pool, blocker)
	if _, err := blocking.Exec(ctx, `UPDATE company_members SET role = 'employee'
		WHERE company_id = $1 AND user_id = $2`, company.ID, actor); err != nil {
		t.Fatal(err)
	}
	if err := blocking.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, companies.ErrNotAdmin) {
		t.Fatalf("revoked admin update: got %v, want forbidden", err)
	}
}
