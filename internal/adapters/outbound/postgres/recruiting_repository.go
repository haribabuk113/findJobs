package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"findJobs/internal/domain/companies"
	"findJobs/internal/domain/jobs"
	"findJobs/internal/pkg/logger"
	"findJobs/internal/ports"
)

// RecruitingRepository is the PostgreSQL adapter for posting and managing jobs.
type RecruitingRepository struct {
	pool *pgxpool.Pool
}

// NewRecruitingRepository creates the PostgreSQL adapter for recruiting.
func NewRecruitingRepository(pool *pgxpool.Pool) ports.RecruitingRepository {
	return &RecruitingRepository{pool: pool}
}

func (r *RecruitingRepository) PosterCompanies(ctx context.Context, userID string) ([]jobs.PosterCompany, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT c.slug, c.name, m.role, c.hq_location_id, c.branch_location_ids,
			CASE m.role WHEN 'admin' THEN NULL ELSE GREATEST(0, m.limit_paise - `+spentNow+`) END
		FROM company_members m JOIN companies c ON c.id = m.company_id
		WHERE m.user_id = $1 AND m.status = 'current' AND c.deleted_at IS NULL ORDER BY c.name`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[jobs.PosterCompany])
}

func (r *RecruitingRepository) MemberCompanyID(ctx context.Context, slug, userID string) (string, error) {
	var id string
	var member bool
	err := r.pool.QueryRow(ctx, `
		SELECT c.id, EXISTS (SELECT 1 FROM company_members m WHERE m.company_id = c.id AND m.user_id = $2 AND m.status = 'current')
		FROM companies c WHERE c.slug = $1 AND c.deleted_at IS NULL`, slug, userID).Scan(&id, &member)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &jobs.NotFoundError{Message: "company not found"}
	}
	if err != nil {
		return "", err
	}
	if !member {
		// Manual: only approved members can attach a job to the company brand.
		return "", &jobs.ForbiddenError{Message: "you can only post under companies you're an approved member of"}
	}
	return id, nil
}

func (r *RecruitingRepository) MissingLocations(ctx context.Context, ids []string) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT x FROM unnest($1::text[]) x WHERE NOT EXISTS (SELECT 1 FROM locations l WHERE l.id = x)`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (r *RecruitingRepository) CurrencyKnown(ctx context.Context, code string) (bool, error) {
	var known bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM exchange_rates WHERE currency = $1)`, code).Scan(&known)
	return known, err
}

// INR baseline at post time; the daily rate refresh keeps it current.
const inrMax = `ROUND($8::numeric * (SELECT rate_to_inr FROM exchange_rates WHERE currency = $9), 2)`

func (r *RecruitingRepository) Create(ctx context.Context, rec *jobs.Record, charge *jobs.Charge) error {
	if rec.SkillIDs == nil {
		rec.SkillIDs = []int64{} // NOT NULL column; nil would be sent as NULL
	}
	status, visible := jobs.StateActive, rec.Listed
	if charge != nil && charge.Method == jobs.PayOutOfPocket {
		status, visible = jobs.StatePending, false
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockPostingScope(ctx, tx, rec.RecruiterID, rec.CompanyID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO jobs (id, share_hash, recruiter_id, company_id, company_name_text, title, designation_id,
			skill_ids, salary_max, currency, normalized_inr_amount, hide_salary, experience_years, location_ids,
			location_type, location_label, work_modes, work_types, notice_periods, relocation, interview_stages,
			interview_rounds, tier, application, external_url, description_md, is_visible, status, post_idempotency_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $10, $8, $9, `+inrMax+`, $11, $12, $13, $14, '', $15, $16, $17, $18,
			$19, $20, $21, $22, $23, $24, $25, $26, NULLIF($27, ''))
		ON CONFLICT (recruiter_id, post_idempotency_key) DO NOTHING`,
		rec.ID, rec.ShareHash, rec.RecruiterID, rec.CompanyID, rec.CompanyName, rec.Designation, rec.DesignationID,
		rec.SalaryMax, rec.Currency, rec.SkillIDs, rec.HideSalary, rec.MinExperience, rec.LocationIDs,
		locationType(rec), rec.WorkModes, rec.WorkTypes, rec.NoticePeriods, rec.Relocation, rec.InterviewStages,
		rec.RoundCount(), rec.DBTier, rec.Application, rec.ExternalURL, rec.Description, visible, status, rec.IdempotencyKey)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return jobs.ErrPostInProgress // a parallel retry of the same post got there first
	}
	if charge != nil && charge.Method == jobs.PayCompanyCredits {
		if err := chargeCompanyPost(ctx, tx, *rec.CompanyID, rec.RecruiterID, rec.ID, charge.FeePaise); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// lockPostingScope orders writes with account deletion and company changes.
// Recheck membership after locking the company to see changes committed while waiting.
func lockPostingScope(ctx context.Context, tx pgx.Tx, recruiterID string, companyID *string) error {
	var found int
	err := tx.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1 AND status <> 'deleted' FOR KEY SHARE`, recruiterID).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return &jobs.ForbiddenError{Message: "this account cannot post jobs"}
	}
	if err != nil || companyID == nil {
		return err
	}
	err = tx.QueryRow(ctx, `SELECT 1 FROM companies WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *companyID).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return &jobs.NotFoundError{Message: "company not found"}
	}
	if err != nil {
		return err
	}
	var current bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM company_members
		WHERE company_id = $1 AND user_id = $2 AND status = 'current')`, *companyID, recruiterID).Scan(&current)
	if err != nil {
		return err
	}
	if !current {
		return &jobs.ForbiddenError{Message: "you can only post under companies you're an approved member of"}
	}
	return nil
}

func (r *RecruitingRepository) PostByKey(ctx context.Context, userID, key string) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, `SELECT id FROM jobs WHERE recruiter_id = $1 AND post_idempotency_key = $2`, userID, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (r *RecruitingRepository) Pending(ctx context.Context, id, userID string) (bool, error) {
	// Manual: a member who left loses the right to post under the company,
	// out of pocket included, so a pending company job needs a current member.
	var pending, member bool
	err := r.pool.QueryRow(ctx, `
		SELECT j.status = 'pending_payment', j.company_id IS NULL OR EXISTS (
			SELECT 1 FROM company_members m JOIN companies c ON c.id = m.company_id
			WHERE m.company_id = j.company_id AND m.user_id = $2 AND m.status = 'current' AND c.deleted_at IS NULL)
		FROM jobs j WHERE j.id = $1 AND j.recruiter_id = $2`, id, userID).Scan(&pending, &member)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, jobs.ErrJobNotFound
	}
	if err == nil && pending && !member {
		return false, &jobs.ForbiddenError{Message: "you're no longer a member of this job's company, so it can't be published"}
	}
	return pending, err
}

func (r *RecruitingRepository) PublishPending(ctx context.Context, id, userID string) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var companyID *string
	err = tx.QueryRow(ctx, `SELECT company_id FROM jobs WHERE id = $1 AND recruiter_id = $2 AND status = 'pending_payment'`,
		id, userID).Scan(&companyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return jobs.ErrAlreadyPaid
	}
	if err != nil {
		return err
	}
	if err := lockPostingScope(ctx, tx, userID, companyID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE jobs SET `+publishPending+` WHERE id = $1 AND recruiter_id = $2 AND status = 'pending_payment'`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return jobs.ErrAlreadyPaid
	}
	return tx.Commit(ctx)
}

