package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"findJobs/internal/domain/admin"
	"findJobs/internal/domain/companies"
	"findJobs/internal/ports"
)

// CompanyRepository is the PostgreSQL adapter for companies and members.
type CompanyRepository struct {
	pool *pgxpool.Pool
}

// NewCompanyRepository creates the PostgreSQL adapter for companies.
func NewCompanyRepository(pool *pgxpool.Pool) ports.CompanyRepository {
	return &CompanyRepository{pool: pool}
}

func (r *CompanyRepository) LocationCountries(ctx context.Context, ids []string) (map[string]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, country_code FROM locations WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, cc string
		if err := rows.Scan(&id, &cc); err != nil {
			return nil, err
		}
		out[id] = cc
	}
	return out, rows.Err()
}

func (r *CompanyRepository) Create(ctx context.Context, in *companies.Input, hqCountry, userID string) (*companies.Company, error) {
	if len(in.Industries) < 1 {
		return nil, &companies.ValidationError{Field: "industries", Message: "add 1 to 5 industries"}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	id := uuid.NewString()
	// sector mirrors the first industry: job search still filters on it.
	_, err = tx.Exec(ctx, `
		INSERT INTO companies (id, slug, name, sector, size, tagline, industries, about, website, social_links,
			founded_year, hq_location_id, hq_country_code, hq_address, branch_location_ids, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		id, in.Slug, in.Name, in.Industries[0], in.Size, in.Tagline, in.Industries, in.About, in.Website, in.Social,
		in.FoundedYear, in.HQLocationID, hqCountry, in.HQAddress, in.BranchLocationIDs, userID)
	if isUniqueViolation(err) {
		return nil, &companies.ConflictError{Message: "that company link is already taken"}
	}
	if err != nil {
		return nil, err
	}
	if _, err := replaceShowcase(ctx, tx, id, in); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO company_members (company_id, user_id, role, status) VALUES ($1, $2, 'admin', 'current')`, id, userID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.GetBySlug(ctx, in.Slug, userID)
}

func (r *CompanyRepository) GetBySlug(ctx context.Context, slug, viewerID string) (*companies.Company, error) {
	var c companies.Company
	var logo, banner *string
	err := r.pool.QueryRow(ctx, `
		SELECT c.id, c.slug, c.name, c.tagline, c.size, c.industries, c.about, c.website, c.social_links,
			c.founded_year, c.hq_location_id, c.hq_country_code, c.hq_address, c.branch_location_ids,
			c.logo_key, c.banner_key, c.created_at,
			(SELECT m.role FROM company_members m WHERE m.company_id = c.id
				AND m.user_id = NULLIF($2, '')::uuid AND m.status = 'current')
		FROM companies c WHERE c.slug = $1 AND c.deleted_at IS NULL`, slug, viewerID).
		Scan(&c.ID, &c.Slug, &c.Name, &c.Tagline, &c.Size, &c.Industries, &c.About, &c.Website, &c.Social,
			&c.FoundedYear, &c.HQLocationID, &c.HQCountryCode, &c.HQAddress, &c.BranchLocationIDs,
			&logo, &banner, &c.CreatedAt, &c.ViewerRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, companies.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.LogoURL, c.BannerURL = companies.FileURL(logo), companies.FileURL(banner)

	rows, err := r.pool.Query(ctx, `SELECT name, about, url, image_key FROM company_products WHERE company_id = $1 ORDER BY position`, c.ID)
	if err != nil {
		return nil, err
	}
	c.Products, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (companies.Product, error) {
		var p companies.Product
		var key *string
		err := row.Scan(&p.Name, &p.About, &p.URL, &key)
		p.ImageURL = companies.FileURL(key)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	rows, err = r.pool.Query(ctx, `SELECT title, details, icon FROM company_benefits WHERE company_id = $1 ORDER BY position`, c.ID)
	if err != nil {
		return nil, err
	}
	if c.Benefits, err = pgx.CollectRows(rows, pgx.RowToStructByPos[companies.Benefit]); err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *CompanyRepository) SlugTaken(ctx context.Context, slug string) (bool, error) {
	var taken bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM companies WHERE slug = $1)`, slug).Scan(&taken)
	return taken, err
}

func (r *CompanyRepository) Search(ctx context.Context, c *companies.SearchCriteria) (*companies.SearchResult, error) {
	const from = `FROM companies
		WHERE deleted_at IS NULL
			AND ($1 = '' OR name ILIKE '%' || $1 || '%')
			AND (COALESCE(cardinality($2::text[]), 0) = 0 OR hq_country_code = ANY($2))
			AND (COALESCE(cardinality($3::text[]), 0) = 0 OR EXISTS (SELECT 1 FROM unnest(industries) i WHERE lower(i) = ANY($3)))
			AND (COALESCE(cardinality($4::text[]), 0) = 0 OR size = ANY($4))
			AND (COALESCE(cardinality($5::text[]), 0) = 0 OR hq_location_id = ANY($5) OR branch_location_ids && $5)`
	filters := []any{escapeLike(c.Query), c.Countries, c.Industries, c.Sizes, c.LocationIDs}
	rows, err := r.pool.Query(ctx, `
		SELECT id, slug, name, tagline, size, industries, hq_location_id, hq_country_code, logo_key, COUNT(*) OVER()
		`+from+`
		ORDER BY lower(name), id LIMIT $6 OFFSET $7`,
		append(filters, c.PageSize, (c.Page-1)*c.PageSize)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := &companies.SearchResult{Companies: []companies.Summary{}, Page: c.Page, PageSize: c.PageSize}
	for rows.Next() {
		var s companies.Summary
		var logo *string
		if err := rows.Scan(&s.ID, &s.Slug, &s.Name, &s.Tagline, &s.Size, &s.Industries, &s.HQLocationID,
			&s.HQCountryCode, &logo, &result.Total); err != nil {
			return nil, err
		}
		s.LogoURL = companies.FileURL(logo)
		result.Companies = append(result.Companies, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Past the last page the window count has no row to ride on.
	if len(result.Companies) == 0 && c.Page > 1 {
		err = r.pool.QueryRow(ctx, `SELECT COUNT(*) `+from, filters...).Scan(&result.Total)
	}
	return result, err
}

func (r *CompanyRepository) Update(ctx context.Context, slug, userID string, in *companies.Input, hqCountry string) (*companies.Company, []string, error) {
	if len(in.Industries) < 1 {
		return nil, nil, &companies.ValidationError{Field: "industries", Message: "add 1 to 5 industries"}
	}
	var removed []string
	err := r.asAdmin(ctx, slug, userID, func(tx pgx.Tx, companyID string) error {
		_, err := tx.Exec(ctx, `
			UPDATE companies SET slug = $2, name = $3, sector = $4, size = $5, tagline = $6, industries = $7,
				about = $8, website = $9, social_links = $10, founded_year = $11, hq_location_id = $12,
				hq_country_code = $13, hq_address = $14, branch_location_ids = $15, updated_at = NOW()
			WHERE id = $1`,
			companyID, in.Slug, in.Name, in.Industries[0], in.Size, in.Tagline, in.Industries, in.About, in.Website,
			in.Social, in.FoundedYear, in.HQLocationID, hqCountry, in.HQAddress, in.BranchLocationIDs)
		if isUniqueViolation(err) {
			return &companies.ConflictError{Message: "that company link is already taken"}
		}
		if err != nil {
			return err
		}
		removed, err = replaceShowcase(ctx, tx, companyID, in)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	c, err := r.GetBySlug(ctx, in.Slug, userID)
	return c, removed, err
}

func (r *CompanyRepository) SetProductImage(ctx context.Context, slug, userID string, index int, key string) (string, error) {
	var old *string
	err := r.asAdmin(ctx, slug, userID, func(tx pgx.Tx, companyID string) error {
		err := tx.QueryRow(ctx, `
			UPDATE company_products p SET image_key = NULLIF($3, '') FROM company_products prev
			WHERE p.company_id = $1 AND p.position = $2 AND prev.company_id = p.company_id AND prev.position = p.position
			RETURNING prev.image_key`, companyID, index, key).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return &companies.NotFoundError{Message: "product not found"}
		}
		return err
	})
	if err != nil || old == nil {
		return "", err
	}
	return *old, nil
}

func (r *CompanyRepository) Delete(ctx context.Context, slug, userID string) error {
	return r.asAdmin(ctx, slug, userID, func(tx pgx.Tx, companyID string) error {
		return deleteCompany(ctx, tx, companyID)
	})
}

func deleteCompany(ctx context.Context, tx pgx.Tx, companyID string) error {
	// Keep the company row and slug for financial records and existing links.
	batch := &pgx.Batch{}
	batch.Queue(`UPDATE companies SET deleted_at = NOW(), updated_at = NOW() WHERE id = $1`, companyID)
	// Match bulk application's job-lock order. Close the jobs before cancelling
	// applications so waiting writers recheck status after deletion commits.
	batch.Queue(`SELECT id FROM jobs WHERE company_id = $1 ORDER BY id FOR UPDATE`, companyID)
	batch.Queue(`UPDATE jobs SET is_visible = FALSE, status = 'closed', updated_at = NOW() WHERE company_id = $1`, companyID)
	batch.Queue(`UPDATE applications a SET status = 'cancelled', cancelled_at = NOW() FROM jobs j
		WHERE a.job_id = j.id AND j.company_id = $1 AND a.status = 'open' AND a.stage <> 'rejected'`, companyID)
	batch.Queue(`DELETE FROM company_members WHERE company_id = $1`, companyID)
	return tx.SendBatch(ctx, batch).Close()
}

func (r *CompanyRepository) SetImage(ctx context.Context, slug, userID, kind, key string) (string, error) {
	column := "logo_key" // fixed map below: column names can't be parameters
	if kind == "banner" {
		column = "banner_key"
	}
	var old *string
	err := r.asAdmin(ctx, slug, userID, func(tx pgx.Tx, companyID string) error {
		return tx.QueryRow(ctx, `
			UPDATE companies c SET `+column+` = NULLIF($2, ''), updated_at = NOW()
			FROM (SELECT `+column+` AS old FROM companies WHERE id = $1) prev
			WHERE c.id = $1 RETURNING prev.old`, companyID, key).Scan(&old)
	})
	if err != nil || old == nil {
		return "", err
	}
	return *old, nil
}

// entryAwaitingReview: member m (current or past) has an experience entry
// at the company waiting for review, e.g. a verified entry they edited.
const entryAwaitingReview = `(m.status IN ('current', 'past') AND EXISTS (
	SELECT 1 FROM profile_experiences e WHERE e.company_id = m.company_id AND e.user_id = m.user_id
		AND e.verification = 'pending'))`

func (r *CompanyRepository) Members(ctx context.Context, slug, userID, status string) ([]companies.Member, error) {
	var members []companies.Member
	err := r.asAdmin(ctx, slug, userID, func(tx pgx.Tx, companyID string) error {
		rows, err := tx.Query(ctx, `
			SELECT m.user_id::text, u.name, u.email, m.role, m.status, m.title, m.started_on::text, m.created_at,
				m.cap_type, m.limit_paise, `+spentNow+`
			FROM company_members m JOIN users u ON u.id = m.user_id
			WHERE m.company_id = $1 AND (m.status = $2 OR ($2 = 'pending' AND `+entryAwaitingReview+`))
			ORDER BY m.created_at DESC`, companyID, status)
		if err != nil {
			return err
		}
		members, err = pgx.CollectRows(rows, pgx.RowToStructByPos[companies.Member])
		return err
	})
	if members == nil {
		members = []companies.Member{}
	}
	return members, err
}

func (r *CompanyRepository) DecideMember(ctx context.Context, slug, adminID, memberID string, approve bool) error {
	return r.asAdmin(ctx, slug, adminID, func(tx pgx.Tx, companyID string) error {
		status, review := companies.StatusRejected, "rejected"
		if approve {
			status, review = companies.StatusCurrent, "verified"
		}
		// A new member's request, and/or experience entries waiting for review
		// (an edited verified entry comes back without touching the membership).
		joined, err := tx.Exec(ctx, `
			UPDATE company_members SET status = $3, updated_at = NOW()
			WHERE company_id = $1 AND user_id = $2 AND status = 'pending'`, companyID, memberID, status)
		if err != nil {
			return err
		}
		entries, err := tx.Exec(ctx, `
			UPDATE profile_experiences SET verification = $3
			WHERE company_id = $1 AND user_id = $2 AND verification = 'pending'`, companyID, memberID, review)
		if err == nil && joined.RowsAffected()+entries.RowsAffected() == 0 {
			return &companies.NotFoundError{Message: "no pending request from this person"}
		}
		return err
	})
}

func (r *CompanyRepository) SetMemberRole(ctx context.Context, slug, adminID, memberID, role string) error {
	return r.asAdmin(ctx, slug, adminID, func(tx pgx.Tx, companyID string) error {
		current, err := currentRole(ctx, tx, companyID, memberID)
		if err != nil {
			return err
		}
		if current == companies.RoleAdmin && role != companies.RoleAdmin {
			if err := keepAnAdmin(ctx, tx, companyID, "make someone else an admin before changing this role"); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE company_members SET role = $3, updated_at = NOW() WHERE company_id = $1 AND user_id = $2`,
			companyID, memberID, role)
		return err
	})
}

