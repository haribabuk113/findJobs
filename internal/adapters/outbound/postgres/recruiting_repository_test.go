package postgres

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"findJobs/internal/domain/jobs"
	"findJobs/internal/domain/reference"
)

func testJob(t *testing.T, repo *RecruitingRepository, recruiter string, designation int64, skills []int64, paid bool) *jobs.Record {
	in := jobs.PostInput{Tier: jobs.TierFree, Designation: "Test role", Skills: []string{"x"}, LocationIDs: []string{"1277333"},
		SalaryMax: 100000, Currency: "INR", WorkModes: []string{"Remote"}, WorkTypes: []string{"Full-time"},
		Relocation: "On their own", Application: "Easy apply", Description: "Test."}
	if paid {
		in.Tier, in.PaymentMethod = jobs.TierPaid, jobs.PayOutOfPocket
	}
	if err := in.Normalize(); err != nil {
		t.Fatal(err)
	}
	rec := &jobs.Record{PostInput: in, ID: uuid.NewString(), ShareHash: randomHex(), RecruiterID: recruiter,
		DesignationID: designation, SkillIDs: skills, DBTier: "Free", Listed: paid}
	if paid {
		rec.DBTier = "Premium"
	}
	if err := repo.Create(context.Background(), rec, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.pool.Exec(context.Background(), `DELETE FROM jobs WHERE id = $1`, rec.ID) })
	return rec
}

func randomHex() string {
	return uuid.NewString()[:8] + uuid.NewString()[:8] + uuid.NewString()[:8] + uuid.NewString()[:8]
}

