package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"findJobs/internal/domain/companies"
	"findJobs/internal/domain/profiles"
	"findJobs/internal/ports"
)

// ProfileRepository is the Postgres adapter for candidate profiles.
type ProfileRepository struct {
	pool *pgxpool.Pool
}

// NewProfileRepository creates the PostgreSQL adapter for profiles.
func NewProfileRepository(pool *pgxpool.Pool) ports.ProfileRepository {
	return &ProfileRepository{pool: pool}
}

const profileColumns = `p.user_id, p.slug, p.name, p.headline, p.location_label, p.about, p.about_updated_at, p.photo_key,
	p.gender, p.pronouns, p.contact_email, p.phone, p.experience_years, p.notice_period, COALESCE(p.notice_value, 0),
	p.notice_unit, p.availability, COALESCE(to_char(p.available_from, 'YYYY-MM-DD'), ''),
	COALESCE(to_char(p.last_working_date, 'YYYY-MM-DD'), ''), p.salary_currency, p.current_salary::float8,
	p.current_salary_period, p.expected_salary::float8, p.expected_salary_period, p.hourly_rate::float8, p.work_types, p.location_ids,
	ARRAY(SELECT d.name FROM unnest(p.designation_ids) WITH ORDINALITY AS u(id, ord) JOIN designations d ON d.id = u.id ORDER BY u.ord),
	p.open_to_remote, p.relocation, p.travel, p.is_public, p.open_to_work, p.current_salary_visibility,
	p.expected_salary_visibility, p.hourly_rate_visibility, p.resume_visibility, p.contact_visibility,
	p.details, p.website, p.work_mode, p.current_company, COALESCE(p.current_location_id, ''),
	p.current_work_arrangement, p.current_work_type, p.resume_key, p.resume_uploaded_at`

// locationLabel is the "City, Region, Country" label of the location id in idExpr.
func locationLabel(idExpr string) string {
	return `(SELECT concat_ws(', ', l.name, p1.name, p2.name) FROM locations l
		LEFT JOIN locations p1 ON p1.id = l.parent_id LEFT JOIN locations p2 ON p2.id = p1.parent_id
		WHERE l.id = ` + idExpr + `)`
}

// annualSQL is the yearly amount of an amount column paid per periodColumn,
// so expected salaries compare with jobs' annual figures.
// ponytail: an hour is 1/2080 of a year (40 h x 52 weeks); make it a setting if regions need otherwise.
func annualSQL(amount, periodColumn string) string {
	return `(` + amount + ` * CASE ` + periodColumn + ` WHEN 'month' THEN 12 WHEN 'hour' THEN 2080 ELSE 1 END)`
}

func (r *ProfileRepository) Get(ctx context.Context, userID string) (*profiles.Profile, error) {
	return r.load(ctx, `WHERE p.user_id = $1`, userID)
}

func (r *ProfileRepository) GetPublic(ctx context.Context, slug string) (*profiles.Profile, error) {
	return r.load(ctx, `WHERE p.slug = $1 AND p.is_public`, slug)
}