func (r *CompanyRepository) Offboard(ctx context.Context, slug, adminID, memberID string) error {
	return r.asAdmin(ctx, slug, adminID, func(tx pgx.Tx, companyID string) error {
		return endMembership(ctx, tx, companyID, memberID, "make someone else an admin before removing the last one")
	})
}

func (r *CompanyRepository) Leave(ctx context.Context, slug, userID string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var companyID string
	err = tx.QueryRow(ctx, `SELECT id FROM companies WHERE slug = $1 AND deleted_at IS NULL FOR UPDATE`, slug).Scan(&companyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return companies.ErrNotFound
	}
	if err != nil {
		return err
	}
	// Manual: the sole admin must appoint another admin, or delete the company.
	if err := endMembership(ctx, tx, companyID, userID,
		"you're the only admin: make someone else an admin first, or delete the company"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *CompanyRepository) RequestMembership(ctx context.Context, companyID, userID, title string, startedOn *time.Time) error {
	// A rejected or past member re-requesting goes back to pending; a current
	// member just updates their claimed title and start date. Lock the live
	// company before writing so a pending deletion cannot leave a late member.
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO company_members (company_id, user_id, title, started_on)
		SELECT id, $2::uuid, $3::text, $4::date FROM companies WHERE id = $1 AND deleted_at IS NULL FOR KEY SHARE
		ON CONFLICT (company_id, user_id) DO UPDATE SET title = EXCLUDED.title, started_on = EXCLUDED.started_on,
			status = CASE WHEN company_members.status = 'current' THEN 'current' ELSE 'pending' END,
			updated_at = NOW()`, companyID, userID, title, startedOn)
	if err == nil && tag.RowsAffected() == 0 {
		return companies.ErrNotFound
	}
	return err
}

func (r *CompanyRepository) Dashboard(ctx context.Context, slug, userID string) (*companies.Dashboard, error) {
	var d companies.Dashboard
	err := r.asAdmin(ctx, slug, userID, func(tx pgx.Tx, companyID string) error {
		return tx.QueryRow(ctx, `
			SELECT
				(SELECT COUNT(*) FROM jobs WHERE company_id = $1),
				(SELECT COUNT(*) FROM jobs WHERE company_id = $1 AND is_visible AND posted_at >= NOW() - INTERVAL '30 days'),
				(SELECT COUNT(*) FROM applications a JOIN jobs j ON j.id = a.job_id WHERE j.company_id = $1),
				COUNT(*) FILTER (WHERE status = 'current' AND role = 'admin'),
				COUNT(*) FILTER (WHERE status = 'current' AND role = 'hr'),
				COUNT(*) FILTER (WHERE status = 'current'),
				COUNT(*) FILTER (WHERE m.status = 'pending' OR `+entryAwaitingReview+`),
				(SELECT COALESCE(SUM(-l.amount_paise), 0) FROM wallet_ledger l JOIN wallets w ON w.id = l.wallet_id
					WHERE w.company_id = $1 AND l.kind = 'job_post'
					AND l.created_at >= date_trunc('month', NOW() AT TIME ZONE 'Asia/Kolkata') AT TIME ZONE 'Asia/Kolkata'),
				COALESCE(SUM(limit_paise) FILTER (WHERE status = 'current' AND role <> 'admin'), 0)
			FROM company_members m WHERE m.company_id = $1`, companyID).
			Scan(&d.TotalJobs, &d.ActiveJobs, &d.Applications, &d.Admins, &d.HR, &d.Employees, &d.PendingRequests,
				&d.SpentThisMonthPaise, &d.TotalCapsPaise)
	})
	d.ClosedJobs = d.TotalJobs - d.ActiveJobs
	return &d, err
}

// asAdmin runs fn in a transaction after locking the company row and checking
// userID is a current admin. Locking the company row serialises every admin
// action on one company, so rules like "keep one admin" can't race.
func (r *CompanyRepository) asAdmin(ctx context.Context, slug, userID string, fn func(tx pgx.Tx, companyID string) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	companyID, err := lockCompany(ctx, tx, slug)
	if err != nil {
		return err
	}
	var isAdmin bool
	// Use a fresh snapshot after waiting on the company row so a revoked
	// membership cannot pass an authorization check from before the wait.
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM company_members
		WHERE company_id = $1 AND user_id = $2 AND role = 'admin' AND status = 'current')`,
		companyID, userID).Scan(&isAdmin); err != nil {
		return err
	}
	if !isAdmin {
		return companies.ErrNotAdmin
	}
	if err := fn(tx, companyID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func currentRole(ctx context.Context, tx pgx.Tx, companyID, userID string) (string, error) {
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM company_members WHERE company_id = $1 AND user_id = $2 AND status = 'current'`,
		companyID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &companies.NotFoundError{Message: "this person isn't a current member"}
	}
	return role, err
}

// keepAnAdmin fails when the company has only one current admin left.
func keepAnAdmin(ctx context.Context, tx pgx.Tx, companyID, message string) error {
	var admins int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM company_members WHERE company_id = $1 AND role = 'admin' AND status = 'current'`,
		companyID).Scan(&admins); err != nil {
		return err
	}
	if admins <= 1 {
		return &companies.ConflictError{Message: message}
	}
	return nil
}

func endMembership(ctx context.Context, tx pgx.Tx, companyID, userID, lastAdminMessage string) error {
	role, err := currentRole(ctx, tx, companyID, userID)
	if err != nil {
		return err
	}
	if role == companies.RoleAdmin {
		if err := keepAnAdmin(ctx, tx, companyID, lastAdminMessage); err != nil {
			return err
		}
	}
	// Role drops to employee: a past member keeps no rights, and their
	// spending allowance goes back to ₹0 (a returning member starts over).
	_, err = tx.Exec(ctx, `UPDATE company_members SET status = 'past', role = 'employee', limit_paise = 0, spent_paise = 0,
		spent_month = NULL, updated_at = NOW() WHERE company_id = $1 AND user_id = $2`, companyID, userID)
	return err
}

func (r *CompanyRepository) SetAllowance(ctx context.Context, slug, adminID, memberID string, a companies.Allowance) error {
	return r.asAdmin(ctx, slug, adminID, func(tx pgx.Tx, companyID string) error {
		tag, err := tx.Exec(ctx, `UPDATE company_members SET cap_type = $3, limit_paise = $4, updated_at = NOW()
			WHERE company_id = $1 AND user_id = $2 AND status = 'current' AND role <> 'admin'`, companyID, memberID, a.CapType, a.LimitPaise)
		if err == nil && tag.RowsAffected() == 0 {
			return &companies.NotFoundError{Message: "spending limits apply to current HR members and employees (admins have no limit)"}
		}
		return err
	})
}

// replaceShowcase rewrites the product and benefit lists. A product keeps an
// image only when the image_url it sends back is one this company's products
// already had (so a key can't be borrowed from elsewhere); the keys no product
// keeps are returned so their files can be deleted.
func replaceShowcase(ctx context.Context, tx pgx.Tx, companyID string, in *companies.Input) ([]string, error) {
	rows, err := tx.Query(ctx, `DELETE FROM company_products WHERE company_id = $1 RETURNING image_key`, companyID)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[*string])
	if err != nil {
		return nil, err
	}
	owned := map[string]bool{}
	for _, k := range keys {
		if k != nil {
			owned[*k] = true
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM company_benefits WHERE company_id = $1`, companyID); err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	for i, p := range in.Products {
		var image *string
		if key := companies.FileKey(p.ImageURL); owned[key] {
			image = &key
			delete(owned, key) // one card per image
		}
		batch.Queue(`INSERT INTO company_products (company_id, position, name, about, url, image_key) VALUES ($1, $2, $3, $4, $5, $6)`,
			companyID, i, p.Name, p.About, p.URL, image)
	}
	for i, b := range in.Benefits {
		batch.Queue(`INSERT INTO company_benefits (company_id, position, title, details, icon) VALUES ($1, $2, $3, $4, $5)`,
			companyID, i, b.Title, b.Details, b.Icon)
	}
	br := tx.SendBatch(ctx, batch)
	for range batch.Len() {
		if _, err := br.Exec(); err != nil {
			_ = br.Close() // Close drains the batch and returns the error already reported by Exec.
			return nil, err
		}
	}
	if err := br.Close(); err != nil {
		return nil, err
	}
	removed := make([]string, 0, len(owned))
	for k := range owned {
		removed = append(removed, k) //goperfcheck:ignore
	}
	return removed, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// AdminListCompanies searches live companies by name or slug.
func (r *CompanyRepository) AdminListCompanies(ctx context.Context, query string, page, pageSize int) (*admin.CompanyPage, error) {
	const from = `FROM companies c WHERE c.deleted_at IS NULL
		AND ($1 = '' OR c.name ILIKE '%' || $1 || '%' OR c.slug ILIKE '%' || $1 || '%')`
	filter := escapeLike(query)
	rows, err := r.pool.Query(ctx, `SELECT `+adminCompanyFields+`, COUNT(*) OVER() `+from+`
		ORDER BY c.created_at DESC, c.id LIMIT $2 OFFSET $3`, filter, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := &admin.CompanyPage{Companies: []admin.CompanyAdmin{}, Page: page, PageSize: pageSize}
	for rows.Next() {
		var c admin.CompanyAdmin
		if err := rows.Scan(&c.ID, &c.Slug, &c.Name, &c.Tagline, &c.About, &c.Website, &c.Size,
			&c.CreatedAt, &c.WalletBalancePaise, &result.Total); err != nil {
			return nil, err
		}
		result.Companies = append(result.Companies, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result.Companies) == 0 && page > 1 {
		err = r.pool.QueryRow(ctx, `SELECT COUNT(*) `+from, filter).Scan(&result.Total)
	}
	return result, err
}

const adminCompanyFields = `c.id, c.slug, c.name, c.tagline, c.about, c.website, c.size, COALESCE(c.created_at, c.updated_at),
	COALESCE((SELECT w.balance_paise FROM wallets w WHERE w.company_id = c.id), 0)`

// AdminGetCompany returns the admin view of one live company.
func (r *CompanyRepository) AdminGetCompany(ctx context.Context, slug string) (*admin.CompanyAdmin, error) {
	return readAdminCompany(ctx, r.pool, slug)
}

func readAdminCompany(ctx context.Context, db interface {
	queryRower
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, slug string) (*admin.CompanyAdmin, error) {
	var c admin.CompanyAdmin
	err := db.QueryRow(ctx, `SELECT `+adminCompanyFields+`
		FROM companies c WHERE c.slug = $1 AND c.deleted_at IS NULL`, slug).
		Scan(&c.ID, &c.Slug, &c.Name, &c.Tagline, &c.About, &c.Website, &c.Size, &c.CreatedAt, &c.WalletBalancePaise)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &admin.NotFoundError{Message: "company not found"}
	}
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT user_id::text, role, status, limit_paise, `+spentNow+`, COALESCE(spent_month::text, '')
		FROM company_members m WHERE company_id = $1 ORDER BY created_at DESC, user_id`, c.ID)
	if err != nil {
		return nil, err
	}
	c.Members, err = pgx.CollectRows(rows, pgx.RowToStructByPos[admin.MemberAdmin])
	return &c, err
}

// AdminPatchCompany updates only supplied company details.
func (r *CompanyRepository) AdminPatchCompany(ctx context.Context, slug, adminID string, in *ports.CompanyAdminPatch) (*admin.CompanyAdmin, error) {
	if in.Name != nil && strings.TrimSpace(*in.Name) == "" {
		return nil, &admin.ValidationError{Field: "name", Message: "company name cannot be empty"}
	}
	if in.Size != nil && !slices.Contains(companies.Sizes, *in.Size) {
		return nil, &admin.ValidationError{Field: "size", Message: "invalid company size"}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	changes := make(map[string]any)
	for field, value := range map[string]*string{
		"name": in.Name, "tagline": in.Tagline, "about": in.About, "website": in.Website, "size": in.Size,
	} {
		if value != nil {
			changes[field] = *value
		}
	}
	if len(changes) > 0 {
		if err := lockAuditActor(ctx, tx, adminID); err != nil {
			return nil, err
		}
		tag, err := tx.Exec(ctx, `UPDATE companies
			SET name = COALESCE($2, name), tagline = COALESCE($3, tagline), about = COALESCE($4, about),
				website = COALESCE($5, website), size = COALESCE($6, size), updated_at = NOW()
			WHERE slug = $1 AND deleted_at IS NULL`, slug, in.Name, in.Tagline, in.About, in.Website, in.Size)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, &admin.NotFoundError{Message: "company not found"}
		}
	}
	company, err := readAdminCompany(ctx, tx, slug)
	if err != nil {
		return nil, err
	}
	if len(changes) > 0 {
		if err := insertAudit(ctx, tx, &admin.AuditLog{
			ActorID: adminID, ActorType: admin.ActorAdmin, Action: "company.updated",
			TargetID: company.ID, TargetType: admin.TargetCompany, Changes: changes,
		}); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return company, nil
}

// AdminDeleteCompany uses the regular company deletion lifecycle.
func (r *CompanyRepository) AdminDeleteCompany(ctx context.Context, slug, adminID string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := lockAuditActor(ctx, tx, adminID); err != nil {
		return err
	}
	companyID, err := lockCompany(ctx, tx, slug)
	if err != nil {
		return err
	}
	if err := deleteCompany(ctx, tx, companyID); err != nil {
		return err
	}
	if err := insertAudit(ctx, tx, &admin.AuditLog{
		ActorID: adminID, ActorType: admin.ActorAdmin, Action: "company.deleted",
		TargetID: companyID, TargetType: admin.TargetCompany,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AdminSetMemberDecision changes a member's role and status while preserving company invariants.
func (r *CompanyRepository) AdminSetMemberDecision(ctx context.Context, slug, adminID, memberID string, in *ports.MemberAdminDecision) error {
	if !slices.Contains([]string{companies.RoleAdmin, companies.RoleHR, companies.RoleEmployee}, in.Role) {
		return &admin.ValidationError{Field: "role", Message: "role must be admin, hr or employee"}
	}
	if !slices.Contains([]string{companies.StatusCurrent, companies.StatusPast, companies.StatusPending, companies.StatusRejected}, in.Status) {
		return &admin.ValidationError{Field: "status", Message: "status must be current, past, pending or rejected"}
	}
	if uuid.Validate(memberID) != nil {
		return &admin.ValidationError{Field: "user_id", Message: "invalid member user ID"}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := lockAuditActor(ctx, tx, adminID); err != nil {
		return err
	}
	companyID, err := lockCompany(ctx, tx, slug)
	if err != nil {
		return err
	}
	var role, status string
	err = tx.QueryRow(ctx, `SELECT role, status FROM company_members WHERE company_id = $1 AND user_id = $2 FOR UPDATE`,
		companyID, memberID).Scan(&role, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return &admin.NotFoundError{Message: "company member not found"}
	}
	if err != nil {
		return err
	}
	if role == companies.RoleAdmin && status == companies.StatusCurrent &&
		(in.Role != companies.RoleAdmin || in.Status != companies.StatusCurrent) {
		if err := keepAnAdmin(ctx, tx, companyID, "make someone else an admin before changing the last administrator"); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE company_members
		SET role = $3, status = $4, updated_at = NOW(),
			limit_paise = CASE WHEN $4 = 'current' THEN limit_paise ELSE 0 END,
			spent_paise = CASE WHEN $4 = 'current' THEN spent_paise ELSE 0 END,
			spent_month = CASE WHEN $4 = 'current' THEN spent_month ELSE NULL END
		WHERE company_id = $1 AND user_id = $2`, companyID, memberID, in.Role, in.Status)
	if err != nil {
		return err
	}
	if err := insertAudit(ctx, tx, &admin.AuditLog{
		ActorID: adminID, ActorType: admin.ActorAdmin, Action: "company.member_updated",
		TargetID: companyID, TargetType: admin.TargetCompany,
		Changes: map[string]any{"user_id": memberID, "role": in.Role, "status": in.Status},
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockCompany(ctx context.Context, tx pgx.Tx, slug string) (string, error) {
	var companyID string
	err := tx.QueryRow(ctx, `SELECT id FROM companies WHERE slug = $1 AND deleted_at IS NULL FOR UPDATE`, slug).Scan(&companyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", companies.ErrNotFound
	}
	return companyID, err
}
