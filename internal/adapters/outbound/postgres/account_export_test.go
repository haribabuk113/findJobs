package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"findJobs/internal/domain/auth"

	"github.com/google/uuid"
)

func TestExportSnapshotScopesRowsAndCredentials(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	repo := NewAccountRepository(pool)
	user := testUser(t, pool, "Export owner")
	other := testUser(t, pool, "Export unrelated")
	photo, resume := "img/private-storage-key.png", "resume/private-storage-key.pdf"
	job := "export-" + uuid.NewString()
	otherJob := "other-" + uuid.NewString()
	sessionID := uuid.NewString()
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO profiles (user_id, slug, name, photo_key, resume_key, is_public, current_salary)
		VALUES ($1, $2, 'Private profile', $3, $4, FALSE, 123456)`, user, "exp-"+uuid.NewString(), photo, resume)
	seed(`INSERT INTO sessions (id, user_id, expires_at, access_expires_at, refresh_token_enc, access_token_enc, key_id)
		VALUES ($1, $2, now(), now(), 'refresh-secret', 'access-secret', 'encryption-key')`, sessionID, user)
	seed(`INSERT INTO jobs (id, title, tier, application, share_hash, recruiter_id, post_idempotency_key)
		VALUES ($1::text, 'Owned posting', 'Free', 'Easy apply', $1::text, $2, 'private-idempotency-key'),
		       ($3::text, 'Unrelated posting', 'Free', 'Easy apply', $3::text, $4, NULL)`, job, user, otherJob, other)
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM jobs WHERE id IN ($1, $2)`, job, otherJob); err != nil {
			t.Error(err)
		}
	})
	seed(`INSERT INTO job_analytics_shards (job_id, shard, views) VALUES ($1, 0, 12)`, job)
	seed(`INSERT INTO applications (user_id, job_id, dossier) VALUES
		($1, $2, '{"name":"Your application snapshot"}'),
		($3, $4, '{"name":"Another candidate dossier"}')`, user, otherJob, other, job)

	snapshot, err := repo.ExportSnapshot(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.PhotoKey != photo || snapshot.ResumeKey != resume {
		t.Fatalf("unexpected profile file keys: %q %q", snapshot.PhotoKey, snapshot.ResumeKey)
	}
	var data struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		Profile struct {
			CurrentSalary float64 `json:"current_salary"`
		} `json:"profile"`
		Jobs []struct {
			ID    string `json:"id"`
			Views int    `json:"views"`
		} `json:"jobs"`
		Applications []struct {
			JobID string `json:"job_id"`
		} `json:"applications"`
		Sessions []struct {
			CreatedAt string `json:"created_at"`
		} `json:"sessions"`
		SavedJobs []json.RawMessage `json:"saved_jobs"`
	}
	if err := json.Unmarshal(snapshot.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Account.ID != user || data.Profile.CurrentSalary != 123456 ||
		len(data.Jobs) != 1 || data.Jobs[0].ID != job || data.Jobs[0].Views != 12 ||
		len(data.Applications) != 1 || data.Applications[0].JobID != otherJob ||
		len(data.Sessions) != 1 || data.Sessions[0].CreatedAt == "" || data.SavedJobs == nil || len(data.SavedJobs) != 0 {
		t.Fatalf("unexpected personal data: %+v", data)
	}
	if !bytes.Contains(snapshot.Data, []byte("Your application snapshot")) {
		t.Fatal("export omitted the user's own application snapshot")
	}
	for _, excluded := range []string{
		other, sessionID, "Another candidate dossier", "access_token_enc", "refresh_token_enc", "key_id",
		"encryption-key", "private-idempotency-key", "post_idempotency_key", photo, resume,
	} {
		if bytes.Contains(snapshot.Data, []byte(excluded)) {
			t.Errorf("export exposed %q", excluded)
		}
	}

	seed(`UPDATE users SET status = 'deleted' WHERE id = $1`, user)
	if _, err := repo.ExportSnapshot(ctx, user); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatalf("expected no export for a deleted account, got %v", err)
	}
}
