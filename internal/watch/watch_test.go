package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cusox/watchend/internal/store"
)

func openTestDB(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "watchend.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestNormalizeTarget(t *testing.T) {
	cases := []struct {
		kind, raw, name string
		wantTarget      string
		wantName        string
		wantErr         bool
	}{
		{kind: "github", raw: "golang/go", wantTarget: "golang/go", wantName: "golang/go"},
		{kind: "github", raw: "https://github.com/golang/go/releases.atom", name: "Go", wantTarget: "golang/go", wantName: "Go"},
		{kind: "github", raw: "https://github.com/golang/go.git", wantTarget: "golang/go", wantName: "golang/go"},
		{kind: "github", raw: "invalid", wantErr: true},
		{kind: "feed", raw: "https://git.example.com/org/repo/releases.rss", wantTarget: "https://git.example.com/org/repo/releases.rss", wantName: "git.example.com/org/repo/releases.rss"},
		{kind: "feed", raw: "ftp://example.com/feed", wantErr: true},
		{kind: "docker", raw: "nginx", wantTarget: "nginx", wantName: "nginx"},
		{kind: "docker", raw: "nginx:alpine", wantTarget: "nginx:alpine", wantName: "nginx:alpine"},
		{kind: "docker", raw: "ghcr.io/owner/app:latest", wantTarget: "ghcr.io/owner/app:latest", wantName: "ghcr.io/owner/app:latest"},
		{kind: "docker", raw: "localhost:5000/app:v1", wantTarget: "localhost:5000/app:v1", wantName: "localhost:5000/app:v1"},
		{kind: "docker", raw: "bad ref", wantErr: true},
		{kind: "unknown", raw: "foo", wantErr: true},
	}

	for _, tc := range cases {
		target, name, err := NormalizeTarget(tc.kind, tc.raw, tc.name)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("NormalizeTarget(%q, %q) expected error", tc.kind, tc.raw)
			}
			continue
		}
		if err != nil {
			t.Fatalf("NormalizeTarget(%q, %q) unexpected error: %v", tc.kind, tc.raw, err)
		}
		if target != tc.wantTarget || name != tc.wantName {
			t.Fatalf("NormalizeTarget(%q, %q) = (%q, %q), want (%q, %q)", tc.kind, tc.raw, target, name, tc.wantTarget, tc.wantName)
		}
	}
}

func TestCheckGitHubAtomBaselineAndUpdate(t *testing.T) {
	var stage atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/owner/repo/releases.atom" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/atom+xml")
		if stage.Load() == 0 {
			_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/v1.0.0</id>
    <updated>2026-12-10T10:00:00Z</updated>
    <link rel="alternate" type="text/html" href="/owner/repo/releases/tag/v1.0.0"/>
    <title>v1.0.0</title>
    <content type="html">&lt;p&gt;Initial release&lt;/p&gt;</content>
  </entry>
</feed>`)
			return
		}
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/v1.1.0</id>
    <updated>2026-12-11T10:00:00Z</updated>
    <link rel="alternate" type="text/html" href="/owner/repo/releases/tag/v1.1.0"/>
    <title>v1.1.0</title>
    <content type="html">&lt;h2&gt;Changes&lt;/h2&gt;&lt;ul&gt;&lt;li&gt;Fix &amp;amp; improve&lt;/li&gt;&lt;li&gt;Add RSS&lt;/li&gt;&lt;/ul&gt;</content>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v1.0.0</id>
    <updated>2026-12-10T10:00:00Z</updated>
    <link rel="alternate" type="text/html" href="/owner/repo/releases/tag/v1.0.0"/>
    <title>v1.0.0</title>
    <content type="html">&lt;p&gt;Initial release&lt;/p&gt;</content>
  </entry>
</feed>`)
	}))
	defer srv.Close()

	db := openTestDB(t)
	ctx := context.Background()
	w, err := db.CreateWatch(ctx, "owner/repo", "github", "owner/repo")
	if err != nil {
		t.Fatalf("CreateWatch: %v", err)
	}

	checker := New(db)
	checker.githubBaseURL = srv.URL

	if err := checker.CheckOne(ctx, w); err != nil {
		t.Fatalf("baseline CheckOne: %v", err)
	}
	updates, err := db.ListRecentWatchUpdates(ctx, 10)
	if err != nil || len(updates) != 0 {
		t.Fatalf("baseline should not emit updates, got %+v, err=%v", updates, err)
	}

	w, err = db.WatchByID(ctx, w.ID)
	if err != nil {
		t.Fatalf("WatchByID: %v", err)
	}
	if w.LastVersion != "v1.0.0" || w.LastCheckedAt.IsZero() {
		t.Fatalf("unexpected baseline state: %+v", w)
	}

	stage.Store(1)
	if err := checker.CheckOne(ctx, w); err != nil {
		t.Fatalf("second CheckOne: %v", err)
	}
	updates, err = db.ListRecentWatchUpdates(ctx, 10)
	if err != nil || len(updates) != 1 {
		t.Fatalf("expected 1 update, got %+v, err=%v", updates, err)
	}
	u := updates[0]
	if u.Version != "v1.1.0" || u.URL != srv.URL+"/owner/repo/releases/tag/v1.1.0" {
		t.Fatalf("unexpected update metadata: %+v", u)
	}
	if !strings.Contains(u.Changelog, "- Fix & improve") || !strings.Contains(u.Changelog, "- Add RSS") {
		t.Fatalf("unexpected cleaned changelog: %q", u.Changelog)
	}
}