// publishPending is the SET list that publishes a paid pending job: its
// 30-day window starts now.
const publishPending = `status = 'active', is_visible = (tier = 'Premium'), posted_at = NOW(), updated_at = NOW()`

func (r *RecruitingRepository) Editable(ctx context.Context, id, userID string) (string, *string, string, error) {
	var tier, name string
	var slug *string
	err := r.pool.QueryRow(ctx, `
		SELECT j.tier, c.slug, j.company_name_text FROM jobs j LEFT JOIN companies c ON c.id = j.company_id
		WHERE j.id = $1 AND j.recruiter_id = $2`, id, userID).Scan(&tier, &slug, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, "", jobs.ErrJobNotFound
	}
	return tier, slug, name, err
}

func (r *RecruitingRepository) Update(ctx context.Context, rec *jobs.Record) error {
	if rec.SkillIDs == nil {
		rec.SkillIDs = []int64{} // NOT NULL column; nil would be sent as NULL
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE jobs SET company_name_text = $3, title = $4, designation_id = $5, skill_ids = $6,
			salary_max = $7, currency = $8, normalized_inr_amount = ROUND($7::numeric *
				(SELECT rate_to_inr FROM exchange_rates WHERE currency = $8), 2),
			hide_salary = $9, experience_years = $10, location_ids = $11, location_type = $12, work_modes = $13,
			work_types = $14, notice_periods = $15, relocation = $16, interview_stages = $17, interview_rounds = $18,
			application = $19, external_url = $20, description_md = $21, updated_at = NOW()
		WHERE id = $1 AND recruiter_id = $2`,
		rec.ID, rec.RecruiterID, rec.CompanyName, rec.Designation, rec.DesignationID, rec.SkillIDs,
		rec.SalaryMax, rec.Currency, rec.HideSalary, rec.MinExperience, rec.LocationIDs, locationType(rec),
		rec.WorkModes, rec.WorkTypes, rec.NoticePeriods, rec.Relocation, rec.InterviewStages, rec.RoundCount(),
		rec.Application, rec.ExternalURL, rec.Description)
	if err == nil && tag.RowsAffected() == 0 {
		return jobs.ErrJobNotFound
	}
	return err
}

func (r *RecruitingRepository) Close(ctx context.Context, id, userID string) error {
	// A pending job stays pending: closed, it could be reposted without paying.
	tag, err := r.pool.Exec(ctx, `UPDATE jobs SET status = 'closed', is_visible = FALSE, updated_at = NOW()
		WHERE id = $1 AND recruiter_id = $2 AND status <> 'pending_payment'`, id, userID)
	if err == nil && tag.RowsAffected() == 0 {
		return r.whyUnchanged(ctx, id, userID, jobs.ErrJobNotFound)
	}
	return err
}

// whyUnchanged explains an update that matched no row: the job awaits its
// payment, isn't the user's, or (otherwise) fallback.
func (r *RecruitingRepository) whyUnchanged(ctx context.Context, id, userID string, fallback error) error {
	pending, err := r.Pending(ctx, id, userID)
	switch {
	case err != nil:
		return err
	case pending:
		return jobs.ErrAwaitingPayment
	}
	return fallback
}

func (r *RecruitingRepository) Repost(ctx context.Context, id, userID string) error {
	// Manual: reposting restarts the 30-day window. A company job can only be
	// reposted while the poster is still a current member.
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var companyID *string
	err = tx.QueryRow(ctx, `SELECT company_id FROM jobs WHERE id = $1 AND recruiter_id = $2`, id, userID).Scan(&companyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return jobs.ErrJobNotFound
	}
	if err != nil {
		return err
	}
	if err := lockPostingScope(ctx, tx, userID, companyID); err != nil {
		if jobs.IsNotFound(err) || jobs.IsForbidden(err) {
			return &jobs.ForbiddenError{Message: "you're no longer a member of this job's company, so it can't be reposted"}
		}
		return err
	}

	tag, err := tx.Exec(ctx, `
		UPDATE jobs j SET status = 'active', posted_at = NOW(), is_visible = (j.tier = 'Premium'), updated_at = NOW(),
			-- Hidden jobs miss the FX re-normalisation, so bring the INR amounts up to today's rate.
			normalized_inr_amount = COALESCE(ROUND(j.salary_max * (SELECT rate_to_inr FROM exchange_rates WHERE currency = j.currency), 2), j.normalized_inr_amount),
			salary_min_inr = COALESCE(ROUND(j.salary_min * (SELECT rate_to_inr FROM exchange_rates WHERE currency = j.currency), 2), j.salary_min_inr)
		WHERE j.id = $1 AND j.recruiter_id = $2 AND j.status <> 'pending_payment'`,
		id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// Release the transaction before consulting the pool for the current state.
		if err := tx.Rollback(ctx); err != nil {
			return err
		}
		return r.whyUnchanged(ctx, id, userID, jobs.ErrJobNotFound)
	}
	return tx.Commit(ctx)
}

// ExpireJobs is the daily job for the manual's 30-day public cap: active
// listings posted more than 30 days ago get is_visible = false. Their status
// stays 'active' (the manage list derives "expired" from posted_at), so a
// repost simply makes them visible again. Readers that also check posted_at
// keep doing so; this flag is what the hard-filter engine and FX refresh use.
func ExpireJobs(pool *pgxpool.Pool) func(context.Context) error {
	return func(ctx context.Context) error {
		tag, err := pool.Exec(ctx, `UPDATE jobs SET is_visible = FALSE, updated_at = NOW()
			WHERE is_visible AND status = 'active' AND posted_at < NOW() - INTERVAL '30 days'`)
		if err == nil && tag.RowsAffected() > 0 {
			l := logger.Get()
			l.Info().Int64("hidden", tag.RowsAffected()).Msg("expired jobs past the 30-day window")
		}
		return err
	}
}

// state derives active / closed / expired (past the 30-day public window).
const jobState = `CASE WHEN j.status IN ('closed', 'pending_payment') THEN j.status
	WHEN j.posted_at < NOW() - INTERVAL '30 days' THEN 'expired' ELSE 'active' END`

func (r *RecruitingRepository) Mine(ctx context.Context, userID, state string) ([]jobs.Posted, error) {
	// Manual: recruiter dashboards keep jobs visible for 60 days.
	rows, err := r.pool.Query(ctx, `
		SELECT * FROM (
			SELECT j.id, j.title, j.tier, COALESCE(c.name, j.company_name_text), c.slug, `+jobState+` AS state,
				j.share_hash, `+jobViewsSQL+`, (SELECT COUNT(*) FROM applications a WHERE a.job_id = j.id), j.posted_at
			FROM jobs j LEFT JOIN companies c ON c.id = j.company_id
			WHERE j.recruiter_id = $1 AND j.posted_at >= NOW() - INTERVAL '60 days') mine
		WHERE $2 = '' OR state = $2 ORDER BY posted_at DESC, id`, userID, state)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[jobs.Posted])
}

func (r *RecruitingRepository) Detail(ctx context.Context, key string, byShareHash bool, viewerID string) (*jobs.Detail, error) {
	keyColumn := "j.id"
	if byShareHash {
		keyColumn = "j.share_hash"
	}
	var d jobs.Detail
	var recruiterID, recruiterName, companySlug *string
	var card jobs.CompanyCard
	var cardName, cardTagline, cardSize, cardWebsite *string
	var listed bool
	var analytics jobs.Analytics
	var rawMin, rawMax *float64
	var rawCurrency string
	targets := append(jobCardTargets(&d.Job),
		&d.Status, &d.Description, &d.InterviewStages, &d.ExternalURL, &recruiterID, &recruiterName,
		&companySlug, &cardName, &cardTagline, &cardSize, &card.LogoKey, &cardWebsite,
		&d.AppliedAt, &d.CanManage, &d.ShareHash, &listed,
		&analytics.Applications, &analytics.HighFit, &analytics.OutboundClicks, &rawMin, &rawMax, &rawCurrency)
	err := r.pool.QueryRow(ctx, `
		SELECT `+jobCardColumns+`, j.views + counters.views, j.recruiter_actions + counters.recruiter_actions, j.posted_at,
			`+jobState+`, j.description_md, j.interview_stages,
			CASE WHEN j.application = 'External' THEN j.external_url ELSE '' END,
			u.id::text, u.name, co.slug, co.name, co.tagline, co.size, co.logo_key, co.website,
			(SELECT a.submitted_at FROM applications a WHERE a.job_id = j.id AND a.user_id = NULLIF($2, '')::uuid),
			viewer.can_manage,
			j.share_hash, (j.tier = 'Premium' AND j.is_visible),
			application_stats.total, application_stats.high_fit,
			j.outbound_clicks + counters.outbound_clicks, j.salary_min::float8, j.salary_max::float8, j.currency::text
		FROM jobs j LEFT JOIN companies co ON co.id = j.company_id AND co.deleted_at IS NULL
		LEFT JOIN users u ON u.id = j.recruiter_id
		CROSS JOIN LATERAL (
			SELECT COALESCE(SUM(s.views)::bigint, 0) AS views,
				COALESCE(SUM(s.recruiter_actions)::bigint, 0) AS recruiter_actions,
				COALESCE(SUM(s.outbound_clicks)::bigint, 0) AS outbound_clicks
			FROM job_analytics_shards s WHERE s.job_id = j.id
		) counters
		CROSS JOIN LATERAL (
			SELECT COALESCE(j.recruiter_id = NULLIF($2, '')::uuid OR EXISTS (
				SELECT 1 FROM company_members m WHERE m.company_id = j.company_id
					AND m.user_id = NULLIF($2, '')::uuid AND m.role = 'admin' AND m.status = 'current'), FALSE) AS can_manage
		) viewer
		CROSS JOIN LATERAL (
			SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE a.calculated_match_score_pct >= 70) AS high_fit
			FROM applications a WHERE viewer.can_manage AND a.job_id = j.id
		) application_stats
		WHERE `+keyColumn+` = $1`, key, viewerID).Scan(targets...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, jobs.ErrJobNotFound
	}
	if err != nil {
		return nil, err
	}

	// Who may see it: its recruiter and company admins always; everyone else
	// only while it's open and inside the 30-day window, and a free
	// (unlisted) job only through its share link.
	if !d.CanManage && (d.Status != jobs.StateActive || (!byShareHash && !listed)) {
		return nil, jobs.ErrJobNotFound
	}
	if recruiterID != nil {
		d.Recruiter = &jobs.Person{ID: *recruiterID, Name: deref(recruiterName)}
	}
	// Manual: unlinked and free jobs show no company sidebar.
	if companySlug != nil && d.Tier == "Premium" {
		card.Slug, card.Name, card.Tagline, card.Size, card.Website =
			*companySlug, deref(cardName), deref(cardTagline), deref(cardSize), deref(cardWebsite)
		card.LogoURL = companies.FileURL(card.LogoKey)
		d.Company = &card
	}
	if d.CanManage {
		// The job's own team sees its real salary even when hidden from candidates.
		d.SalaryMin, d.SalaryMax, d.Currency = rawMin, rawMax, &rawCurrency
		analytics.Views = d.Views
		if d.Application == "Easy apply" {
			analytics.RecruiterActions = &d.RecruiterActions
		} else {
			analytics.HighFit = nil
		}
		analytics.ExpiresInDays = max(0, 30-int(time.Since(d.PostedAt).Hours()/24))
		d.Analytics = &analytics
	} else {
		d.ShareHash = ""
	}
	return &d, nil
}

func (r *RecruitingRepository) RecordView(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO job_analytics_shards (job_id, shard, views)
		SELECT id, $2, 1 FROM jobs WHERE id = $1 FOR KEY SHARE
		ON CONFLICT (job_id, shard) DO UPDATE SET views = job_analytics_shards.views + 1`, id, jobAnalyticsShard())
	return err
}

