package inbound

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appaccount "findJobs/internal/application/account"
	appauth "findJobs/internal/application/auth"
	domainaccount "findJobs/internal/domain/account"
	domainauth "findJobs/internal/domain/auth"
	"findJobs/internal/ports"

	"github.com/gin-gonic/gin"
)

type exportAuth struct {
	appauth.AuthService
}

func (exportAuth) Authenticate(_ context.Context, sessionID string) (*domainauth.SessionState, error) {
	if sessionID != "valid-session" {
		return nil, domainauth.ErrUnauthorized
	}
	return &domainauth.SessionState{UserID: "authenticated-user"}, nil
}

type exportRepo struct {
	ports.AccountRepository
	requestedUser string
}

func (r *exportRepo) ExportSnapshot(_ context.Context, userID string) (domainaccount.ExportSnapshot, error) {
	r.requestedUser = userID
	return domainaccount.ExportSnapshot{
		Data:     json.RawMessage(`{"format_version":1,"account":{"id":"authenticated-user"}}`),
		PhotoKey: "img/stored-photo.png", ResumeKey: "resume/stored-resume.pdf",
	}, nil
}

type exportStore struct {
	ports.ObjectStore
	err error
}

func (s exportStore) Get(_ context.Context, key string) ([]byte, string, error) {
	switch key {
	case "img/stored-photo.png":
		return []byte("test photo"), "image/png", nil
	case "resume/stored-resume.pdf":
		return []byte("test resume"), "application/pdf", s.err
	default:
		return nil, "", errors.New("unexpected storage key")
	}
}

func TestAccountExport(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, cookie string
		storeErr     error
		wantStatus   int
	}{
		{name: "requires authentication", wantStatus: http.StatusUnauthorized},
		{name: "valid session without consent exports its own data", cookie: "valid-session", wantStatus: http.StatusOK},
		{name: "missing file fails without returning a partial archive", cookie: "valid-session",
			storeErr: errors.New("private storage detail"), wantStatus: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &exportRepo{}
			account := appaccount.NewAccountService(repo, nil, nil, exportStore{err: tc.storeErr},
				[]domainaccount.Document{{ID: "privacy", Version: "current"}})
			router := gin.New()
			auth := NewAuthHandler(exportAuth{}, false, nil, nil)
			RegisterAccountRoutes(router.Group("/api/v1"), NewAccountHandler(account), auth.RequireUser())
			req := httptest.NewRequest(http.MethodGet, "/api/v1/account/export?user_id=somebody-else", nil)
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != tc.wantStatus {
				t.Fatalf("got status %d, want %d", w.Code, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusUnauthorized {
				if repo.requestedUser != "" {
					t.Fatal("anonymous request reached the export repository")
				}
				return
			}
			if repo.requestedUser != "authenticated-user" {
				t.Fatalf("export read the wrong user: %q", repo.requestedUser)
			}
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("unexpected cache headers: %v", w.Header())
			}
			if tc.storeErr != nil {
				if w.Header().Get("Content-Disposition") != "" || strings.Contains(w.Body.String(), tc.storeErr.Error()) {
					t.Fatalf("unexpected export error response: %v %s", w.Header(), w.Body)
				}
				return
			}
			if w.Header().Get("Content-Type") != "application/zip" ||
				w.Header().Get("Content-Disposition") != `attachment; filename="referise-personal-data.zip"` {
				t.Fatalf("unexpected download headers: %v", w.Header())
			}
			archive, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
			if err != nil {
				t.Fatal(err)
			}
			expected := map[string]string{
				"personal-data.json":      `{"format_version":1,"account":{"id":"authenticated-user"}}`,
				"files/profile-photo.png": "test photo",
				"files/resume.pdf":        "test resume",
			}
			for _, file := range archive.File {
				reader, err := file.Open()
				if err != nil {
					t.Fatal(err)
				}
				data, readErr := io.ReadAll(reader)
				if err := errors.Join(readErr, reader.Close()); err != nil {
					t.Fatal(err)
				}
				want, ok := expected[file.Name]
				if !ok || string(data) != want {
					t.Errorf("unexpected archive entry %q: %q", file.Name, data)
				}
				delete(expected, file.Name)
			}
			if len(expected) != 0 {
				t.Errorf("missing archive entries: %v", expected)
			}
		})
	}
}