func (r *ProfileRepository) load(ctx context.Context, where string, arg string) (*profiles.Profile, error) {
	var p profiles.Profile
	var userID string
	var photo, resume *string
	var resumeAt *time.Time
	var details []byte
	err := r.pool.QueryRow(ctx, `SELECT `+profileColumns+` FROM profiles p `+where, arg).Scan(
		&userID, &p.Slug, &p.Name, &p.Title, &p.Location, &p.About, &p.AboutUpdated, &photo,
		&p.Gender, &p.Pronouns, &p.Email, &p.Phone, &p.ExperienceYears, &p.Notice, &p.NoticeValue,
		&p.NoticeUnit, &p.Availability, &p.AvailableFrom,
		&p.LastWorkingDate, &p.SalaryCurrency, &p.CurrentSalary, &p.CurrentSalaryPeriod, &p.ExpectedSalary,
		&p.ExpectedSalaryPeriod, &p.HourlyRate, &p.WorkTypes, &p.PreferredLocations, &p.TargetRoles, &p.OpenToRemote,
		&p.Relocation, &p.Travel, &p.Visible, &p.Open, &p.CurrentSalaryVisibility, &p.ExpectedSalaryVisibility,
		&p.HourlyRateVisibility, &p.ResumeVisibility, &p.ContactVisibility, &details, &p.Website, &p.WorkMode,
		&p.CurrentCompany, &p.CurrentLocationID, &p.CurrentWorkArrangement, &p.CurrentWorkType, &resume, &resumeAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, profiles.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.Saved = true
	p.OwnerID = userID
	p.IsServingNotice = p.Availability == profiles.ServingNotice
	p.Photo = companies.FileURL(photo)
	p.Resume = profiles.NewResume(resume, resumeAt)
	if err := json.Unmarshal(details, &p.Details); err != nil {
		return nil, err
	}

	rows, err := r.pool.Query(ctx, `
		SELECT ps.group_name, s.name FROM profile_skills ps JOIN skills s ON s.id = ps.skill_id
		WHERE ps.user_id = $1 ORDER BY ps.position`, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var group, skill string
		if err := rows.Scan(&group, &skill); err != nil {
			rows.Close()
			return nil, err
		}
		if n := len(p.SkillGroups); n == 0 || p.SkillGroups[n-1].Name != group {
			p.SkillGroups = append(p.SkillGroups, profiles.SkillGroup{Name: group}) //goperfcheck:ignore
		}
		last := &p.SkillGroups[len(p.SkillGroups)-1]
		last.Skills = append(last.Skills, skill) //goperfcheck:ignore
		p.Skills = append(p.Skills, skill)       //goperfcheck:ignore
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Each entry carries its own review state; a deleted company verifies nothing.
	rows, err = r.pool.Query(ctx, `
		SELECT e.company_name, e.work_type, e.work_arrangement, COALESCE(e.location_id, ''),
			COALESCE(`+locationLabel("e.location_id")+`, ''), e.start_month, COALESCE(e.end_month, ''), e.is_current,
			e.roles, COALESCE(c.slug, ''), CASE WHEN c.id IS NULL THEN 'Unverified' ELSE initcap(e.verification) END
		FROM profile_experiences e
		LEFT JOIN companies c ON c.id = e.company_id AND c.deleted_at IS NULL
		WHERE e.user_id = $1 ORDER BY e.position`, userID)
	if err != nil {
		return nil, err
	}
	p.Experiences, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (profiles.Experience, error) {
		var e profiles.Experience
		var roles []byte
		if err := row.Scan(&e.Company, &e.Type, &e.WorkArrangement, &e.LocationID, &e.Location, &e.Start, &e.End,
			&e.Current, &roles, &e.CompanySlug, &e.Verification); err != nil {
			return e, err
		}
		return e, json.Unmarshal(roles, &e.Roles)
	})
	if err != nil {
		return nil, err
	}
	p.EnsureLists()
	return &p, nil
}

func (r *ProfileRepository) TakenSlugs(ctx context.Context, base, userID string) (map[string]bool, error) {
	// base is a validated slug ([a-z0-9-]), so it holds no LIKE wildcards.
	rows, err := r.pool.Query(ctx, `SELECT slug FROM profiles WHERE (slug = $1 OR slug LIKE $1 || '-%') AND user_id <> $2`,
		base, userID)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			rows.Close()
			return nil, err
		}
		taken[slug] = true
	}
	rows.Close()
	return taken, rows.Err()
}

func (r *ProfileRepository) Account(ctx context.Context, userID string) (string, string, error) {
	var name, email string
	err := r.pool.QueryRow(ctx, `SELECT name, email FROM users WHERE id = $1`, userID).Scan(&name, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", profiles.ErrNotFound
	}
	return name, email, err
}

