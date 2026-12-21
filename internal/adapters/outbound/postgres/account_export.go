package postgres

import (
	"context"
	"errors"
	"fmt"

	"findJobs/internal/domain/account"
	"findJobs/internal/domain/auth"

	"github.com/jackc/pgx/v5"
)

// ExportSnapshot reads all sections in one statement so that they observe the
// same database snapshot. Each projection limits the fields to the account's data.
func (r *AccountRepository) ExportSnapshot(ctx context.Context, userID string) (account.ExportSnapshot, error) {
	var snapshot account.ExportSnapshot
	err := r.pool.QueryRow(ctx, personalDataQuery, userID).Scan(&snapshot.Data, &snapshot.PhotoKey, &snapshot.ResumeKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return account.ExportSnapshot{}, auth.ErrUserNotFound
	}
	if err != nil {
		return account.ExportSnapshot{}, fmt.Errorf("read personal data snapshot: %w", err)
	}
	return snapshot, nil
}

const personalDataQuery = `
	SELECT jsonb_build_object(
		'format_version', 1,
		'exported_at', statement_timestamp(),
		'account', jsonb_build_object(
			'id', u.id, 'iam_user_id', u.iam_user_id, 'name', u.name, 'email', u.email,
			'status', u.status, 'created_at', u.created_at, 'updated_at', u.updated_at
		),
		'profile', (
			SELECT to_jsonb(d) FROM (
				SELECT p.slug, p.name, p.headline, p.location_label, p.website, p.about, p.about_updated_at,
					p.gender, p.pronouns, p.contact_email, p.phone, p.experience_years, p.notice_period,
					p.last_working_date, p.salary_currency, p.current_salary, p.expected_salary,
					p.expected_salary_inr, p.hourly_rate, p.work_types, p.location_ids, p.designation_ids,
					p.open_to_remote, p.work_mode, p.relocation, p.is_public, p.open_to_work, p.details,
					p.created_at, p.updated_at, p.current_salary_visibility, p.expected_salary_visibility,
					p.hourly_rate_visibility, p.resume_visibility, p.contact_visibility, p.current_salary_period,
					p.expected_salary_period, p.availability, p.available_from, p.notice_value, p.notice_unit,
					p.travel, p.current_company, p.current_location_id, p.current_work_arrangement,
					p.current_work_type, p.resume_uploaded_at
				WHERE p.user_id IS NOT NULL
			) d
		),
		'wallet', (
			SELECT to_jsonb(d) FROM (
				SELECT id, balance_paise, created_at, updated_at FROM wallets WHERE user_id = u.id
			) d
		),
		'sessions', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, expires_at, last_seen_at, access_expires_at) FROM (
				SELECT created_at, expires_at, access_expires_at, last_seen_at
				FROM sessions WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'consents', COALESCE((
			SELECT jsonb_agg(d ORDER BY id) FROM (
				SELECT id, ecosystem_id, doc_id, doc_version, status, created_at
				FROM consents WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'account_events', COALESCE((
			SELECT jsonb_agg(d ORDER BY id) FROM (
				SELECT id, ecosystem_id, kind, created_at
				FROM account_events WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'profile_skills', COALESCE((
			SELECT jsonb_agg(d ORDER BY "position", skill_id) FROM (
				SELECT ps.skill_id, s.name, ps.group_name, ps."position"
				FROM profile_skills ps JOIN skills s ON s.id = ps.skill_id WHERE ps.user_id = u.id
			) d
		), '[]'::jsonb),
		'profile_experiences', COALESCE((
			SELECT jsonb_agg(d ORDER BY "position") FROM (
				SELECT "position", company_id, company_name, work_type, start_month, end_month,
					is_current, verification, location_id, work_arrangement, roles
				FROM profile_experiences WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'profile_events', COALESCE((
			SELECT jsonb_agg(d ORDER BY at, kind, source, count) FROM (
				SELECT kind, source, at, count
				FROM profile_events WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'profile_daily_stats', COALESCE((
			SELECT jsonb_agg(d ORDER BY day) FROM (
				SELECT day, views_search, views_direct, resume_views, resume_downloads
				FROM profile_daily_stats WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'applications', COALESCE((
			SELECT jsonb_agg(d ORDER BY submitted_at, id) FROM (
				SELECT a.id, a.job_id, j.title AS job_title, a.calculated_match_score_pct, a.submitted_at,
					a.apply_type, a.matched_skill_ids, a.unmatched_skill_ids, a.stage, a.stage_updated_at,
					a.paid, a.dossier, a.status, a.cancelled_at
				FROM applications a JOIN jobs j ON j.id = a.job_id WHERE a.user_id = u.id
			) d
		), '[]'::jsonb),
		'apply_quota', COALESCE((
			SELECT jsonb_agg(d ORDER BY day_ist) FROM (
				SELECT day_ist, used
				FROM apply_quota WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'saved_jobs', COALESCE((
			SELECT jsonb_agg(d ORDER BY saved_at, job_id) FROM (
				SELECT s.job_id, j.title AS job_title, s.saved_at
				FROM saved_jobs s JOIN jobs j ON j.id = s.job_id WHERE s.user_id = u.id
			) d
		), '[]'::jsonb),
		'search_unlocks', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, id) FROM (
				SELECT id, criteria_hash, fee_paise, created_at
				FROM search_unlocks WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'job_drafts', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, id) FROM (
				SELECT id, form, created_at, updated_at
				FROM job_drafts WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'jobs', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, id) FROM (
				SELECT j.id, j.company_id, j.company_name_text, j.title, j.category, j.level, j.summary,
					j.description_md, j.location_type, j.location_label, j.location_ids, j.salary_min,
					j.salary_max, j.currency, j.salary_min_inr, j.normalized_inr_amount, j.hide_salary,
					j.notice_periods, j.benefits, j.relocation, j.experience_years, j.interview_rounds,
					j.tier, j.application, j.external_url, j.interview_stages, j.work_modes, j.work_types,
					j.skill_ids, j.designation_id, j.is_visible, j.status, j.share_hash, j.posted_at,
					j.created_at, j.updated_at, j.views + COALESCE(t.views, 0) AS views,
					j.outbound_clicks + COALESCE(t.outbound_clicks, 0) AS outbound_clicks,
					j.recruiter_actions + COALESCE(t.recruiter_actions, 0) AS recruiter_actions
				FROM jobs j
				CROSS JOIN LATERAL (
					SELECT SUM(views) AS views, SUM(outbound_clicks) AS outbound_clicks,
						SUM(recruiter_actions) AS recruiter_actions
					FROM job_analytics_shards WHERE job_id = j.id
				) t
				WHERE j.recruiter_id = u.id
			) d
		), '[]'::jsonb),
		'company_memberships', COALESCE((
			SELECT jsonb_agg(d ORDER BY company_id) FROM (
				SELECT m.company_id, c.slug AS company_slug, c.name AS company_name, m.role, m.status,
					m.title, m.started_on, m.cap_type, m.limit_paise, m.spent_paise, m.spent_month,
					m.created_at, m.updated_at
				FROM company_members m JOIN companies c ON c.id = m.company_id WHERE m.user_id = u.id
			) d
		), '[]'::jsonb),
		'wallet_transactions', COALESCE((
			SELECT jsonb_agg(d ORDER BY id) FROM (
				SELECT l.id, l.kind, l.amount_paise, l.balance_after_paise, l.ref_type, l.ref_id, l.created_at
				FROM wallet_ledger l JOIN wallets w ON w.id = l.wallet_id WHERE w.user_id = u.id
			) d
		), '[]'::jsonb),
		'company_wallet_activity', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, company_id, kind, ref_id) FROM (
				SELECT w.company_id, l.kind, l.amount_paise, l.ref_type, l.ref_id, l.created_at
				FROM wallet_ledger l JOIN wallets w ON w.id = l.wallet_id WHERE l.actor_user_id = u.id AND w.company_id IS NOT NULL
			) d
		), '[]'::jsonb),
		'payments', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, id) FROM (
				SELECT p.id, p.purpose, p.amount_paise, p.status, p.job_id, w.company_id, p.created_at, p.paid_at
				FROM payments p LEFT JOIN wallets w ON w.id = p.wallet_id WHERE p.user_id = u.id
			) d
		), '[]'::jsonb),
		'subscriptions', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, id) FROM (
				SELECT id, duration_days, started_at, expires_at, status, created_at
				FROM subscriptions WHERE user_id = u.id
			) d
		), '[]'::jsonb),
		'job_reports', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, id) FROM (
				SELECT id, job_id, reason, status, created_at, resolved_at
				FROM job_reports WHERE reporter_id = u.id
			) d
		), '[]'::jsonb),
		'audit_activity', COALESCE((
			SELECT jsonb_agg(d ORDER BY created_at, action, target_type, acted_by_you) FROM (
				SELECT action, target_type, created_at, COALESCE(actor_id = u.id, FALSE) AS acted_by_you
				FROM audit_log WHERE actor_id = u.id OR (target_type = 'user' AND target_id = u.id::text)
			) d
		), '[]'::jsonb)
	), COALESCE(p.photo_key, ''), COALESCE(p.resume_key, '')
	FROM users u
	LEFT JOIN profiles p ON p.user_id = u.id
	WHERE u.id = $1 AND u.status <> 'deleted'`
