package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"findJobs/internal/domain/applications"
	"findJobs/internal/domain/auth"
	"findJobs/internal/ports"
)

// ApplicationRepository is the Postgres adapter for applications.
type ApplicationRepository struct {
	pool *pgxpool.Pool
}

// NewApplicationRepository creates the PostgreSQL adapter for applications.
func NewApplicationRepository(pool *pgxpool.Pool) ports.ApplicationRepository {
	return &ApplicationRepository{pool: pool}
}

// lockApplicant serializes quota and wallet changes across apply paths and
// prevents a writer from adding an application after account deletion.
func lockApplicant(ctx context.Context, tx pgx.Tx, userID string) error {
	var exists int
	err := tx.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1 AND status <> 'deleted' FOR NO KEY UPDATE`, userID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.ErrUserNotFound
	}
	return err
}

// openJob holds the listing state stable until the application commits.
func openJob(ctx context.Context, tx pgx.Tx, jobID string) (method string, recruiterID *string, skills []int64, err error) {
	err = tx.QueryRow(ctx, `
		SELECT application, recruiter_id::text, skill_ids FROM jobs
		WHERE id = $1 AND status = 'active' AND posted_at >= NOW() - INTERVAL '30 days'
		FOR SHARE`, jobID).
		Scan(&method, &recruiterID, &skills)
	if errors.Is(err, pgx.ErrNoRows) {
		err = applications.ErrJobNotFound
	}
	return
}

func (r *ApplicationRepository) Apply(ctx context.Context, userID, jobID string, day time.Time, limit int,
	applyFeePaise int64, confirmPaid bool) (*applications.Application, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if err := lockApplicant(ctx, tx, userID); err != nil {
		return nil, err
	}
	method, recruiterID, jobSkills, err := openJob(ctx, tx, jobID)
	if err != nil {
		return nil, err
	}
	if method != "Easy apply" {
		return nil, applications.ErrNotEasyApply
	}
	if recruiterID != nil && *recruiterID == userID {
		return nil, applications.ErrOwnJob
	}

	dossier, userSkills, err := loadDossier(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	pct, matched, unmatched := applications.MatchScore(jobSkills, userSkills)

	var a applications.Application
	err = tx.QueryRow(ctx, `
		INSERT INTO applications (user_id, job_id, apply_type, calculated_match_score_pct, matched_skill_ids,
			unmatched_skill_ids, dossier)
		VALUES ($1, $2, 'platform', $3, $4, $5, $6) RETURNING id, submitted_at`,
		userID, jobID, pct, matched, unmatched, dossier).Scan(&a.ID, &a.SubmittedAt)
	if err != nil {
		return nil, alreadyApplied(err)
	}
	switch err := takeFree(ctx, tx, userID, day, limit, 1); {
	case errors.Is(err, errNoFreeLeft):
		if err := payApplication(ctx, tx, userID, a.ID, applyFeePaise, confirmPaid); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.one(ctx, userID, a.ID)
}

// payApplication charges the apply fee for an application past the free
// allowance and marks it paid. Without the candidate's confirmation, or with
// too small a balance, nothing is charged (PaymentRequiredError). A fee of 0
// means an admin made paid applications free.
func payApplication(ctx context.Context, tx pgx.Tx, userID, applicationID string, feePaise int64, confirmed bool) error {
	if feePaise == 0 {
		return nil
	}
	if !confirmed {
		balance, err := walletBalance(ctx, tx, userID)
		if err != nil {
			return err
		}
		return &applications.PaymentRequiredError{Reason: applications.ReasonConfirmPaid, FeePaise: feePaise, BalancePaise: balance,
			Message: "you've used today's free applications; confirm a paid application to continue"}
	}
	ok, balance, err := debitWallet(ctx, tx, "user_id", userID, userID, feePaise, "apply", "application", applicationID)
	if err != nil {
		return err
	}
	if !ok {
		return &applications.PaymentRequiredError{Reason: applications.ReasonInsufficientBalance, FeePaise: feePaise, BalancePaise: balance,
			Message: "your wallet balance is too low for a paid application; top up first"}
	}
	_, err = tx.Exec(ctx, `UPDATE applications SET paid = TRUE WHERE id = $1`, applicationID)
	return err
}

// loadDossier reads the candidate's profile as the recruiter receives it:
// fields after the privacy rules (an application is the "Applied Jobs Only"
// context, so only a current salary Hidden from All stays out), plus their
// skill ids for the match.
func loadDossier(ctx context.Context, tx pgx.Tx, userID string) (dossier []byte, userSkills []int64, err error) {
	var d applications.Dossier
	var currentSalary float64
	var salaryPrivate bool
	err = tx.QueryRow(ctx, `
		SELECT p.name, p.slug, p.contact_email, p.phone, p.location_label, p.experience_years, p.notice_period,
			p.salary_currency, p.expected_salary::float8, p.current_salary::float8, p.current_salary_visibility = 'hidden',
			ARRAY(SELECT ps.skill_id FROM profile_skills ps WHERE ps.user_id = p.user_id ORDER BY ps.position),
			ARRAY(SELECT s.name FROM profile_skills ps JOIN skills s ON s.id = ps.skill_id
				WHERE ps.user_id = p.user_id ORDER BY ps.position)
		FROM profiles p WHERE p.user_id = $1`, userID).Scan(
		&d.Name, &d.ProfileSlug, &d.Email, &d.Phone, &d.Location, &d.ExperienceYears, &d.Notice,
		&d.SalaryCurrency, &d.ExpectedSalary, &currentSalary, &salaryPrivate, &userSkills, &d.Skills)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, applications.ErrNoProfile
	}
	if err != nil {
		return nil, nil, err
	}
	if !salaryPrivate {
		d.CurrentSalary = &currentSalary
	}
	dossier, err = json.Marshal(d)
	return dossier, userSkills, err
}

// errNoFreeLeft: the free applications asked for don't all fit in the day's limit.
var errNoFreeLeft = errors.New("no free applications left")

// takeFree takes n of day's free applications, never past the limit (a limit
// of 0 means none): errNoFreeLeft when they don't all fit.
func takeFree(ctx context.Context, tx pgx.Tx, userID string, day time.Time, limit, n int) error {
	var used int
	err := tx.QueryRow(ctx, `
		INSERT INTO apply_quota (user_id, day_ist, used) SELECT $1, $2, $4::int WHERE $4::int <= $3::int
		ON CONFLICT (user_id, day_ist) DO UPDATE SET used = apply_quota.used + $4::int WHERE apply_quota.used + $4::int <= $3::int
		RETURNING used`, userID, day, limit, n).Scan(&used)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoFreeLeft
	}
	return err
}

// alreadyApplied maps a duplicate (a parallel request applied first) to ErrAlreadyApplied.
func alreadyApplied(err error) error {
	if isUniqueViolation(err) {
		return applications.ErrAlreadyApplied
	}
	return err
}

func (r *ApplicationRepository) ApplyBulk(ctx context.Context, userID string, jobIDs []string, day time.Time, limit int,
	applyFeePaise int64, dryRun bool, confirmPaidCount int) (*applications.BulkResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if !dryRun {
		if err := lockApplicant(ctx, tx, userID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM jobs WHERE id = ANY($1::text[]) ORDER BY id FOR SHARE`, jobIDs); err != nil {
			return nil, err
		}
	}
	// What each requested job allows, in request order; unknown ids aren't open.
	rows, err := tx.Query(ctx, `
		SELECT r.id, COALESCE(j.status = 'active' AND j.posted_at >= NOW() - INTERVAL '30 days', false),
			COALESCE(j.application = 'External', false), COALESCE(j.recruiter_id::text = $2, false),
			EXISTS (SELECT 1 FROM applications a WHERE a.user_id = $2::uuid AND a.job_id = r.id),
			COALESCE(j.skill_ids, '{}')
		FROM unnest($1::text[]) WITH ORDINALITY r(id, o) LEFT JOIN jobs j ON j.id = r.id
		ORDER BY r.o`, jobIDs, userID)
	if err != nil {
		return nil, err
	}
	jobs := make([]applications.BulkJob, 0, len(jobIDs))
	jobSkills := make(map[string][]int64, len(jobIDs))
	for rows.Next() {
		var j applications.BulkJob
		var skills []int64
		if err := rows.Scan(&j.ID, &j.Open, &j.External, &j.Own, &j.Applied, &skills); err != nil {
			rows.Close()
			return nil, err
		}
		jobs = append(jobs, j) //goperfcheck:ignore
		jobSkills[j.ID] = skills
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	used, err := quotaUsed(ctx, tx, userID, day)
	if err != nil {
		return nil, err
	}
	balance, err := walletBalance(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	res := &applications.BulkResult{BulkPlan: applications.PlanBulk(jobs, limit-used, applyFeePaise),
		WalletPaise: balance, DryRun: dryRun, Applications: []applications.Application{}}
	var dossier []byte
	var userSkills []int64
	if len(res.EasyApply) > 0 {
		// Easy Apply needs a saved profile; a dry run reports that too.
		if dossier, userSkills, err = loadDossier(ctx, tx, userID); err != nil {
			return nil, err
		}
	}
	if dryRun {
		return res, nil
	}
	if err := res.Err(confirmPaidCount); err != nil {
		var pe *applications.PaymentRequiredError
		if errors.As(err, &pe) {
			pe.BalancePaise = balance
		}
		return nil, err
	}
	if res.FeePaise > balance {
		return nil, &applications.PaymentRequiredError{Reason: applications.ReasonInsufficientBalance, FeePaise: res.FeePaise,
			BalancePaise: balance, Message: "nothing was applied; your wallet balance is too low for the paid applications; top up first"}
	}

	// ponytail: one INSERT (and one debit when paid) per job (≤50); use a pgx.Batch if bulk apply latency matters.
	for i, jobID := range res.EasyApply {
		pct, matched, unmatched := applications.MatchScore(jobSkills[jobID], userSkills)
		var id string
		if err := tx.QueryRow(ctx, `
			INSERT INTO applications (user_id, job_id, apply_type, calculated_match_score_pct, matched_skill_ids,
				unmatched_skill_ids, dossier)
			VALUES ($1, $2, 'platform', $3, $4, $5, $6) RETURNING id`, userID, jobID, pct, matched, unmatched, dossier).Scan(&id); err != nil {
			return nil, alreadyApplied(err)
		}
		// The first Free jobs use the free allowance; the rest are paid (confirmed above).
		if i >= res.Free {
			if err := payApplication(ctx, tx, userID, id, applyFeePaise, true); err != nil {
				return nil, err
			}
		}
	}
	if len(res.External) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO applications (user_id, job_id, apply_type)
			SELECT $1, job_id, 'external' FROM unnest($2::text[]) AS requested(job_id)`, userID, res.External); err != nil {
			return nil, alreadyApplied(err)
		}
	}
	if res.Free > 0 {
		// Fails when another request used free applications since the plan was read.
		if err := takeFree(ctx, tx, userID, day, limit, res.Free); errors.Is(err, errNoFreeLeft) {
			return nil, applications.ErrQuotaChanged
		} else if err != nil {
			return nil, err
		}
	}
	applied := append(append([]string{}, res.EasyApply...), res.External...)
	// Manual "Saved jobs": applied cards move from the saved list to Applied.
	if _, err := tx.Exec(ctx, `DELETE FROM saved_jobs WHERE user_id = $1 AND job_id = ANY($2)`, userID, applied); err != nil {
		return nil, err
	}
	list, err := tx.Query(ctx, `SELECT `+myApplicationColumns+` WHERE a.user_id = $1 AND a.job_id = ANY($2::text[])
		ORDER BY array_position($3::text[], a.job_id::text)`, userID, applied, jobIDs) // request order
	if err != nil {
		return nil, err
	}
	if res.Applications, err = pgx.CollectRows(list, pgx.RowToStructByPos[applications.Application]); err != nil {
		return nil, err
	}
	return res, tx.Commit(ctx)
}

func (r *ApplicationRepository) ApplyExternal(ctx context.Context, userID, jobID string) (*applications.Application, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := lockApplicant(ctx, tx, userID); err != nil {
		return nil, err
	}
	method, recruiterID, _, err := openJob(ctx, tx, jobID)
	if err != nil {
		return nil, err
	}
	if method != "External" {
		return nil, applications.ErrNotExternal
	}
	if recruiterID != nil && *recruiterID == userID {
		return nil, applications.ErrOwnJob
	}
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO applications (user_id, job_id, apply_type) VALUES ($1, $2, 'external') RETURNING id`,
		userID, jobID).Scan(&id)
	if isUniqueViolation(err) {
		return nil, applications.ErrAlreadyApplied
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.one(ctx, userID, id)
}

const myApplicationColumns = `a.id, a.job_id, j.title, COALESCE(c.name, j.company_name_text, ''), ` + jobState + `,
	a.apply_type, a.stage, a.status, a.calculated_match_score_pct, a.submitted_at
	FROM applications a JOIN jobs j ON j.id = a.job_id LEFT JOIN companies c ON c.id = j.company_id`

func (r *ApplicationRepository) Mine(ctx context.Context, userID string) ([]applications.Application, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+myApplicationColumns+` WHERE a.user_id = $1 ORDER BY a.submitted_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[applications.Application])
}

func (r *ApplicationRepository) one(ctx context.Context, userID, id string) (*applications.Application, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+myApplicationColumns+` WHERE a.user_id = $1 AND a.id = $2`, userID, id)
	if err != nil {
		return nil, err
	}
	a, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[applications.Application])
	return &a, err
}

func (r *ApplicationRepository) QuotaUsed(ctx context.Context, userID string, day time.Time) (int, int64, error) {
	used, err := quotaUsed(ctx, r.pool, userID, day)
	if err != nil {
		return 0, 0, err
	}
	balance, err := walletBalance(ctx, r.pool, userID)
	return used, balance, err
}

// quotaUsed reads through the pool, or inside a transaction.
func quotaUsed(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, userID string, day time.Time) (int, error) {
	var used int
	err := db.QueryRow(ctx, `SELECT COALESCE((SELECT used FROM apply_quota WHERE user_id = $1 AND day_ist = $2), 0)`,
		userID, day).Scan(&used)
	return used, err
}

// canManage: the job's recruiter or a current admin of its company (the
// same rule as the job page's analytics card).
const canManage = `(j.recruiter_id = $2::uuid OR EXISTS (SELECT 1 FROM company_members m
	WHERE m.company_id = j.company_id AND m.user_id = $2::uuid AND m.role = 'admin' AND m.status = 'current'))`

const applicantColumns = `a.id, a.stage, a.calculated_match_score_pct,
	ARRAY(SELECT s.name FROM unnest(a.matched_skill_ids) WITH ORDINALITY u(id, o) JOIN skills s ON s.id = u.id ORDER BY u.o),
	ARRAY(SELECT s.name FROM unnest(a.unmatched_skill_ids) WITH ORDINALITY u(id, o) JOIN skills s ON s.id = u.id ORDER BY u.o),
	a.submitted_at, a.stage_updated_at, a.dossier,
	EXISTS (SELECT 1 FROM profiles p WHERE p.user_id = a.user_id AND p.resume_key IS NOT NULL)`

func scanApplicant(row pgx.CollectableRow) (applications.Applicant, error) {
	var a applications.Applicant
	var dossier []byte
	if err := row.Scan(&a.ID, &a.Stage, &a.MatchPct, &a.MatchedSkills, &a.UnmatchedSkills, &a.SubmittedAt,
		&a.StageUpdatedAt, &dossier, &a.HasResume); err != nil {
		return a, err
	}
	return a, json.Unmarshal(dossier, &a.Dossier)
}

func (r *ApplicationRepository) Applicants(ctx context.Context, jobID, viewerID string, f applications.ApplicantFilter) ([]applications.Applicant, error) {
	var allowed bool
	err := r.pool.QueryRow(ctx, `SELECT `+canManage+` FROM jobs j WHERE j.id = $1`, jobID, viewerID).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !allowed) {
		return nil, applications.ErrJobNotFound
	}
	if err != nil {
		return nil, err
	}
	order := `a.submitted_at DESC`
	if f.Sort == "match" {
		order = `a.calculated_match_score_pct DESC NULLS LAST, a.submitted_at DESC`
	}
	rows, err := r.pool.Query(ctx, `SELECT `+applicantColumns+` FROM applications a
		WHERE a.job_id = $1 AND a.apply_type = 'platform' AND a.status = 'open' AND ($2 = '' OR a.stage = $2)
			AND COALESCE(a.calculated_match_score_pct, 0) >= $3
		ORDER BY `+order, jobID, f.Stage, f.MinMatch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanApplicant)
}

func (r *ApplicationRepository) SetStage(ctx context.Context, applicationID, viewerID, stage string) (*applications.Applicant, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// Company closure locks the job before cancelling applications. A shared
	// job lock preserves that order and lets different applications advance
	// concurrently now that the counter has its own rows.
	var jobID string
	err = tx.QueryRow(ctx, `
		SELECT j.id FROM applications a JOIN jobs j ON j.id = a.job_id
		WHERE a.id = $1 AND a.apply_type = 'platform' AND a.status = 'open' AND `+canManage+`
		FOR SHARE OF j`, applicationID, viewerID).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, applications.ErrApplicationGone
	}
	if err != nil {
		return nil, err
	}

	// Take a fresh snapshot after acquiring the job lock. Company closure may
	// have cancelled the application while this request waited for the job.
	rows, err := tx.Query(ctx, `
		WITH current_application AS MATERIALIZED (
			SELECT a.* FROM applications a JOIN jobs j ON j.id = a.job_id
			WHERE a.id = $1 AND j.id = $4 AND a.apply_type = 'platform' AND a.status = 'open' AND `+canManage+`
			FOR NO KEY UPDATE OF a
		), updated_application AS (
			UPDATE applications a SET stage = $3, stage_updated_at = NOW()
			FROM current_application c WHERE a.id = c.id AND c.stage <> $3
			RETURNING a.*
		), counted AS (
			INSERT INTO job_analytics_shards (job_id, shard, recruiter_actions)
			SELECT job_id, $5, 1 FROM updated_application
			ON CONFLICT (job_id, shard) DO UPDATE SET recruiter_actions = job_analytics_shards.recruiter_actions + 1
		)
		SELECT `+applicantColumns+` FROM (
			SELECT * FROM updated_application
			UNION ALL
			SELECT * FROM current_application WHERE stage = $3
		) a`, applicationID, viewerID, stage, jobID, jobAnalyticsShard())
	if err != nil {
		return nil, err
	}
	a, err := pgx.CollectExactlyOneRow(rows, scanApplicant)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, applications.ErrApplicationGone
	}
	if err != nil {
		return nil, err
	}
	return &a, tx.Commit(ctx)
}

func (r *ApplicationRepository) SavedJobs(ctx context.Context, userID string) ([]applications.SavedJob, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT s.job_id, s.saved_at,
			EXISTS (SELECT 1 FROM applications a WHERE a.user_id = s.user_id AND a.job_id = s.job_id)
		FROM saved_jobs s WHERE s.user_id = $1 ORDER BY s.saved_at DESC, s.job_id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[applications.SavedJob])
}

func (r *ApplicationRepository) SaveJob(ctx context.Context, userID, jobID string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Serialize the count check and insertion with other saves, applications
	// that remove saved rows, and account deletion.
	if err := lockApplicant(ctx, tx, userID); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO saved_jobs (user_id, job_id)
		SELECT $1::uuid, $2::varchar WHERE EXISTS (SELECT 1 FROM jobs WHERE id = $2::varchar)
			AND (SELECT COUNT(*) FROM saved_jobs WHERE user_id = $1) < $3
		ON CONFLICT DO NOTHING`, userID, jobID, applications.MaxSavedJobs)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return tx.Commit(ctx)
	}
	// Nothing inserted: already saved (fine), no such job, or the list is full.
	var saved, exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM saved_jobs WHERE user_id = $1 AND job_id = $2),
		EXISTS (SELECT 1 FROM jobs WHERE id = $2)`, userID, jobID).Scan(&saved, &exists); err != nil {
		return err
	}
	switch {
	case saved:
		return tx.Commit(ctx)
	case !exists:
		return applications.ErrSavedJobUnknown
	default:
		return applications.ErrTooManySaved
	}
}

func (r *ApplicationRepository) UnsaveJobs(ctx context.Context, userID string, jobIDs []string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM saved_jobs WHERE user_id = $1 AND job_id = ANY($2)`, userID, jobIDs)
	return err
}

func (r *ApplicationRepository) ClearApplied(ctx context.Context, userID string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM saved_jobs s USING applications a
		WHERE s.user_id = $1 AND a.user_id = s.user_id AND a.job_id = s.job_id`, userID)
	return err
}
