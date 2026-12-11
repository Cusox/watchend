package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type dockerRef struct {
	scheme      string
	registry    string
	repo        string
	tag         string
	isDockerHub bool
}

func parseDockerRef(raw string) (dockerRef, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n?#") || strings.Contains(s, "..") {
		return dockerRef{}, errors.New("invalid Docker image reference")
	}

	scheme := "https"
	if strings.HasPrefix(s, "http://") {
		scheme = "http"
		s = strings.TrimPrefix(s, "http://")
	} else if strings.HasPrefix(s, "https://") {
		s = strings.TrimPrefix(s, "https://")
	}
	if s == "" {
		return dockerRef{}, errors.New("invalid Docker image reference")
	}

	registry := "registry-1.docker.io"
	rest := s
	if first, after, ok := strings.Cut(s, "/"); ok {
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			if after == "" {
				return dockerRef{}, errors.New("invalid Docker image reference")
			}
			registry = first
			rest = after
		}
	}

	if registry == "docker.io" || registry == "index.docker.io" {
		registry = "registry-1.docker.io"
	}

	repo := rest
	var tag string
	lastSlash := strings.LastIndex(rest, "/")
	lastColon := strings.LastIndex(rest, ":")
	if lastColon > lastSlash {
		repo = rest[:lastColon]
		tag = rest[lastColon+1:]
		if repo == "" || tag == "" {
			return dockerRef{}, errors.New("invalid Docker image tag")
		}
	}
	if repo == "" {
		return dockerRef{}, errors.New("invalid Docker image reference")
	}

	isDockerHub := registry == "registry-1.docker.io"
	if isDockerHub && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}

	return dockerRef{
		scheme:      scheme,
		registry:    registry,
		repo:        repo,
		tag:         tag,
		isDockerHub: isDockerHub,
	}, nil
}

func dockerWebURL(ref dockerRef) string {
	if ref.isDockerHub {
		if strings.HasPrefix(ref.repo, "library/") {
			return "https://hub.docker.com/_/" + strings.TrimPrefix(ref.repo, "library/")
		}
		return "https://hub.docker.com/r/" + ref.repo
	}
	return fmt.Sprintf("%s://%s/%s", ref.scheme, ref.registry, ref.repo)
}

func fetchDocker(ctx context.Context, client *http.Client, dockerHubBaseURL, target string) ([]entry, error) {
	ref, err := parseDockerRef(target)
	if err != nil {
		return nil, err
	}

	if ref.tag != "" {
		return fetchDockerTagged(ctx, client, ref)
	}
	if ref.isDockerHub {
		return fetchDockerHubTags(ctx, client, dockerHubBaseURL, ref)
	}
	return fetchOCITags(ctx, client, ref)
}

func fetchDockerTagged(ctx context.Context, client *http.Client, ref dockerRef) ([]entry, error) {
	manifestURL := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", ref.scheme, ref.registry, ref.repo, ref.tag)
	accept := strings.Join([]string{
		"application/vnd.oci.image.index.v1+json",
		"application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.docker.distribution.manifest.v2+json",
	}, ", ")

	resp, body, err := doOCIRequest(ctx, client, http.MethodHead, manifestURL, accept)
	if err != nil {
		return nil, err
	}
	_ = body

	digest := strings.TrimSpace(resp.Header.Get("Docker-Content-Digest"))
	if digest == "" {
		return nil, errors.New("missing Docker-Content-Digest header")
	}

	shortDigest := strings.TrimPrefix(digest, "sha256:")
	if len(shortDigest) > 12 {
		shortDigest = shortDigest[:12]
	}

	lines := []string{
		fmt.Sprintf("Tag: %s", ref.tag),
		fmt.Sprintf("Digest: %s", digest),
	}

	if _, manifestBody, getErr := doOCIRequest(ctx, client, http.MethodGet, manifestURL, accept); getErr == nil {
		var manifest struct {
			Annotations map[string]string `json:"annotations"`
		}
		if json.Unmarshal(manifestBody, &manifest) == nil && len(manifest.Annotations) > 0 {
			for _, pair := range []struct{ key, label string }{
				{"org.opencontainers.image.version", "Version"},
				{"org.opencontainers.image.revision", "Revision"},
				{"org.opencontainers.image.source", "Source"},
				{"org.opencontainers.image.description", "Description"},
			} {
				if val := strings.TrimSpace(manifest.Annotations[pair.key]); val != "" {
					lines = append(lines, fmt.Sprintf("%s: %s", pair.label, val))
				}
			}
		}
	}

	label := fmt.Sprintf("%s (%s)", ref.tag, shortDigest)
	return []entry{{
		Key:         ref.tag + "@" + digest,
		Version:     label,
		Title:       label,
		URL:         dockerWebURL(ref),
		Changelog:   strings.Join(lines, "\n"),
		PublishedAt: time.Now().UTC(),
	}}, nil
}