func TestCheckRSS2Feed(t *testing.T) {
	var stage atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		if stage.Load() == 0 {
			_, _ = fmt.Fprint(w, `<rss version="2.0"><channel><title>Releases</title><item><guid>g-1</guid><title>1.0</title><link>/rel/1.0</link><pubDate>Thu, 10 Dec 2026 08:00:00 +0000</pubDate><description>First</description></item></channel></rss>`)
			return
		}
		_, _ = fmt.Fprint(w, `<rss version="2.0" xmlns:content="http://purl.org/rss/1.0/modules/content/"><channel><title>Releases</title><item><guid>g-2</guid><title>2.0</title><link>/rel/2.0</link><pubDate>Fri, 11 Dec 2026 08:00:00 +0000</pubDate><description>Fallback</description><content:encoded>&lt;p&gt;Full &lt;b&gt;notes&lt;/b&gt;&lt;/p&gt;</content:encoded></item></channel></rss>`)
	}))
	defer srv.Close()

	db := openTestDB(t)
	ctx := context.Background()
	w, err := db.CreateWatch(ctx, "gitea-repo", "feed", srv.URL+"/releases.rss")
	if err != nil {
		t.Fatalf("CreateWatch: %v", err)
	}

	checker := New(db)
	if err := checker.CheckOne(ctx, w); err != nil {
		t.Fatalf("baseline CheckOne: %v", err)
	}

	w, _ = db.WatchByID(ctx, w.ID)
	stage.Store(1)
	if err := checker.CheckOne(ctx, w); err != nil {
		t.Fatalf("second CheckOne: %v", err)
	}

	updates, err := db.ListRecentWatchUpdates(ctx, 10)
	if err != nil || len(updates) != 1 {
		t.Fatalf("expected 1 RSS update, got %+v, err=%v", updates, err)
	}
	if updates[0].Changelog != "Full notes" || updates[0].URL != srv.URL+"/rel/2.0" {
		t.Fatalf("unexpected RSS update: %+v", updates[0])
	}
}

func TestCheckDockerHubAndOCI(t *testing.T) {
	// 1. Docker Hub untagged tags test
	var hubStage atomic.Int32
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/repositories/library/nginx/tags" {
			http.NotFound(w, r)
			return
		}
		type img struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		}
		type res struct {
			Name        string `json:"name"`
			Digest      string `json:"digest"`
			LastUpdated string `json:"last_updated"`
			Images      []img  `json:"images"`
		}
		items := []res{{
			Name:        "1.26",
			Digest:      "sha256:aaaa",
			LastUpdated: "2026-12-10T00:00:00Z",
			Images:      []img{{OS: "linux", Architecture: "amd64"}},
		}}
		if hubStage.Load() == 1 {
			items = append([]res{{
				Name:        "1.27",
				Digest:      "sha256:bbbb",
				LastUpdated: "2026-12-11T00:00:00Z",
				Images:      []img{{OS: "linux", Architecture: "amd64"}, {OS: "linux", Architecture: "arm64"}},
			}}, items...)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": items})
	}))
	defer hubSrv.Close()

	db := openTestDB(t)
	ctx := context.Background()
	hubWatch, err := db.CreateWatch(ctx, "nginx", "docker", "nginx")
	if err != nil {
		t.Fatalf("CreateWatch nginx: %v", err)
	}

	checker := New(db)
	checker.dockerHubBaseURL = hubSrv.URL

	if err := checker.CheckOne(ctx, hubWatch); err != nil {
		t.Fatalf("hub baseline: %v", err)
	}
	hubWatch, _ = db.WatchByID(ctx, hubWatch.ID)
	hubStage.Store(1)
	if err := checker.CheckOne(ctx, hubWatch); err != nil {
		t.Fatalf("hub second check: %v", err)
	}

	updates, err := db.ListRecentWatchUpdates(ctx, 10)
	if err != nil || len(updates) != 1 || updates[0].Version != "1.27" {
		t.Fatalf("expected 1 docker hub update 1.27, got %+v, err=%v", updates, err)
	}
	if !strings.Contains(updates[0].Changelog, "linux/arm64") {
		t.Fatalf("expected platform info in changelog, got %q", updates[0].Changelog)
	}

	// 2. OCI Registry v2 tagged manifest digest with Bearer auth test
	var ociStage atomic.Int32
	var ociSrv *httptest.Server
	ociSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "tok-123"})
		case "/v2/org/app/manifests/latest":
			if r.Header.Get("Authorization") != "Bearer tok-123" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="reg",scope="repository:org/app:pull"`, ociSrv.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			digest := "sha256:111111111111222222222222333333333333"
			version := "1.0.0"
			if ociStage.Load() == 1 {
				digest = "sha256:abcdef1234567890abcdef1234567890abcd"
				version = "1.0.1"
			}
			w.Header().Set("Docker-Content-Digest", digest)
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"annotations": map[string]string{
					"org.opencontainers.image.version":     version,
					"org.opencontainers.image.description": "App container",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ociSrv.Close()

	ociWatch, err := db.CreateWatch(ctx, "app", "docker", ociSrv.URL+"/org/app:latest")
	if err != nil {
		t.Fatalf("CreateWatch oci: %v", err)
	}
	if err := checker.CheckOne(ctx, ociWatch); err != nil {
		t.Fatalf("oci baseline: %v", err)
	}
	ociWatch, _ = db.WatchByID(ctx, ociWatch.ID)
	ociStage.Store(1)
	if err := checker.CheckOne(ctx, ociWatch); err != nil {
		t.Fatalf("oci second check: %v", err)
	}

	updates, err = db.ListRecentWatchUpdates(ctx, 10)
	if err != nil || len(updates) != 2 {
		t.Fatalf("expected 2 total updates, got %+v, err=%v", updates, err)
	}
	if !strings.Contains(updates[0].Version, "latest (abcdef123456)") || !strings.Contains(updates[0].Changelog, "Version: 1.0.1") {
		t.Fatalf("unexpected OCI update: %+v", updates[0])
	}
}
