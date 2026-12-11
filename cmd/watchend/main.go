package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cusox/watchend/internal/config"
	"github.com/cusox/watchend/internal/github"
	"github.com/cusox/watchend/internal/store"
	"github.com/cusox/watchend/internal/watch"
	"github.com/cusox/watchend/internal/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("watchend stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return err
	}
	defer db.Close()

	if err = ensureAdmin(ctx, db, cfg.AdminUsername, cfg.AdminPassword); err != nil {
		return err
	}

	syncer := github.New(cfg.GitHubToken, db)
	checker := watch.New(db)
	handler, err := web.New(web.Options{
		Store:         db,
		Syncer:        syncer,
		Checker:       checker,
		SessionTTL:    cfg.SessionTTL,
		SecureCookies: cfg.SecureCookies,
		RSSToken:      cfg.RSSToken,
	})
	if err != nil {
		return err
	}

	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := db.DeleteExpiredSessions(ctx); err != nil {
					slog.Error("session cleanup failed", "error", err)
				}
				if err := db.DeleteOldWatchUpdates(ctx, time.Now().AddDate(0, 0, -30).Format("2006-01-02")); err != nil {
					slog.Error("watch updates cleanup failed", "error", err)
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	go func() {
		ticker := time.NewTicker(cfg.CheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := checker.CheckAll(ctx); err != nil && !errors.Is(err, watch.ErrAlreadyRunning) {
					slog.Error("watch check failed", "error", err)
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	go func() {
		ticker := time.NewTicker(cfg.SyncInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := syncer.Sync(ctx); err != nil && !errors.Is(err, github.ErrAlreadyRunning) {
					slog.Error("automatic sync failed", "error", err)
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	shutdownDone := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		shutdownDone <- server.Shutdown(shutdownCtx)
	}()

	slog.Info("watchend listening", "address", cfg.Addr)

	err = server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return <-shutdownDone
	}
	return err
}

func ensureAdmin(ctx context.Context, db *store.Store, username, password string) error {
	u, err := db.UserByUsername(ctx, username)
	if err == nil {
		if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) == nil {
			return nil
		}
		legacy := sha256.Sum256([]byte(password))
		if subtle.ConstantTimeCompare([]byte(u.PasswordHash), legacy[:]) != 1 {
			return errors.New("admin user exists with an invalid password")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		return db.UpdatePasswordHash(ctx, u.ID, string(hash))
	}

	if !errors.Is(err, store.ErrNotFound) {
		return err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}

	_, err = db.CreateUser(ctx, username, string(hash))
	return err
}
