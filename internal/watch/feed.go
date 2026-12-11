package watch

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxFeedBytes      = 4 << 20
	maxChangelogBytes = 16 << 10
)

type entry struct {
	Key         string
	Version     string
	Title       string
	URL         string
	Changelog   string
	PublishedAt time.Time
}

func NormalizeTarget(kind, rawTarget, rawName string) (target, name string, err error) {
	kind = strings.TrimSpace(kind)
	rawTarget = strings.TrimSpace(rawTarget)
	name = strings.TrimSpace(rawName)
	if rawTarget == "" {
		return "", "", errors.New("target must not be empty")
	}

	switch kind {
	case "github":
		s := rawTarget
		s = strings.TrimPrefix(s, "https://github.com/")
		s = strings.TrimPrefix(s, "http://github.com/")
		s = strings.TrimSuffix(s, "/")
		s = strings.TrimSuffix(s, "/releases.atom")
		s = strings.TrimSuffix(s, "/releases")
		s = strings.TrimSuffix(s, ".git")
		s = strings.Trim(s, "/")
		if strings.ContainsAny(s, " \t\r\n?#") || strings.Contains(s, "..") {
			return "", "", errors.New("invalid GitHub repository")
		}
		parts := strings.Split(s, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", "", errors.New("GitHub target must be owner/repo")
		}
		target = parts[0] + "/" + parts[1]
		if name == "" {
			name = target
		}
		return target, name, nil

	case "feed":
		u, err := url.Parse(rawTarget)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", "", errors.New("feed target must be an http:// or https:// URL")
		}
		target = u.String()
		if name == "" {
			name = u.Host + strings.TrimSuffix(u.Path, "/")
		}
		return target, name, nil

	case "docker":
		if _, err := parseDockerRef(rawTarget); err != nil {
			return "", "", err
		}
		if name == "" {
			name = rawTarget
		}
		return rawTarget, name, nil

	default:
		return "", "", errors.New("unsupported watch kind")
	}
}

type atomFeed struct {
	Entries []struct {
		ID        string `xml:"id"`
		Title     string `xml:"title"`
		Updated   string `xml:"updated"`
		Published string `xml:"published"`
		Content   string `xml:"content"`
		Summary   string `xml:"summary"`
		Links     []struct {
			Href string `xml:"href,attr"`
			Rel  string `xml:"rel,attr"`
		} `xml:"link"`
	} `xml:"entry"`
}

type rssFeedXML struct {
	Channel struct {
		Items []struct {
			GUID           string `xml:"guid"`
			Title          string `xml:"title"`
			Link           string `xml:"link"`
			PubDate        string `xml:"pubDate"`
			Description    string `xml:"description"`
			ContentEncoded string `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
		} `xml:"item"`
	} `xml:"channel"`
}

func fetchFeed(ctx context.Context, client *http.Client, feedURL string) ([]entry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/atom+xml, application/rss+xml, application/xml, text/xml")
	req.Header.Set("User-Agent", "watchend")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes))
	if err != nil {
		return nil, err
	}

	root, err := xmlRootElement(body)
	if err != nil {
		return nil, err
	}

	switch root {
	case "feed":
		var f atomFeed
		if err := xml.Unmarshal(body, &f); err != nil {
			return nil, err
		}
		entries := make([]entry, 0, len(f.Entries))
		for _, item := range f.Entries {
			var link string
			for _, l := range item.Links {
				if l.Rel == "" || l.Rel == "alternate" {
					link = resolveURL(feedURL, strings.TrimSpace(l.Href))
					break
				}
			}
			title := strings.TrimSpace(item.Title)
			key := strings.TrimSpace(item.ID)
			if key == "" {
				key = link
			}
			if key == "" {
				key = title
			}
			if key == "" {
				continue
			}
			if title == "" {
				title = key
			}
			rawBody := item.Content
			if strings.TrimSpace(rawBody) == "" {
				rawBody = item.Summary
			}
			pub := parseFeedTime(item.Updated)
			if pub.IsZero() {
				pub = parseFeedTime(item.Published)
			}
			entries = append(entries, entry{
				Key:         key,
				Version:     title,
				Title:       title,
				URL:         link,
				Changelog:   cleanChangelog(rawBody),
				PublishedAt: pub,
			})
		}
		return entries, nil

	case "rss":
		var f rssFeedXML
		if err := xml.Unmarshal(body, &f); err != nil {
			return nil, err
		}
		entries := make([]entry, 0, len(f.Channel.Items))
		for _, item := range f.Channel.Items {
			link := resolveURL(feedURL, strings.TrimSpace(item.Link))
			title := strings.TrimSpace(item.Title)
			key := strings.TrimSpace(item.GUID)
			if key == "" {
				key = link
			}
			if key == "" {
				key = title
			}
			if key == "" {
				continue
			}
			if title == "" {
				title = key
			}
			rawBody := item.ContentEncoded
			if strings.TrimSpace(rawBody) == "" {
				rawBody = item.Description
			}
			entries = append(entries, entry{
				Key:         key,
				Version:     title,
				Title:       title,
				URL:         link,
				Changelog:   cleanChangelog(rawBody),
				PublishedAt: parseFeedTime(item.PubDate),
			})
		}
		return entries, nil

	default:
		return nil, fmt.Errorf("unsupported feed root element %q", root)
	}
}

func xmlRootElement(data []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name.Local, nil
		}
	}
}

func resolveURL(baseRaw, refRaw string) string {
	if refRaw == "" {
		return ""
	}
	base, err := url.Parse(baseRaw)
	if err != nil {
		return refRaw
	}
	ref, err := url.Parse(refRaw)
	if err != nil {
		return refRaw
	}
	return base.ResolveReference(ref).String()
}

func parseFeedTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		time.RFC1123Z,
		time.RFC1123,
		time.RFC822Z,
		time.RFC822,
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 2 Jan 2006 15:04:05 MST",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func cleanChangelog(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw); {
		if raw[i] != '<' {
			b.WriteByte(raw[i])
			i++
			continue
		}
		end := strings.IndexByte(raw[i+1:], '>')
		if end < 0 {
			b.WriteString(raw[i:])
			break
		}
		tag := strings.ToLower(strings.TrimSpace(raw[i+1 : i+1+end]))
		name := tag
		if idx := strings.IndexAny(name, " \t\r\n"); idx >= 0 {
			name = name[:idx]
		}
		name = strings.TrimSuffix(name, "/")

		switch name {
		case "br", "/p", "/li", "/h1", "/h2", "/h3", "/h4", "/h5", "/h6", "/div", "/tr":
			b.WriteByte('\n')
		case "li":
			b.WriteString("\n- ")
		}
		i += end + 2
	}

	text := html.UnescapeString(b.String())
	text = strings.ReplaceAll(text, "\r\n", "\n")

	lines := strings.Split(text, "\n")
	cleaned := make([]string, 0, len(lines))
	blanks := 0
	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		if line == "" {
			blanks++
			if blanks > 1 {
				continue
			}
		} else {
			blanks = 0
		}
		cleaned = append(cleaned, line)
	}

	out := strings.TrimSpace(strings.Join(cleaned, "\n"))
	if len(out) > maxChangelogBytes {
		cut := maxChangelogBytes
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = strings.TrimRight(out[:cut], " \t\n") + "\n…"
	}
	return out
}
