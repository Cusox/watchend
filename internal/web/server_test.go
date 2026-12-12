package web_test

import (
	"context"
	"encoding/xml"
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
	"github.com/cusox/watchend/internal/watch"
	"github.com/cusox/watchend/internal/web"
)

func newTestServer(t *testing.T) (http.Handler, *store.Store) {
	return newTestServerWithRSS(t, "")
}

func newTestServerWithRSS(t *testing.T, rssToken string) (http.Handler, *store.Store) {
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
		Checker:    watch.New(db),
		SessionTTL: time.Hour,
		RSSToken:   rssToken,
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

func TestRSSFeed(t *testing.T) {
	type rssDoc struct {
		Version string `xml:"version,attr"`
		Channel struct {
			Title string `xml:"title"`
			Items []struct {
				Title string `xml:"title"`
				GUID  struct {
					IsPermaLink bool   `xml:"isPermaLink,attr"`
					Value       string `xml:",chardata"`
				} `xml:"guid"`
				Description string `xml:"description"`
			} `xml:"item"`
		} `xml:"channel"`
	}

	login := func(h http.Handler) []*http.Cookie {
		t.Helper()
		rec := doRequest(h, http.MethodPost, "/login", url.Values{"username": {"admin"}, "password": {"secret"}}, nil, map[string]string{
			"Sec-Fetch-Site": "same-origin",
		})
		return rec.Result().Cookies()
	}

	hDisabled, _ := newTestServerWithRSS(t, "")
	if rec := doRequest(hDisabled, http.MethodGet, "/rss.xml", nil, nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled GET /rss.xml = %d, want 404", rec.Code)
	}
	if rec := doRequest(hDisabled, http.MethodGet, "/repositories", nil, login(hDisabled), nil); strings.Contains(rec.Body.String(), "/rss.xml") {
		t.Fatal("disabled RSS should not render /rss.xml link in nav")
	}

	h, db := newTestServerWithRSS(t, "rss-secret")
	for _, target := range []string{"/rss.xml", "/rss.xml?token=wrong"} {
		if rec := doRequest(h, http.MethodGet, target, nil, nil, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s = %d, want 401", target, rec.Code)
		}
	}

	if err := db.UpdateRepositoryDetails(context.Background(), 42, "useful tool", []string{"cli"}, []string{"stars"}); err != nil {
		t.Fatalf("update repo details: %v", err)
	}

	now := time.Now()
	yesterday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -1)
	yesterdayDate := yesterday.Format("2006-01-02")

	wItem, err := db.CreateWatch(context.Background(), "demo/project", "github", "demo/project")
	if err != nil {
		t.Fatalf("create watch: %v", err)
	}
	if err := db.InsertWatchUpdate(context.Background(), store.WatchUpdate{
		WatchID:     wItem.ID,
		WatchName:   wItem.Name,
		WatchKind:   wItem.Kind,
		EntryKey:    "v2.0.0",
		Version:     "v2.0.0",
		Title:       "v2.0.0",
		URL:         "https://github.com/demo/project/releases/tag/v2.0.0",
		Changelog:   "Major release notes",
		PublishedAt: yesterday.UTC(),
		DetectedAt:  yesterday.UTC(),
		DigestDate:  yesterdayDate,
	}); err != nil {
		t.Fatalf("insert watch update: %v", err)
	}

	rec1 := doRequest(h, http.MethodGet, "/rss.xml?token=rss-secret", nil, nil, nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET /rss.xml = %d, want 200", rec1.Code)
	}
	if ct := rec1.Header().Get("Content-Type"); ct != "application/rss+xml; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want application/rss+xml; charset=utf-8", ct)
	}

	var doc rssDoc
	if err := xml.Unmarshal(rec1.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal RSS XML: %v", err)
	}
	if doc.Version != "2.0" || len(doc.Channel.Items) != 15 {
		t.Fatalf("unexpected RSS doc: version=%q items=%d, want 15", doc.Version, len(doc.Channel.Items))
	}

	firstItem := doc.Channel.Items[0]
	if firstItem.GUID.IsPermaLink || firstItem.GUID.Value != "watchend-digest-"+yesterdayDate {
		t.Fatalf("unexpected first GUID: %+v, want watchend-digest-%s", firstItem.GUID, yesterdayDate)
	}
	for _, want := range []string{
		"Project Updates",
		"demo/project",
		"v2.0.0",
		"Major release notes",
		"Daily Random Stars",
		"https://github.com/cusox/watchend",
		"cusox/watchend",
		"1.2K",
		"Go",
		"useful tool",
		"cli",
		"#stars",
	} {
		if !strings.Contains(firstItem.Description, want) {
			t.Fatalf("yesterday RSS description missing %q in %q", want, firstItem.Description)
		}
	}

	secondItem := doc.Channel.Items[1]
	if strings.Contains(secondItem.Description, "Project Updates") {
		t.Fatalf("day without updates should omit Project Updates section: %q", secondItem.Description)
	}
	if !strings.Contains(secondItem.Description, "cusox/watchend") {
		t.Fatalf("day without updates should still include random stars: %q", secondItem.Description)
	}

	rec2 := doRequest(h, http.MethodGet, "/rss.xml?token=rss-secret", nil, nil, nil)
	if rec2.Body.String() != rec1.Body.String() {
		t.Fatal("consecutive same-day RSS responses differed")
	}

	if rec := doRequest(h, http.MethodGet, "/repositories", nil, login(h), nil); !strings.Contains(rec.Body.String(), "/rss.xml?token=rss-secret") {
		t.Fatal("enabled RSS should render /rss.xml?token=rss-secret link in nav")
	}

	if err := db.DeleteRepositoriesExcept(context.Background(), nil); err != nil {
		t.Fatalf("clear repos: %v", err)
	}
	if err := db.DeleteWatch(context.Background(), wItem.ID); err != nil {
		t.Fatalf("delete watch: %v", err)
	}
	recEmpty := doRequest(h, http.MethodGet, "/rss.xml?token=rss-secret", nil, nil, nil)
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("empty DB GET /rss.xml = %d, want 200", recEmpty.Code)
	}
	var emptyDoc rssDoc
	if err := xml.Unmarshal(recEmpty.Body.Bytes(), &emptyDoc); err != nil {
		t.Fatalf("unmarshal empty RSS XML: %v", err)
	}
	if len(emptyDoc.Channel.Items) != 0 {
		t.Fatalf("empty DB RSS items = %d, want 0", len(emptyDoc.Channel.Items))
	}
}