func TestJobVisibility(t *testing.T) {
	pool := testPool(t)
	repo := &RecruitingRepository{pool: pool}
	taxonomy := NewTaxonomyRepository(pool)
	ctx := context.Background()
	owner, stranger := testUser(t, pool, "owner"), testUser(t, pool, "stranger")
	d, _, _ := taxonomy.Resolve(ctx, reference.Designation, names(t, "Test role"), owner)
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM designations WHERE id = $1`, d[0].ID) })

	free := testJob(t, repo, owner, d[0].ID, nil, false)
	paid := testJob(t, repo, owner, d[0].ID, nil, true)
	anotherCandidate := testUser(t, pool, "another candidate")
	if _, err := pool.Exec(ctx, `INSERT INTO applications (user_id, job_id, calculated_match_score_pct)
		VALUES ($1, $3, 70), ($2, $3, 69)`, stranger, anotherCandidate, free.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := repo.Detail(ctx, free.ID, false, stranger); !jobs.IsNotFound(err) {
		t.Errorf("free job by id: want NotFound, got %v", err)
	}
	shared, err := repo.Detail(ctx, free.ShareHash, true, "")
	if err != nil || shared.ShareHash != "" || shared.Analytics != nil {
		t.Errorf("free job by share link: %+v, %v (share hash/analytics must not leak)", shared, err)
	}
	mine, err := repo.Detail(ctx, free.ID, false, owner)
	if err != nil || !mine.CanManage || mine.Analytics == nil || mine.ShareHash != free.ShareHash {
		t.Errorf("owner view: %+v, %v", mine, err)
	} else if mine.Analytics.Applications != 2 || mine.Analytics.HighFit == nil || *mine.Analytics.HighFit != 1 {
		t.Errorf("owner's application analytics: %+v", mine.Analytics)
	}
	if public, err := repo.Detail(ctx, paid.ID, false, ""); err != nil || public.CanManage {
		t.Errorf("paid job anonymous: %+v, %v", public, err)
	}

	if err := repo.Close(ctx, paid.ID, stranger); !jobs.IsNotFound(err) {
		t.Errorf("stranger closing: want NotFound, got %v", err)
	}
	if err := repo.Close(ctx, paid.ID, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Detail(ctx, paid.ID, false, stranger); !jobs.IsNotFound(err) {
		t.Errorf("closed job: want NotFound, got %v", err)
	}
	if closed, err := repo.Detail(ctx, paid.ID, false, owner); err != nil || closed.Status != jobs.StateClosed {
		t.Errorf("owner sees closed job: %+v, %v", closed, err)
	}
}

// The daily expiry hides listings past 30 days and only those; a repost shows
// the job again with its INR amounts at today's rate.
func TestExpireJobsAndRepost(t *testing.T) {
	pool := testPool(t)
	repo := &RecruitingRepository{pool: pool}
	ctx := context.Background()
	owner := testUser(t, pool, "expiry owner")
	d, _, _ := NewTaxonomyRepository(pool).Resolve(ctx, reference.Designation, names(t, "Test role"), owner)
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM designations WHERE id = $1`, d[0].ID) })

	old, fresh := testJob(t, repo, owner, d[0].ID, nil, true), testJob(t, repo, owner, d[0].ID, nil, true)
	if _, err := pool.Exec(ctx, `UPDATE jobs SET posted_at = NOW() - INTERVAL '31 days', normalized_inr_amount = 1 WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	visible := func(id string) (v bool) {
		if err := pool.QueryRow(ctx, `SELECT is_visible FROM jobs WHERE id = $1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for range 2 { // idempotent
		if err := ExpireJobs(pool)(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if visible(old.ID) || !visible(fresh.ID) {
		t.Fatalf("after expiry: old visible=%v (want false), fresh visible=%v (want true)", visible(old.ID), visible(fresh.ID))
	}
	if mine, err := repo.Detail(ctx, old.ID, false, owner); err != nil || mine.Status != jobs.StateExpired {
		t.Errorf("owner sees expired job: %+v, %v", mine, err)
	}

	if err := repo.Repost(ctx, old.ID, owner); err != nil {
		t.Fatal(err)
	}
	if !visible(old.ID) {
		t.Error("reposted job should be visible")
	}
	var inr float64
	var rate *float64
	pool.QueryRow(ctx, `SELECT rate_to_inr::float8 FROM exchange_rates WHERE currency = 'INR'`).Scan(&rate)
	pool.QueryRow(ctx, `SELECT normalized_inr_amount::float8 FROM jobs WHERE id = $1`, old.ID).Scan(&inr)
	if rate != nil && inr != 100000**rate {
		t.Errorf("reposted INR amount = %v, want %v", inr, 100000**rate)
	}
}

// Merging and deleting terms rewrite the jobs that use them, keeping order.
func TestTermChangesRepointJobs(t *testing.T) {
	pool := testPool(t)
	repo := &RecruitingRepository{pool: pool}
	taxonomy := NewTaxonomyRepository(pool)
	ctx := context.Background()
	owner := testUser(t, pool, "owner")
	s, _, _ := taxonomy.Resolve(ctx, reference.Skill, names(t, "Alpha", "Beta", "Gamma"), owner)
	d, _, _ := taxonomy.Resolve(ctx, reference.Designation, names(t, "Role one", "Role two"), owner)
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM skills WHERE id = ANY($1)`, []int64{s[0].ID, s[1].ID, s[2].ID})
		pool.Exec(context.Background(), `DELETE FROM designations WHERE id = ANY($1)`, []int64{d[0].ID, d[1].ID})
	})
	a, b, c := s[0].ID, s[1].ID, s[2].ID
	job := testJob(t, repo, owner, d[1].ID, []int64{b, a, c}, true)

	skillIDs := func() []int64 {
		var ids []int64
		pool.QueryRow(ctx, `SELECT skill_ids FROM jobs WHERE id = $1`, job.ID).Scan(&ids)
		return ids
	}
	if err := taxonomy.Merge(ctx, reference.Skill, []int64{b}, a); err != nil {
		t.Fatal(err)
	}
	if got := skillIDs(); !slices.Equal(got, []int64{a, c}) {
		t.Errorf("after merging b into a: %v, want [a c] (first position kept, no duplicate)", got)
	}
	if err := taxonomy.Delete(ctx, reference.Skill, c); err != nil {
		t.Fatal(err)
	}
	if got := skillIDs(); !slices.Equal(got, []int64{a}) {
		t.Errorf("after deleting c: %v, want [a]", got)
	}
	if err := taxonomy.Merge(ctx, reference.Designation, []int64{d[1].ID}, d[0].ID); err != nil {
		t.Fatal(err)
	}
	var designation int64
	pool.QueryRow(ctx, `SELECT designation_id FROM jobs WHERE id = $1`, job.ID).Scan(&designation)
	if designation != d[0].ID {
		t.Errorf("designation not repointed: %d, want %d", designation, d[0].ID)
	}
	page, err := taxonomy.List(ctx, reference.Skill, "", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, term := range page.Terms {
		if term.ID == a {
			if term.Uses != 1 {
				t.Errorf("usage count for a: %d, want 1", term.Uses)
			}
			return
		}
	}
	t.Fatalf("skill %d not found in the usage page", a)
}

func TestShardedJobAnalytics(t *testing.T) {
	pool := testPool(t)
	repo := &RecruitingRepository{pool: pool}
	ctx := context.Background()
	owner := testUser(t, pool, "analytics owner")
	id, hash := uuid.NewString(), randomHex()
	if _, err := pool.Exec(ctx, `
		INSERT INTO jobs (id, title, tier, application, share_hash, recruiter_id, views, outbound_clicks)
		VALUES ($1, 'Analytics posting', 'Premium', 'External', $2, $3, 10, 5)`, id, hash, owner); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM jobs WHERE id = $1`, id); err != nil {
			t.Error(err)
		}
	})

	const requests = 64
	var writes sync.WaitGroup
	for range requests {
		writes.Go(func() {
			if err := repo.RecordView(ctx, id); err != nil {
				t.Errorf("record view: %v", err)
			}
			if err := repo.RecordOutbound(ctx, id); err != nil {
				t.Errorf("record outbound click: %v", err)
			}
		})
	}
	writes.Wait()

	detail, err := repo.Detail(ctx, id, false, owner)
	if err != nil || detail.Analytics == nil || detail.Analytics.Views != 10+requests || detail.Analytics.OutboundClicks != 5+requests {
		t.Fatalf("job detail after counter updates: %+v, %v", detail, err)
	}
	shared, err := repo.Detail(ctx, hash, true, "")
	if err != nil || shared.Analytics != nil || shared.Views != 10+requests {
		t.Fatalf("shared job after counter updates: %+v, %v", shared, err)
	}
	posted, err := repo.Mine(ctx, owner, "")
	if err != nil || len(posted) != 1 || posted[0].Views != 10+requests {
		t.Fatalf("posted jobs after counter updates: %+v, %v", posted, err)
	}
	results, err := NewJobRepository(pool).Search(ctx, &jobs.SearchCriteria{
		RecruiterID: owner, PostedWithin: jobs.PublicFreshnessDays, Page: 1, PageSize: 10, Sort: "newest",
	}, "")
	if err != nil || len(results.Jobs) != 1 || results.Jobs[0].Views != 10+requests {
		t.Fatalf("search after counter updates: %+v, %v", results, err)
	}
	if err := repo.Close(ctx, id, owner); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordOutbound(ctx, id); !jobs.IsNotFound(err) {
		t.Fatalf("click on closed job: %v", err)
	}
}
