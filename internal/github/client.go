package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const starredURL = "https://api.github.com/user/starred?sort=created&direction=asc&per_page=100"

type repository struct {
	ID            int64    `json:"id"`
	Name          string   `json:"name"`
	FullName      string   `json:"full_name"`
	Description   string   `json:"description"`
	HTMLURL       string   `json:"html_url"`
	DefaultBranch string   `json:"default_branch"`
	Stars         int      `json:"stargazers_count"`
	Archived      bool     `json:"archived"`
	Topics        []string `json:"topics"`
	Language      string   `json:"language"`
	License       struct {
		SPDXID string `json:"spdx_id"`
	} `json:"license"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Owner     struct {
		Login string `json:"login"`
	} `json:"owner"`
}

type star struct {
	StarredAt  time.Time  `json:"starred_at"`
	Repository repository `json:"repo"`
}

type client struct {
	httpClient *http.Client
	token      string
}

func newClient(httpClient *http.Client, token string) *client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &client{httpClient: httpClient, token: token}
}

func (c *client) eachStarsPage(ctx context.Context, consume func([]star, int) error) error {
	url := starredURL
	for url != "" {
		page, next, total, err := c.fetchStarsPage(ctx, url)
		if err != nil {
			return err
		}
		if err = consume(page, total); err != nil {
			return err
		}
		url = next
	}
	return nil
}

func (c *client) fetchStarsPage(ctx context.Context, url string) ([]star, string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", 0, err
	}
	req.Header.Set("Accept", "application/vnd.github.star+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, "", 0, fmt.Errorf("GitHub API %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	var stars []star
	if err = json.NewDecoder(resp.Body).Decode(&stars); err != nil {
		return nil, "", 0, err
	}

	link := resp.Header.Get("Link")
	return stars, nextLink(link), linkTotal(link, len(stars)), nil
}

func nextLink(value string) string {
	for part := range strings.SplitSeq(value, ",") {
		pieces := strings.Split(strings.TrimSpace(part), ";")
		if len(pieces) >= 2 && strings.Contains(pieces[1], `rel="next"`) {
			return strings.Trim(strings.TrimSpace(pieces[0]), "<>")
		}
	}
	return ""
}

func linkTotal(value string, fallback int) int {
	for part := range strings.SplitSeq(value, ",") {
		pieces := strings.Split(strings.TrimSpace(part), ";")
		if len(pieces) < 2 || !strings.Contains(pieces[1], `rel="last"`) {
			continue
		}
		start := strings.Index(pieces[0], "page=")
		if start < 0 {
			continue
		}
		page := strings.Trim(strings.TrimSpace(pieces[0][start+5:]), "<>&")
		if end := strings.IndexAny(page, "&>"); end >= 0 {
			page = page[:end]
		}
		if n, err := strconv.Atoi(page); err == nil {
			return n * 100
		}
	}
	return fallback
}