func TestWatchesRoutes(t *testing.T) {
	feedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>rel-1</id>
    <updated>2026-12-10T00:00:00Z</updated>
    <link href="https://git.example.com/org/app/releases/v1.0.0"/>
    <title>v1.0.0</title>
    <content>Initial release</content>
  </entry>
</feed>`))
	}))
	defer feedSrv.Close()

	h, db := newTestServer(t)
	loginRec := doRequest(h, http.MethodPost, "/login", url.Values{"username": {"admin"}, "password": {"secret"}}, nil, map[string]string{
		"Sec-Fetch-Site": "same-origin",
	})
	cookies := loginRec.Result().Cookies()

	if rec := doRequest(h, http.MethodGet, "/watches", nil, cookies, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /watches = %d, want 200", rec.Code)
	}

	badRec := doRequest(h, http.MethodPost, "/watches", url.Values{
		"kind":   {"bad"},
		"target": {"anything"},
	}, cookies, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid POST /watches = %d, want 400", badRec.Code)
	}

	addRec := doRequest(h, http.MethodPost, "/watches", url.Values{
		"kind":   {"feed"},
		"target": {feedSrv.URL + "/releases.atom"},
		"name":   {"my-app"},
	}, cookies, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if addRec.Code != http.StatusSeeOther || addRec.Header().Get("Location") != "/watches" {
		t.Fatalf("valid POST /watches = %d (%q), want 303 -> /watches", addRec.Code, addRec.Header().Get("Location"))
	}

	watches, err := db.ListWatches(context.Background())
	if err != nil || len(watches) != 1 {
		t.Fatalf("ListWatches = %+v, err = %v", watches, err)
	}
	if watches[0].Name != "my-app" || watches[0].LastVersion != "v1.0.0" || watches[0].LastCheckedAt.IsZero() {
		t.Fatalf("expected baselined watch, got %+v", watches[0])
	}

	checkRec := doRequest(h, http.MethodPost, "/watches/check", url.Values{}, cookies, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if checkRec.Code != http.StatusSeeOther || checkRec.Header().Get("Location") != "/watches" {
		t.Fatalf("POST /watches/check = %d, want 303 -> /watches", checkRec.Code)
	}

	delRec := doRequest(h, http.MethodPost, "/watches/1/delete", url.Values{}, cookies, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if delRec.Code != http.StatusSeeOther || delRec.Header().Get("Location") != "/watches" {
		t.Fatalf("POST /watches/1/delete = %d, want 303 -> /watches", delRec.Code)
	}
	watches, err = db.ListWatches(context.Background())
	if err != nil || len(watches) != 0 {
		t.Fatalf("after delete ListWatches = %+v, err = %v", watches, err)
	}
}
