package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/cusox/watchend/internal/github"
	"github.com/cusox/watchend/internal/store"
	"github.com/cusox/watchend/internal/watch"
	webassets "github.com/cusox/watchend/web"
)

const maxBodyBytes = 1 << 20

type Options struct {
	Store         *store.Store
	Syncer        *github.Syncer
	Checker       *watch.Checker
	SessionTTL    time.Duration
	SecureCookies bool
	RSSToken      string
	Logger        *slog.Logger
}

type Server struct {
	store     *store.Store
	syncer    *github.Syncer
	checker   *watch.Checker
	ttl       time.Duration
	secure    bool
	rssToken  string
	logger    *slog.Logger
	templates *template.Template
}

type pageData struct {
	Title        string
	Error        string
	RSSURL       string
	Sort         string
	Direction    string
	Search       string
	Repositories []store.Repository
	Watches      []store.Watch
	WatchUpdates []store.WatchUpdate
	Offset       int
	HasMore      bool
}

func New(opts Options) (http.Handler, error) {
	if opts.Store == nil {
		return nil, errors.New("web: store is required")
	}
	if opts.Syncer == nil {
		return nil, errors.New("web: syncer is required")
	}
	if opts.Checker == nil {
		return nil, errors.New("web: checker is required")
	}
	if opts.SessionTTL <= 0 {
		return nil, errors.New("web: session TTL must be positive")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	assets := assetVersionMap()
	funcs := template.FuncMap{
		"stars": formatStars,
		"asset": func(path string) string {
			if versioned, ok := assets[path]; ok {
				return versioned
			}
			return path
		},
	}

	t, err := template.New("").Funcs(funcs).ParseFS(
		webassets.Templates,
		"templates/*.html",
		"templates/pages/*.html",
	)
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}

	s := &Server{
		store:     opts.Store,
		syncer:    opts.Syncer,
		checker:   opts.Checker,
		ttl:       opts.SessionTTL,
		secure:    opts.SecureCookies,
		rssToken:  opts.RSSToken,
		logger:    opts.Logger,
		templates: t,
	}

	mux := http.NewServeMux()
	mux.Handle("GET /static/", s.static())
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("GET /rss.xml", s.rssFeed)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.Handle("POST /logout", s.auth(s.logout))
	mux.Handle("GET /", s.auth(s.repositories))
	mux.Handle("GET /repositories", s.auth(s.repositories))
	mux.Handle("GET /repositories/more", s.auth(s.moreRepositories))
	mux.Handle("GET /repositories/random", s.auth(s.randomRepository))
	mux.Handle("GET /repositories/cards", s.auth(s.repositoryCards))
	mux.Handle("GET /repositories/{id}", s.auth(s.repositoryCard))
	mux.Handle("GET /repositories/{id}/edit", s.auth(s.editRepository))
	mux.Handle("POST /repositories/{id}", s.auth(s.updateRepository))
	mux.Handle("POST /repositories/sync", s.auth(s.syncRepositories))
	mux.Handle("GET /repositories/sync/status", s.auth(s.syncStatus))
	mux.Handle("GET /watches", s.auth(s.watches))
	mux.Handle("POST /watches", s.auth(s.createWatch))
	mux.Handle("POST /watches/{id}/delete", s.auth(s.deleteWatch))
	mux.Handle("POST /watches/check", s.auth(s.checkWatches))

	csrf := http.NewCrossOriginProtection()
	return s.logging(s.recovery(s.security(s.limitBody(csrf.Handler(mux))))), nil
}

func (s *Server) static() http.Handler {
	files := http.FileServerFS(webassets.Static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		files.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	s.health(w, r)
}

func (s *Server) rssURL() string {
	if s.rssToken == "" {
		return ""
	}
	return "/rss.xml?token=" + url.QueryEscape(s.rssToken)
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.templates.ExecuteTemplate(w, name, data); err != nil {
		s.logger.Error("render template", "template", name, "error", err)
	}
}

func (s *Server) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) security(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.logger.Error("http panic", "error", v, "stack", string(debug.Stack()))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		s.logger.Info("http request", "method", r.Method, "path", r.URL.Path, "duration", time.Since(start))
	})
}

func formatStars(value int) string {
	if value < 1000 {
		return strconv.Itoa(value)
	}
	formatted := strconv.FormatFloat(float64(value)/1000, 'f', 1, 64)
	return strings.TrimSuffix(formatted, ".0") + "K"
}

func assetVersionMap() map[string]string {
	paths := []string{"static/app.css", "static/app.js", "static/htmx.min.js"}
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		data, err := fs.ReadFile(webassets.Static, p)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		out["/"+p] = "/" + p + "?v=" + hex.EncodeToString(sum[:4])
	}
	return out
}
