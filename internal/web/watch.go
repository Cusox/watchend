package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/cusox/watchend/internal/store"
	"github.com/cusox/watchend/internal/watch"
)

func (s *Server) watchesPageData(ctx context.Context, errMsg string) (pageData, error) {
	watches, err := s.store.ListWatches(ctx)
	if err != nil {
		return pageData{}, err
	}
	updates, err := s.store.ListRecentWatchUpdates(ctx, 30)
	if err != nil {
		return pageData{}, err
	}
	return pageData{
		Title:        "Watches",
		Error:        errMsg,
		RSSURL:       s.rssURL(),
		Watches:      watches,
		WatchUpdates: updates,
	}, nil
}

func (s *Server) watches(w http.ResponseWriter, r *http.Request) {
	data, err := s.watchesPageData(r.Context(), "")
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	s.render(w, http.StatusOK, "watches", data)
}

func (s *Server) createWatch(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	kind := strings.TrimSpace(r.PostForm.Get("kind"))
	target, name, err := watch.NormalizeTarget(kind, r.PostForm.Get("target"), r.PostForm.Get("name"))
	if err != nil {
		data, dataErr := s.watchesPageData(r.Context(), err.Error())
		if dataErr != nil {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		s.render(w, http.StatusBadRequest, "watches", data)
		return
	}

	created, err := s.store.CreateWatch(r.Context(), name, kind, target)
	if err != nil {
		if errors.Is(err, store.ErrAlreadyExists) {
			data, dataErr := s.watchesPageData(r.Context(), "This project is already tracked.")
			if dataErr != nil {
				http.Error(w, "internal server error", http.StatusInternalServerError)
				return
			}
			s.render(w, http.StatusConflict, "watches", data)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	checkCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	_ = s.checker.CheckOne(checkCtx, created)

	http.Redirect(w, r, "/watches", http.StatusSeeOther)
}

func (s *Server) deleteWatch(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		http.Error(w, "invalid watch ID", http.StatusBadRequest)
		return
	}
	if err := s.store.DeleteWatch(r.Context(), id); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/watches", http.StatusSeeOther)
}

func (s *Server) checkWatches(w http.ResponseWriter, r *http.Request) {
	checkCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.checker.CheckAll(checkCtx); err != nil && !errors.Is(err, watch.ErrAlreadyRunning) {
		s.logger.Warn("manual watch check completed with errors", "error", err)
	}
	http.Redirect(w, r, "/watches", http.StatusSeeOther)
}