func (r *RecruitingRepository) RecordOutbound(ctx context.Context, id string) error {
	// A shared lock keeps eligibility stable through the increment and allows
	// concurrent clicks to update different shards for the same posting.
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO job_analytics_shards (job_id, shard, outbound_clicks)
		SELECT id, $2, 1 FROM jobs
		WHERE id = $1 AND application = 'External' AND status = 'active' FOR SHARE
		ON CONFLICT (job_id, shard) DO UPDATE SET outbound_clicks = job_analytics_shards.outbound_clicks + 1`, id, jobAnalyticsShard())
	if err == nil && tag.RowsAffected() == 0 {
		return jobs.ErrJobNotFound
	}
	return err
}

func (r *RecruitingRepository) Recruiter(ctx context.Context, userID string) (*jobs.Person, int, error) {
	var p jobs.Person
	var open int
	err := r.pool.QueryRow(ctx, `
		SELECT u.id::text, u.name, (SELECT COUNT(*) FROM jobs j WHERE j.recruiter_id = u.id AND j.status = 'active'
			AND j.is_visible AND j.tier <> 'Free' AND j.posted_at >= NOW() - INTERVAL '30 days')
		FROM users u WHERE u.id = $1`, userID).Scan(&p.ID, &p.Name, &open)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, &jobs.NotFoundError{Message: "recruiter not found"}
	}
	return &p, open, err
}

func (r *RecruitingRepository) Drafts(ctx context.Context, userID string) ([]jobs.Draft, error) {
	rows, err := r.pool.Query(ctx, `SELECT id::text, form, updated_at FROM job_drafts WHERE user_id = $1 ORDER BY updated_at DESC LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[jobs.Draft])
}

