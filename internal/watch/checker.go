package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cusox/watchend/internal/store"
)

var ErrAlreadyRunning = errors.New("watch check already running")

type Checker struct {
	db               *store.Store
	client           *http.Client
	mu               sync.Mutex
	running          bool
	githubBaseURL    string
	dockerHubBaseURL string
}

func New(db *store.Store) *Checker {
	return &Checker{
		db:               db,
		client:           &http.Client{Timeout: 30 * time.Second},
		githubBaseURL:    "https://github.com",
		dockerHubBaseURL: "https://hub.docker.com",
	}
}

func (c *Checker) CheckAll(ctx context.Context) error {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return ErrAlreadyRunning
	}
	c.running = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
	}()

	watches, err := c.db.ListWatches(ctx)
	if err != nil {
		return err
	}
	if len(watches) == 0 {
		return nil
	}

	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var errs []error

	for _, w := range watches {
		wg.Add(1)
		go func(w store.Watch) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errMu.Lock()
				errs = append(errs, ctx.Err())
				errMu.Unlock()
				return
			}
			defer func() { <-sem }()

			if err := c.CheckOne(ctx, w); err != nil {
				errMu.Lock()
				errs = append(errs, fmt.Errorf("%s: %w", w.Name, err))
				errMu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (c *Checker) CheckOne(ctx context.Context, w store.Watch) error {
	var entries []entry
	var err error

	switch w.Kind {
	case "github":
		feedURL := fmt.Sprintf("%s/%s/releases.atom", strings.TrimRight(c.githubBaseURL, "/"), w.Target)
		entries, err = fetchFeed(ctx, c.client, feedURL)
	case "feed":
		entries, err = fetchFeed(ctx, c.client, w.Target)
	case "docker":
		entries, err = fetchDocker(ctx, c.client, c.dockerHubBaseURL, w.Target)
	default:
		err = fmt.Errorf("unsupported watch kind %q", w.Kind)
	}

	if err != nil {
		_ = c.db.UpdateWatchError(ctx, w.ID, err.Error())
		return err
	}

	var existing []string
	if w.LastSeen != "" {
		_ = json.Unmarshal([]byte(w.LastSeen), &existing)
	}
	seenSet := make(map[string]bool, len(existing))
	for _, k := range existing {
		seenSet[k] = true
	}

	var newEntries []entry
	for _, e := range entries {
		if !seenSet[e.Key] {
			newEntries = append(newEntries, e)
		}
	}

	now := time.Now()
	isBaseline := w.LastCheckedAt.IsZero()
	if !isBaseline && len(newEntries) > 0 {
		limit := min(10, len(newEntries))
		digestDate := now.In(time.Local).Format("2006-01-02")
		for _, e := range newEntries[:limit] {
			pub := e.PublishedAt
			if pub.IsZero() {
				pub = now.UTC()
			}
			if err := c.db.InsertWatchUpdate(ctx, store.WatchUpdate{
				WatchID:     w.ID,
				WatchName:   w.Name,
				WatchKind:   w.Kind,
				EntryKey:    e.Key,
				Version:     e.Version,
				Title:       e.Title,
				URL:         e.URL,
				Changelog:   e.Changelog,
				PublishedAt: pub,
				DetectedAt:  now.UTC(),
				DigestDate:  digestDate,
			}); err != nil {
				return err
			}
		}
	}

	updatedSeen := buildUpdatedSeen(w, entries, newEntries, existing)
	encodedSeen, err := json.Marshal(updatedSeen)
	if err != nil {
		return err
	}

	lastVersion := w.LastVersion
	if len(entries) > 0 {
		lastVersion = entries[0].Version
	}
	return c.db.UpdateWatchState(ctx, w.ID, lastVersion, string(encodedSeen), now.UTC())
}

func buildUpdatedSeen(w store.Watch, entries, newEntries []entry, existing []string) []string {
	if w.Kind == "docker" {
		if ref, err := parseDockerRef(w.Target); err == nil && ref.tag != "" {
			if len(entries) > 0 {
				return []string{entries[0].Key}
			}
			return existing
		}
		return dedupeCap(collectKeys(entries), existing, 2000)
	}
	return dedupeCap(collectKeys(newEntries), existing, 200)
}

func collectKeys(entries []entry) []string {
	keys := make([]string, len(entries))
	for i, e := range entries {
		keys[i] = e.Key
	}
	return keys
}

func dedupeCap(primary, secondary []string, capLimit int) []string {
	out := make([]string, 0, min(capLimit, len(primary)+len(secondary)))
	seen := make(map[string]bool, capLimit)
	for _, list := range [][]string{primary, secondary} {
		for _, k := range list {
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, k)
			if len(out) >= capLimit {
				return out
			}
		}
	}
	return out
}
