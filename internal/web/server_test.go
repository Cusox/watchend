package web_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cusox/watchend/internal/github"
	"github.com/cusox/watchend/internal/store"
	"github.com/cusox/watchend/internal/web"
)

func newTestServer(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()

	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "watchend.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	hash, err := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if _, err := db.CreateUser(ctx, "admin", string(hash)); err != nil {
		t.Fatalf("create user: %v", err)
	}

	now := time.Now().UTC()
	err = db.UpsertRepository(ctx, store.Repository{
		ID:          42,
		Owner:       "cusox",
		Name:        "watchend",
		FullName:    "cusox/watchend",
		Description: "Minimal stars manager",
		HTMLURL:     "https://github.com/cusox/watchend",
		Stars:       1234,
		Language:    "Go",
		License:     "MIT",
		Topics:      []string{"go", "sqlite"},
		CreatedAt:   now,
		UpdatedAt:   now,
		StarredAt:   now,
	})
	if err != nil {
		t.Fatalf("upsert repository: %v", err)
	}

	handler, err := web.New(web.Options{
		Store:      db,
		Syncer:     github.New("test-token", db),
		SessionTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("create web handler: %v", err)
	}
	return handler, db
}

func doRequest(h http.Handler, method, target string, form url.Values, cookies []*http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}

	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHealthAndStatic(t *testing.T) {
	h, _ := newTestServer(t)

	for _, path := range []string{"/healthz", "/readyz", "/static/app.css"} {
		rec := doRequest(h, http.MethodGet, path, nil, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
	}

	rec := doRequest(h, http.MethodGet, "/static/assets.go", nil, nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /static/assets.go = %d, want 404", rec.Code)
	}
}

func TestAuthAndCSRF(t *testing.T) {
	h, _ := newTestServer(t)

	rec := doRequest(h, http.MethodGet, "/", nil, nil, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("unauthenticated GET / = %d (%q), want 303 -> /login", rec.Code, rec.Header().Get("Location"))
	}

	rec = doRequest(h, http.MethodGet, "/login", nil, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login = %d, want 200", rec.Code)
	}

	rec = doRequest(h, http.MethodPost, "/login", url.Values{"username": {"admin"}, "password": {"secret"}}, nil, map[string]string{
		"Sec-Fetch-Site": "cross-site",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /login = %d, want 403", rec.Code)
	}

	rec = doRequest(h, http.MethodPost, "/login", url.Values{"username": {"admin"}, "password": {"wrong"}}, nil, map[string]string{
		"Sec-Fetch-Site": "same-origin",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid POST /login = %d, want 401", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("invalid POST /login Content-Type = %q, want text/html; charset=utf-8", ct)
	}

	rec = doRequest(h, http.MethodPost, "/login", url.Values{"username": {"admin"}, "password": {"secret"}}, nil, map[string]string{
		"Sec-Fetch-Site": "same-origin",
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("valid POST /login = %d (%q), want 303 -> /", rec.Code, rec.Header().Get("Location"))
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Fatal("expected session cookie after login")
	}
}

func TestAuthenticatedRepositoryRoutes(t *testing.T) {
	h, db := newTestServer(t)

	loginRec := doRequest(h, http.MethodPost, "/login", url.Values{"username": {"admin"}, "password": {"secret"}}, nil, map[string]string{
		"Sec-Fetch-Site": "same-origin",
	})
	cookies := loginRec.Result().Cookies()

	for _, path := range []string{
		"/repositories",
		"/repositories/cards",
		"/repositories/more?offset=0",
		"/repositories/42",
		"/repositories/42/edit",
	} {
		rec := doRequest(h, http.MethodGet, path, nil, cookies, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
	}

	updateRec := doRequest(h, http.MethodPost, "/repositories/42", url.Values{
		"note":       {"useful tool"},
		"categories": {"cli, go"},
		"tags":       {"stars, fast"},
	}, cookies, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if updateRec.Code != http.StatusOK {
		t.Fatalf("POST /repositories/42 = %d, want 200", updateRec.Code)
	}
	body := updateRec.Body.String()
	for _, want := range []string{"useful tool", "cli", "#stars"} {
		if !strings.Contains(body, want) {
			t.Fatalf("updated card missing %q", want)
		}
	}

	repo, err := db.RepositoryByID(context.Background(), 42)
	if err != nil || repo.Note != "useful tool" || len(repo.Categories) != 2 || len(repo.Tags) != 2 {
		t.Fatalf("persisted repo = %+v, err = %v", repo, err)
	}

	randomRec := doRequest(h, http.MethodGet, "/repositories/random", nil, cookies, nil)
	if randomRec.Code != http.StatusFound || randomRec.Header().Get("Location") != "https://github.com/cusox/watchend" {
		t.Fatalf("GET /repositories/random = %d (%q), want 302", randomRec.Code, randomRec.Header().Get("Location"))
	}

	statusRec := doRequest(h, http.MethodGet, "/repositories/sync/status", nil, cookies, nil)
	if statusRec.Code != http.StatusOK || statusRec.Header().Get("HX-Trigger") != "repositories-updated" {
		t.Fatalf("GET /repositories/sync/status = %d, HX-Trigger=%q", statusRec.Code, statusRec.Header().Get("HX-Trigger"))
	}

	logoutRec := doRequest(h, http.MethodPost, "/logout", url.Values{}, cookies, map[string]string{
		"Sec-Fetch-Site": "same-origin",
	})
	if logoutRec.Code != http.StatusSeeOther || logoutRec.Header().Get("Location") != "/login" {
		t.Fatalf("POST /logout = %d (%q), want 303 -> /login", logoutRec.Code, logoutRec.Header().Get("Location"))
	}

	afterLogout := doRequest(h, http.MethodGet, "/", nil, cookies, nil)
	if afterLogout.Code != http.StatusSeeOther || afterLogout.Header().Get("Location") != "/login" {
		t.Fatalf("GET / after logout = %d, want 303", afterLogout.Code)
	}
}
