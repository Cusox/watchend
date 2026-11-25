package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cusox/watchend/internal/github"
	"github.com/cusox/watchend/internal/store"
)

const repositoryPageSize = 24

func repoQuery(r *http.Request) (sort, direction, search string) {
	q := r.URL.Query()
	switch q.Get("sort") {
	case "stars", "updated", "name", "starred":
		sort = q.Get("sort")
	default:
		sort = "stars"
	}
	if q.Get("direction") == "asc" {
		direction = "asc"
	} else {
		direction = "desc"
	}
	search = q.Get("q")
	return sort, direction, search
}

func (s *Server) listPageData(r *http.Request, offset int) (pageData, error) {
	sort, direction, search := repoQuery(r)
	repos, hasMore, err := s.store.ListRepositories(r.Context(), repositoryPageSize, offset, sort, direction, search)
	if err != nil {
		return pageData{}, err
	}
	return pageData{
		Sort:         sort,
		Direction:    direction,
		Search:       search,
		Repositories: repos,
		Offset:       offset + len(repos),
		HasMore:      hasMore,
	}, nil
}

func (s *Server) repositories(w http.ResponseWriter, r *http.Request) {
	data, err := s.listPageData(r, 0)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	data.Title = "Repositories"
	if s.rssToken != "" {
		data.RSSURL = "/rss.xml?token=" + url.QueryEscape(s.rssToken)
	}
	s.render(w, http.StatusOK, "repositories", data)
}

func (s *Server) repositoryCards(w http.ResponseWriter, r *http.Request) {
	data, err := s.listPageData(r, 0)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	s.render(w, http.StatusOK, "repository-cards", data)
}

func (s *Server) moreRepositories(w http.ResponseWriter, r *http.Request) {
	offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
	if err != nil || offset < 0 || offset > 1000000 {
		http.Error(w, "invalid offset", http.StatusBadRequest)
		return
	}
	data, err := s.listPageData(r, offset)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	s.render(w, http.StatusOK, "repository-cards", data)
}

func (s *Server) randomRepository(w http.ResponseWriter, r *http.Request) {
	repo, err := s.store.RandomRepository(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "no matching repositories", http.StatusNotFound)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, repo.HTMLURL, http.StatusFound)
}

func parseRepoID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) loadRepository(w http.ResponseWriter, r *http.Request) (store.Repository, bool) {
	id, ok := parseRepoID(r)
	if !ok {
		http.Error(w, "invalid repository ID", http.StatusBadRequest)
		return store.Repository{}, false
	}
	repo, err := s.store.RepositoryByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return store.Repository{}, false
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return store.Repository{}, false
	}
	return repo, true
}

func (s *Server) repositoryCard(w http.ResponseWriter, r *http.Request) {
	if repo, ok := s.loadRepository(w, r); ok {
		s.render(w, http.StatusOK, "repository-card", repo)
	}
}

func (s *Server) editRepository(w http.ResponseWriter, r *http.Request) {
	if repo, ok := s.loadRepository(w, r); ok {
		s.render(w, http.StatusOK, "repository-edit", repo)
	}
}

func (s *Server) updateRepository(w http.ResponseWriter, r *http.Request) {
	id, ok := parseRepoID(r)
	if !ok {
		http.Error(w, "invalid repository details", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	note := strings.TrimSpace(r.PostForm.Get("note"))
	if len(note) > 4000 {
		http.Error(w, "invalid repository details", http.StatusBadRequest)
		return
	}
	if err := s.store.UpdateRepositoryDetails(r.Context(), id, note, splitLabels(r.PostForm.Get("categories")), splitLabels(r.PostForm.Get("tags"))); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	repo, err := s.store.RepositoryByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	s.render(w, http.StatusOK, "repository-card", repo)
}

func splitLabels(value string) []string {
	var result []string
	seen := map[string]bool{}
	for item := range strings.SplitSeq(value, ",") {
		item = strings.TrimSpace(item)
		if item != "" && len(item) <= 64 && !seen[item] {
			result = append(result, item)
			seen[item] = true
		}
	}
	return result
}

func (s *Server) syncRepositories(w http.ResponseWriter, r *http.Request) {
	if err := s.syncer.Start(); err != nil {
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<p class="error">Sync is already running.</p>`))
			return
		}
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		s.writeSyncStatus(w, s.syncer.Status())
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) syncStatus(w http.ResponseWriter, _ *http.Request) {
	s.writeSyncStatus(w, s.syncer.Status())
}

func (s *Server) writeSyncStatus(w http.ResponseWriter, status github.SyncStatus) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status.Running {
		if status.Total > 0 {
			_, _ = fmt.Fprintf(
				w,
				`<span data-sync-running="true" hx-get="/repositories/sync/status" hx-trigger="load delay:500ms" hx-target="#sync-status" hx-swap="innerHTML">Syncing repositories: %d / %d</span>`,
				status.Current,
				status.Total,
			)
		} else {
			_, _ = w.Write([]byte(`<span data-sync-running="true" hx-get="/repositories/sync/status" hx-trigger="load delay:500ms" hx-target="#sync-status" hx-swap="innerHTML">Fetching starred repositories…</span>`))
		}
		return
	}
	if status.Error != "" {
		_, _ = fmt.Fprintf(w, `<span class="error">Sync failed: %s</span>`, template.HTMLEscapeString(status.Error))
		return
	}
	w.Header().Set("HX-Trigger", "repositories-updated")
	_, _ = w.Write([]byte(`<span class="notice">Repositories synchronized.</span>`))
}