func (r *ProfileRepository) Save(ctx context.Context, userID string, p *profiles.Profile, skills []ports.ProfileSkill, designationIDs []int64) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Order profile writes with account deletion, which locks the user
	// before removing the profile. A stale session cannot recreate it.
	var active int
	err = tx.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1 AND status <> 'deleted' FOR KEY SHARE`, userID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		return profiles.ErrNotFound
	}
	if err != nil {
		return err
	}

	var rate float64
	err = tx.QueryRow(ctx, `SELECT rate_to_inr::float8 FROM exchange_rates WHERE currency = $1`, p.SalaryCurrency).Scan(&rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return &profiles.ValidationError{Field: "salary_currency", Message: "unknown currency"}
	}
	if err != nil {
		return err
	}
	for field, ids := range profileLocations(p) {
		var known int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM locations WHERE id = ANY($1)`, ids).Scan(&known); err != nil {
			return err
		}
		if known != len(ids) {
			return &profiles.ValidationError{Field: field, Message: "unknown location"}
		}
	}

	p.EnsureLists() // nil slices would be stored as NULL arrays
	if designationIDs == nil {
		designationIDs = []int64{}
	}
	details, err := json.Marshal(p.Details)
	if err != nil {
		return err
	}
	var noticeValue *int
	if p.NoticeUnit != "" {
		noticeValue = &p.NoticeValue
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO profiles (user_id, slug, name, headline, location_label, about, about_updated_at, gender, pronouns,
			contact_email, phone, experience_years, notice_period, notice_value, notice_unit, availability, available_from,
			last_working_date, salary_currency, current_salary, current_salary_period, expected_salary,
			expected_salary_period, expected_salary_inr, hourly_rate, work_types, location_ids, designation_ids,
			open_to_remote, relocation, travel, is_public, open_to_work, current_salary_visibility,
			expected_salary_visibility, hourly_rate_visibility, resume_visibility, contact_visibility, details, website, work_mode,
			current_company, current_location_id, current_work_arrangement, current_work_type)
		VALUES ($1, $2, $3, $4, COALESCE(`+locationLabel("$42::text")+`, $5), $6, CASE WHEN $6 <> '' THEN NOW() END, $7, $8,
			$9, $10, $11, $12, $13, $14, $15,
			$16, $17, $18, $19, $20, $21, $22, `+annualSQL("$21 * $23::numeric", "$22")+`, $24, $25, $26, $27, $28, $29, $30,
			$31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41, $42, $43, $44)
		ON CONFLICT (user_id) DO UPDATE SET slug = EXCLUDED.slug, name = EXCLUDED.name, headline = EXCLUDED.headline,
			location_label = EXCLUDED.location_label, about = EXCLUDED.about,
			about_updated_at = CASE WHEN profiles.about IS DISTINCT FROM EXCLUDED.about THEN NOW() ELSE profiles.about_updated_at END,
			gender = EXCLUDED.gender, pronouns = EXCLUDED.pronouns, contact_email = EXCLUDED.contact_email,
			phone = EXCLUDED.phone, experience_years = EXCLUDED.experience_years, notice_period = EXCLUDED.notice_period,
			notice_value = EXCLUDED.notice_value, notice_unit = EXCLUDED.notice_unit, availability = EXCLUDED.availability,
			available_from = EXCLUDED.available_from, last_working_date = EXCLUDED.last_working_date,
			salary_currency = EXCLUDED.salary_currency, current_salary = EXCLUDED.current_salary,
			current_salary_period = EXCLUDED.current_salary_period, expected_salary = EXCLUDED.expected_salary,
			expected_salary_period = EXCLUDED.expected_salary_period, expected_salary_inr = EXCLUDED.expected_salary_inr,
			hourly_rate = EXCLUDED.hourly_rate, work_types = EXCLUDED.work_types, location_ids = EXCLUDED.location_ids,
			designation_ids = EXCLUDED.designation_ids, open_to_remote = EXCLUDED.open_to_remote,
			relocation = EXCLUDED.relocation, travel = EXCLUDED.travel, is_public = EXCLUDED.is_public,
			open_to_work = EXCLUDED.open_to_work, current_salary_visibility = EXCLUDED.current_salary_visibility,
			expected_salary_visibility = EXCLUDED.expected_salary_visibility,
			hourly_rate_visibility = EXCLUDED.hourly_rate_visibility, resume_visibility = EXCLUDED.resume_visibility,
			contact_visibility = EXCLUDED.contact_visibility, details = EXCLUDED.details,
			website = EXCLUDED.website, work_mode = EXCLUDED.work_mode, current_company = EXCLUDED.current_company,
			current_location_id = EXCLUDED.current_location_id,
			current_work_arrangement = EXCLUDED.current_work_arrangement,
			current_work_type = EXCLUDED.current_work_type, updated_at = NOW()`,
		userID, p.Slug, p.Name, p.Title, p.Location, p.About, p.Gender, p.Pronouns, p.Email, p.Phone,
		p.ExperienceYears, p.Notice, noticeValue, p.NoticeUnit, p.Availability, dateOrNil(p.AvailableFrom),
		dateOrNil(p.LastWorkingDate), p.SalaryCurrency, p.CurrentSalary, p.CurrentSalaryPeriod, p.ExpectedSalary,
		p.ExpectedSalaryPeriod, rate, p.HourlyRate, p.WorkTypes, p.PreferredLocations, designationIDs, p.OpenToRemote,
		p.Relocation, p.Travel, p.Visible, p.Open, p.CurrentSalaryVisibility, p.ExpectedSalaryVisibility,
		p.HourlyRateVisibility, p.ResumeVisibility, p.ContactVisibility, details, p.Website, p.WorkMode,
		p.CurrentCompany, textOrNil(p.CurrentLocationID), p.CurrentWorkArrangement, p.CurrentWorkType)
	if isUniqueViolation(err) {
		return profiles.ErrSlugTaken
	}
	if err != nil {
		return err
	}

	ids, groups := make([]int64, len(skills)), make([]string, len(skills))
	for i, s := range skills {
		ids[i], groups[i] = s.SkillID, s.Group
	}
	if _, err := tx.Exec(ctx, `DELETE FROM profile_skills WHERE user_id = $1`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO profile_skills (user_id, skill_id, group_name, position)
		SELECT $1, id, g, ord FROM unnest($2::bigint[], $3::text[]) WITH ORDINALITY AS u(id, g, ord)`,
		userID, ids, groups); err != nil {
		return err
	}

	n := len(p.Experiences)
	company, kind, arrangement, start, roles := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	location, end, current := make([]*string, n), make([]*string, n), make([]bool, n)
	for i, e := range p.Experiences {
		company[i], kind[i], arrangement[i], start[i], current[i] = e.Company, e.Type, e.WorkArrangement, e.Start, e.Current
		location[i], end[i] = textOrNil(e.LocationID), textOrNil(e.End)
		b, err := json.Marshal(e.Roles)
		if err != nil {
			return err
		}
		roles[i] = string(b)
	}
	// The entries being replaced, with their review states, so unchanged ones
	// keep their blue tick and edited ones go back for review.
	rows, err := tx.Query(ctx, `
		DELETE FROM profile_experiences WHERE user_id = $1 RETURNING `+linkedColumns, userID)
	if err != nil {
		return err
	}
	old, err := collectLinked(rows)
	if err != nil {
		return err
	}
	// A company name that matches a registered company links to it, so the
	// company can verify the entry (oldest company wins a name clash).
	rows, err = tx.Query(ctx, `
		INSERT INTO profile_experiences (user_id, position, company_id, company_name, work_type, work_arrangement,
			location_id, start_month, end_month, is_current, roles)
		SELECT $1, ord, (SELECT c.id FROM companies c WHERE lower(c.name) = lower(u.company) AND c.deleted_at IS NULL
				ORDER BY c.created_at, c.id LIMIT 1),
			company, kind, arrangement, loc, start, finish, cur, roles::jsonb
		FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::bool[], $9::text[])
			WITH ORDINALITY AS u(company, kind, arrangement, loc, start, finish, cur, roles, ord)
		RETURNING `+linkedColumns,
		userID, company, kind, arrangement, location, start, end, current, roles)
	if err != nil {
		return err
	}
	next, err := collectLinked(rows)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE profile_experiences e SET verification = u.review
		FROM unnest($2::text[]) WITH ORDINALITY AS u(review, ord)
		WHERE e.user_id = $1 AND e.position = u.ord`, userID, profiles.CarryReviews(old, next)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// linkedColumns are what collectLinked reads back from a DELETE or INSERT.
const linkedColumns = `position, COALESCE(company_id, ''), work_type, work_arrangement, COALESCE(location_id, ''),
	start_month, COALESCE(end_month, ''), is_current, roles, verification`

// collectLinked reads entries in position order (RETURNING has no ORDER BY).
func collectLinked(rows pgx.Rows) ([]profiles.LinkedExperience, error) {
	type row struct {
		pos int
		e   profiles.LinkedExperience
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		var roles []byte
		e := &x.e.Entry
		if err := r.Scan(&x.pos, &x.e.CompanyID, &e.Type, &e.WorkArrangement, &e.LocationID, &e.Start, &e.End,
			&e.Current, &roles, &x.e.Review); err != nil {
			return x, err
		}
		return x, json.Unmarshal(roles, &e.Roles)
	})
	if err != nil {
		return nil, err
	}
	out := make([]profiles.LinkedExperience, len(got))
	for _, x := range got {
		out[x.pos-1] = x.e // positions are 1..n
	}
	return out, nil
}

// profileLocations groups the location ids a profile refers to by the field
// to blame when one is unknown.
func profileLocations(p *profiles.Profile) map[string][]string {
	out := map[string][]string{"preferred_locations": p.PreferredLocations}
	if p.CurrentLocationID != "" {
		out["current_location_id"] = []string{p.CurrentLocationID}
	}
	var worked []string
	for _, e := range p.Experiences {
		if e.LocationID != "" && !slices.Contains(worked, e.LocationID) {
			worked = append(worked, e.LocationID) //goperfcheck:ignore
		}
	}
	out["experiences"] = worked
	return out
}

func textOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func dateOrNil(s string) *time.Time {
	if d, err := time.Parse(time.DateOnly, s); err == nil {
		return &d
	}
	return nil
}

func (r *ProfileRepository) SetPhoto(ctx context.Context, userID, key string) (string, error) {
	var old *string
	err := r.pool.QueryRow(ctx, `
		WITH prev AS (SELECT user_id, photo_key FROM profiles WHERE user_id = $1 FOR UPDATE)
		UPDATE profiles p SET photo_key = NULLIF($2, ''), updated_at = NOW() FROM prev
		WHERE p.user_id = $1 AND prev.user_id = p.user_id RETURNING prev.photo_key`, userID, key).Scan(&old)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", profiles.ErrNotFound
	}
	if err != nil || old == nil {
		return "", err
	}
	return *old, nil
}

func (r *ProfileRepository) SetResume(ctx context.Context, userID, key string) (string, error) {
	var old *string
	err := r.pool.QueryRow(ctx, `
		WITH prev AS (SELECT user_id, resume_key FROM profiles WHERE user_id = $1 FOR UPDATE)
		UPDATE profiles p SET resume_key = NULLIF($2, ''), resume_uploaded_at = CASE WHEN $2 = '' THEN NULL ELSE NOW() END,
			updated_at = NOW() FROM prev
		WHERE p.user_id = $1 AND prev.user_id = p.user_id RETURNING prev.resume_key`, userID, key).Scan(&old)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", profiles.ErrNotFound
	}
	if err != nil || old == nil {
		return "", err
	}
	return *old, nil
}

// mayReadResume is who may read the résumé of profile p ($2 is the viewer, NULL
// when signed out): the owner; a recruiter or current company admin of a job
// the candidate applied to on the platform ("Applied Jobs Only", even on a
// private profile, like the dossier); anyone when the profile is public and
// the résumé is Visible to All.
const mayReadResume = `(p.user_id = $2::uuid
	OR (p.is_public AND p.resume_visibility = 'all')
	OR EXISTS (SELECT 1 FROM applications a JOIN jobs j ON j.id = a.job_id
		WHERE a.user_id = p.user_id AND a.apply_type = 'platform' AND a.status <> 'cancelled' AND ` + canManage + `))`

func (r *ProfileRepository) Resume(ctx context.Context, slug, viewerID string) (ports.ResumeRef, error) {
	return r.resume(ctx, `p.slug = $1`, slug, viewerID)
}

func (r *ProfileRepository) ApplicantResume(ctx context.Context, applicationID, viewerID string) (ports.ResumeRef, error) {
	if uuid.Validate(applicationID) != nil {
		return ports.ResumeRef{}, profiles.ErrNotFound
	}
	return r.resume(ctx, `p.user_id = (SELECT user_id FROM applications WHERE id = $1::uuid)`, applicationID, viewerID)
}

func (r *ProfileRepository) resume(ctx context.Context, where, arg, viewerID string) (ports.ResumeRef, error) {
	var ref ports.ResumeRef
	var viewer *string
	if viewerID != "" {
		viewer = &viewerID
	}
	err := r.pool.QueryRow(ctx, `SELECT p.user_id, p.slug, p.resume_key FROM profiles p
		WHERE `+where+` AND p.resume_key IS NOT NULL AND `+mayReadResume, arg, viewer).Scan(&ref.OwnerID, &ref.Slug, &ref.Key)
	if errors.Is(err, pgx.ErrNoRows) {
		return ref, profiles.ErrNotFound
	}
	return ref, err
}

func (r *ProfileRepository) Experience(ctx context.Context, userID string, index int) (ports.ExperienceLink, error) {
	var x ports.ExperienceLink
	err := r.pool.QueryRow(ctx, `
		SELECT COALESCE(c.id, ''),
			COALESCE((SELECT r->>'title' FROM jsonb_array_elements(e.roles) r ORDER BY r->>'start' DESC LIMIT 1), ''),
			e.start_month, e.verification FROM profile_experiences e
		LEFT JOIN companies c ON c.id = e.company_id AND c.deleted_at IS NULL
		WHERE e.user_id = $1 AND e.position = $2`, userID, index+1).Scan(&x.CompanyID, &x.Title, &x.Start, &x.Review)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, &profiles.NotFoundError{Message: "experience not found"}
	}
	return x, err
}

func (r *ProfileRepository) MarkPending(ctx context.Context, userID string, index int) error {
	_, err := r.pool.Exec(ctx, `UPDATE profile_experiences SET verification = 'pending' WHERE user_id = $1 AND position = $2`,
		userID, index+1)
	return err
}

func (r *ProfileRepository) Skills(ctx context.Context, userID string) ([]profiles.SkillRef, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT s.id, s.name FROM profile_skills ps JOIN skills s ON s.id = ps.skill_id
		WHERE ps.user_id = $1 ORDER BY ps.position`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (profiles.SkillRef, error) {
		var s profiles.SkillRef
		err := row.Scan(&s.ID, &s.Name)
		return s, err
	})
}

