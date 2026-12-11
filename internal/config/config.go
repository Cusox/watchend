package config

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultAddr          = ":3000"
	defaultDatabasePath  = "/data/watchend.db"
	defaultAdminUsername = "admin"
	defaultSyncInterval  = 6 * time.Hour
	defaultCheckInterval = time.Hour
	defaultSessionTTL    = 30 * 24 * time.Hour
)

type Config struct {
	Addr          string
	DatabasePath  string
	AdminUsername string
	AdminPassword string
	SyncInterval  time.Duration
	CheckInterval time.Duration
	SessionTTL    time.Duration
	SecureCookies bool
	GitHubToken   string
	RSSToken      string
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func Load() (Config, error) {
	cfg := Config{
		Addr:          envOr("WATCHEND_ADDR", defaultAddr),
		DatabasePath:  envOr("WATCHEND_DATABASE_PATH", defaultDatabasePath),
		AdminUsername: envOr("WATCHEND_ADMIN_USERNAME", defaultAdminUsername),
		AdminPassword: strings.TrimSpace(os.Getenv("WATCHEND_ADMIN_PASSWORD")),
		SyncInterval:  defaultSyncInterval,
		CheckInterval: defaultCheckInterval,
		SessionTTL:    defaultSessionTTL,
		SecureCookies: true,
		GitHubToken:   strings.TrimSpace(os.Getenv("WATCHEND_GITHUB_TOKEN")),
		RSSToken:      strings.TrimSpace(os.Getenv("WATCHEND_RSS_TOKEN")),
	}

	if cfg.AdminPassword == "" {
		return Config{}, errors.New("WATCHEND_ADMIN_PASSWORD must not be empty")
	}

	if raw := strings.TrimSpace(os.Getenv("WATCHEND_SYNC_INTERVAL")); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil || interval <= 0 {
			return Config{}, errors.New("WATCHEND_SYNC_INTERVAL must be a positive duration")
		}
		cfg.SyncInterval = interval
	}

	if raw := strings.TrimSpace(os.Getenv("WATCHEND_CHECK_INTERVAL")); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil || interval <= 0 {
			return Config{}, errors.New("WATCHEND_CHECK_INTERVAL must be a positive duration")
		}
		cfg.CheckInterval = interval
	}

	if raw, ok := os.LookupEnv("WATCHEND_SECURE_COOKIES"); ok {
		secureCookies, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, errors.New("WATCHEND_SECURE_COOKIES must be a boolean")
		}
		cfg.SecureCookies = secureCookies
	}

	if cfg.GitHubToken == "" {
		return Config{}, errors.New("WATCHEND_GITHUB_TOKEN must not be empty")
	}

	return cfg, nil
}