func fetchDockerHubTags(ctx context.Context, client *http.Client, dockerHubBaseURL string, ref dockerRef) ([]entry, error) {
	tagsURL := fmt.Sprintf("%s/v2/repositories/%s/tags?page_size=25&ordering=last_updated", strings.TrimRight(dockerHubBaseURL, "/"), ref.repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tagsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "watchend")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Docker Hub API %s", resp.Status)
	}

	var payload struct {
		Results []struct {
			Name        string `json:"name"`
			Digest      string `json:"digest"`
			LastUpdated string `json:"last_updated"`
			Images      []struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"images"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxFeedBytes)).Decode(&payload); err != nil {
		return nil, err
	}

	webURL := dockerWebURL(ref)
	entries := make([]entry, 0, len(payload.Results))
	for _, t := range payload.Results {
		if t.Name == "" {
			continue
		}
		lines := []string{fmt.Sprintf("Tag: %s", t.Name)}
		if t.Digest != "" {
			lines = append(lines, fmt.Sprintf("Digest: %s", t.Digest))
		}
		if len(t.Images) > 0 {
			seenPlat := map[string]bool{}
			var plats []string
			for _, img := range t.Images {
				if img.OS == "" || img.Architecture == "" {
					continue
				}
				p := img.OS + "/" + img.Architecture
				if !seenPlat[p] {
					seenPlat[p] = true
					plats = append(plats, p)
				}
			}
			if len(plats) > 0 {
				lines = append(lines, fmt.Sprintf("Platforms: %s", strings.Join(plats, ", ")))
			}
		}
		pub := parseFeedTime(t.LastUpdated)
		if !pub.IsZero() {
			lines = append(lines, fmt.Sprintf("Updated: %s", pub.Format(time.RFC3339)))
		}
		entries = append(entries, entry{
			Key:         t.Name,
			Version:     t.Name,
			Title:       t.Name,
			URL:         webURL,
			Changelog:   strings.Join(lines, "\n"),
			PublishedAt: pub,
		})
	}
	return entries, nil
}

func fetchOCITags(ctx context.Context, client *http.Client, ref dockerRef) ([]entry, error) {
	tagsURL := fmt.Sprintf("%s://%s/v2/%s/tags/list", ref.scheme, ref.registry, ref.repo)
	_, body, err := doOCIRequest(ctx, client, http.MethodGet, tagsURL, "application/json")
	if err != nil {
		return nil, err
	}

	var payload struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}

	webURL := dockerWebURL(ref)
	entries := make([]entry, 0, len(payload.Tags))
	for i := len(payload.Tags) - 1; i >= 0; i-- {
		tag := payload.Tags[i]
		if tag == "" {
			continue
		}
		entries = append(entries, entry{
			Key:       tag,
			Version:   tag,
			Title:     tag,
			URL:       webURL,
			Changelog: "New tag: " + tag,
		})
	}
	return entries, nil
}

func doOCIRequest(ctx context.Context, client *http.Client, method, targetURL, accept string) (*http.Response, []byte, error) {
	send := func(bearer string) (*http.Response, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
		if err != nil {
			return nil, nil, err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		req.Header.Set("User-Agent", "watchend")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()

		var body []byte
		if method != http.MethodHead {
			body, err = io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes))
			if err != nil {
				return resp, nil, err
			}
		}
		return resp, body, nil
	}

	resp, body, err := send("")
	if err != nil {
		return nil, nil, err
	}

	if resp.StatusCode == http.StatusUnauthorized {
		if authHeader := resp.Header.Get("WWW-Authenticate"); authHeader != "" {
			if token, tokErr := fetchBearerToken(ctx, client, authHeader); tokErr == nil && token != "" {
				resp, body, err = send(token)
				if err != nil {
					return nil, nil, err
				}
			}
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, nil, fmt.Errorf("OCI registry %s", resp.Status)
	}
	return resp, body, nil
}

func fetchBearerToken(ctx context.Context, client *http.Client, challenge string) (string, error) {
	if len(challenge) < 7 || !strings.EqualFold(challenge[:7], "Bearer ") {
		return "", errors.New("unsupported auth scheme")
	}
	params := parseAuthParams(challenge[7:])
	realm := params["realm"]
	if realm == "" {
		return "", errors.New("missing bearer realm")
	}

	u, err := url.Parse(realm)
	if err != nil {
		return "", err
	}
	q := u.Query()
	if params["service"] != "" {
		q.Set("service", params["service"])
	}
	if params["scope"] != "" {
		q.Set("scope", params["scope"])
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "watchend")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("token endpoint %s", resp.Status)
	}

	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return "", err
	}
	if tok.Token != "" {
		return tok.Token, nil
	}
	return tok.AccessToken, nil
}

func parseAuthParams(s string) map[string]string {
	params := map[string]string{}
	for len(s) > 0 {
		s = strings.TrimLeft(s, ", \t")
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(s[:eq]))
		s = strings.TrimLeft(s[eq+1:], " \t")
		var val string
		if strings.HasPrefix(s, `"`) {
			s = s[1:]
			if end := strings.IndexByte(s, '"'); end >= 0 {
				val = s[:end]
				s = s[end+1:]
			} else {
				val = s
				s = ""
			}
		} else {
			if comma := strings.IndexByte(s, ','); comma >= 0 {
				val = strings.TrimSpace(s[:comma])
				s = s[comma+1:]
			} else {
				val = strings.TrimSpace(s)
				s = ""
			}
		}
		params[key] = val
	}
	return params
}