func (r *RecruitingRepository) CreateDraft(ctx context.Context, userID string, form map[string]any) (*jobs.Draft, error) {
	var d jobs.Draft
	err := r.pool.QueryRow(ctx, `INSERT INTO job_drafts (user_id, form) VALUES ($1, $2) RETURNING id::text, form, updated_at`,
		userID, form).Scan(&d.ID, &d.Form, &d.UpdatedAt)
	return &d, err
}

func (r *RecruitingRepository) UpdateDraft(ctx context.Context, id, userID string, form map[string]any) (*jobs.Draft, error) {
	if uuid.Validate(id) != nil {
		return nil, &jobs.NotFoundError{Message: "draft not found"}
	}
	var d jobs.Draft
	err := r.pool.QueryRow(ctx, `UPDATE job_drafts SET form = $3, updated_at = NOW() WHERE id = $1 AND user_id = $2
		RETURNING id::text, form, updated_at`, id, userID, form).Scan(&d.ID, &d.Form, &d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &jobs.NotFoundError{Message: "draft not found"}
	}
	return &d, err
}

func (r *RecruitingRepository) DeleteDraft(ctx context.Context, id, userID string) error {
	if uuid.Validate(id) != nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `DELETE FROM job_drafts WHERE id = $1 AND user_id = $2`, id, userID)
	return err
}

func locationType(rec *jobs.Record) string {
	if rec.WorldRemote {
		return "world_remote"
	}
	return "specific"
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
