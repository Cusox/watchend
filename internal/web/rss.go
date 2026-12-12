package web

import (
	"crypto/subtle"
	"encoding/xml"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/cusox/watchend/internal/store"
)

const (
	rssDailyLimit  = 10
	rssHistoryDays = 15
)

type rssFeed struct {
	XMLName xml.Name   `xml:"rss"`
	Version string     `xml:"version,attr"`
	Channel rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title         string    `xml:"title"`
	Link          string    `xml:"link"`
	Description   string    `xml:"description"`
	LastBuildDate string    `xml:"lastBuildDate"`
	Items         []rssItem `xml:"item"`
}

type rssItem struct {
	Title       string  `xml:"title"`
	Link        string  `xml:"link"`
	GUID        rssGUID `xml:"guid"`
	PubDate     string  `xml:"pubDate"`
	Description string  `xml:"description"`
}

type rssGUID struct {
	IsPermaLink bool   `xml:"isPermaLink,attr"`
	Value       string `xml:",chardata"`
}

func (s *Server) rssFeed(w http.ResponseWriter, r *http.Request) {
	if s.rssToken == "" {
		http.NotFound(w, r)
		return
	}

	token := r.URL.Query().Get("token")
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.rssToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	now := time.Now()
	loc := now.Location()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	startDate := todayStart.AddDate(0, 0, -rssHistoryDays).Format("2006-01-02")
	endDate := todayStart.AddDate(0, 0, -1).Format("2006-01-02")

	updates, err := s.store.ListWatchUpdatesByDateRange(r.Context(), startDate, endDate)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	updatesByDate := make(map[string][]store.WatchUpdate)
	for _, u := range updates {
		updatesByDate[u.DigestDate] = append(updatesByDate[u.DigestDate], u)
	}

	homeURL := requestBaseURL(r) + "/"
	feed := rssFeed{
		Version: "2.0",
		Channel: rssChannel{
			Title:         "watchend",
			Link:          homeURL,
			Description:   "Daily tracked project updates and random GitHub starred repositories",
			LastBuildDate: todayStart.Format(time.RFC1123Z),
		},
	}

	for i := 1; i <= rssHistoryDays; i++ {
		day := todayStart.AddDate(0, 0, -i)
		date := day.Format("2006-01-02")
		dayUpdates := updatesByDate[date]

		repos, err := s.store.DailyRandomRepositories(r.Context(), date, rssDailyLimit)
		if err != nil {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if len(dayUpdates) == 0 && len(repos) == 0 {
			continue
		}

		title := fmt.Sprintf("watchend Daily Stars (%s)", date)
		if len(dayUpdates) > 0 {
			title = fmt.Sprintf("watchend Daily Digest (%s) · %d updates", date, len(dayUpdates))
		}

		publishTime := day.AddDate(0, 0, 1)
		feed.Channel.Items = append(feed.Channel.Items, rssItem{
			Title: title,
			Link:  homeURL,
			GUID: rssGUID{
				IsPermaLink: false,
				Value:       "watchend-digest-" + date,
			},
			PubDate:     publishTime.Format(time.RFC1123Z),
			Description: formatDailyRSSDescription(dayUpdates, repos),
		})
	}

	payload, err := xml.MarshalIndent(feed, "", "  ")
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(payload)
}

func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); forwarded == "http" || forwarded == "https" {
		scheme = forwarded
	}
	host := r.Host
	if forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); forwarded != "" {
		host = forwarded
	}
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}

func formatDailyRSSDescription(updates []store.WatchUpdate, repos []store.Repository) string {
	var b strings.Builder
	if len(updates) > 0 {
		b.WriteString("<h2>Project Updates</h2>")
		for _, u := range updates {
			b.WriteString("<h3>")
			heading := u.WatchName + " — " + u.Title
			if u.Version != "" && !strings.Contains(u.Title, u.Version) {
				heading += " (" + u.Version + ")"
			}
			if u.URL != "" {
				b.WriteString(`<a href="`)
				b.WriteString(html.EscapeString(u.URL))
				b.WriteString(`">`)
				b.WriteString(html.EscapeString(heading))
				b.WriteString("</a>")
			} else {
				b.WriteString(html.EscapeString(heading))
			}
			b.WriteString(" <small>[")
			b.WriteString(html.EscapeString(u.WatchKind))
			b.WriteString("]</small></h3>")
			if u.Changelog != "" {
				b.WriteString(`<pre style="white-space:pre-wrap">`)
				b.WriteString(html.EscapeString(u.Changelog))
				b.WriteString("</pre>")
			}
		}
	}
	if len(repos) > 0 {
		if len(updates) > 0 {
			b.WriteString("<h2>Daily Random Stars</h2>")
		}
		b.WriteString(formatRSSDescription(repos))
	}
	return b.String()
}

func formatRSSDescription(repos []store.Repository) string {
	var b strings.Builder
	b.WriteString("<ol>")
	for _, repo := range repos {
		b.WriteString("<li><p><a href=\"")
		b.WriteString(html.EscapeString(repo.HTMLURL))
		b.WriteString("\"><strong>")
		b.WriteString(html.EscapeString(repo.FullName))
		b.WriteString("</strong></a> (")

		meta := make([]string, 0, 3)
		if repo.Language != "" {
			meta = append(meta, html.EscapeString(repo.Language))
		}
		meta = append(meta, "★ "+formatStars(repo.Stars))
		if repo.Archived {
			meta = append(meta, "archived")
		}
		b.WriteString(strings.Join(meta, " · "))
		b.WriteString(")</p>")

		if repo.Description != "" {
			b.WriteString("<p>")
			b.WriteString(html.EscapeString(repo.Description))
			b.WriteString("</p>")
		}
		if repo.Note != "" {
			b.WriteString("<blockquote>")
			b.WriteString(html.EscapeString(repo.Note))
			b.WriteString("</blockquote>")
		}
		if len(repo.Categories) > 0 || len(repo.Tags) > 0 {
			var labels []string
			if len(repo.Categories) > 0 {
				cats := make([]string, len(repo.Categories))
				for i, c := range repo.Categories {
					cats[i] = html.EscapeString(c)
				}
				labels = append(labels, "Categories: "+strings.Join(cats, ", "))
			}
			if len(repo.Tags) > 0 {
				tags := make([]string, len(repo.Tags))
				for i, tag := range repo.Tags {
					tags[i] = "#" + html.EscapeString(tag)
				}
				labels = append(labels, "Tags: "+strings.Join(tags, ", "))
			}
			b.WriteString("<p>")
			b.WriteString(strings.Join(labels, " · "))
			b.WriteString("</p>")
		}
		b.WriteString("</li>")
	}
	b.WriteString("</ol>")
	return b.String()
}