func (r *ProfileRepository) AddSkill(ctx context.Context, userID string, skillID int64) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Acquire the lock before the statement that reads the skill rows. A
	// SELECT that waits for the lock keeps its original statement snapshot.
	var exists bool
	err = tx.QueryRow(ctx, `SELECT TRUE FROM profiles WHERE user_id = $1 FOR UPDATE`, userID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return profiles.ErrNoProfile
	}
	if err != nil {
		return err
	}
	var master int64
	err = tx.QueryRow(ctx, `SELECT COALESCE(merged_into, id) FROM skills WHERE id = $1`, skillID).Scan(&master)
	if errors.Is(err, pgx.ErrNoRows) {
		return profiles.ErrUnknownSkill
	}
	if err != nil {
		return err
	}
	var count int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(BOOL_OR(skill_id = $2), FALSE)
		FROM profile_skills WHERE user_id = $1`, userID, master).Scan(&count, &exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	if count >= profiles.MaxSkills {
		return profiles.ErrTooManySkills
	}
	// The end of the last group keeps every group contiguous by position.
	if _, err := tx.Exec(ctx, `
		INSERT INTO profile_skills (user_id, skill_id, group_name, position)
		SELECT $1, $2, COALESCE(last.group_name, 'Core skills'), COALESCE(last.position, 0) + 1
		FROM (SELECT 1) one LEFT JOIN LATERAL (
			SELECT group_name, position FROM profile_skills WHERE user_id = $1 ORDER BY position DESC LIMIT 1
		) last ON TRUE`, userID, master); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *ProfileRepository) RemoveSkill(ctx context.Context, userID string, skillID int64) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM profile_skills WHERE user_id = $1 AND skill_id = $2`, userID, skillID)
	return err
}
