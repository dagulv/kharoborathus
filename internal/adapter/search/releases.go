package discovery

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/dagulv/kharoborathus/internal/core/service/verification"
)

const (
	keptReleases = 60
	// Above keptReleases, so dropped items do not hide that there are more.
	releasesLimit = "?limit=100"
	releaseYears  = 2
)

type Pages interface {
	Page(ctx context.Context, l *slog.Logger, url string) ([]byte, string, error)
}

// ReleaseList reports whether a research query is an issuer's release list address.
func ReleaseList(query string) bool {
	return strings.HasPrefix(query, "https://")
}

// A list costs no search, so it is not reserved and every newest release is kept unfiltered.
func collectReleases(ctx context.Context, s searchStore, item SearchItem, pages Pages, l, il *slog.Logger) error {
	results := item.Results
	if item.SearchedAt == nil {
		var err error

		results, err = fetchReleases(ctx, s, item, pages, l, il)
		if err != nil || len(results) == 0 {
			return err
		}
	}

	kept := make([]int, min(len(results), keptReleases))
	for i := range kept {
		kept[i] = i
	}

	return saveKept(ctx, s, item, results, kept, l)
}

// Returns no results when the list was held back or rejected.
func fetchReleases(ctx context.Context, s searchStore, item SearchItem, pages Pages, l, il *slog.Logger) ([]SearchResult, error) {
	pending, err := s.PendingResults(ctx, dedupeWindow)
	if err != nil {
		return nil, err
	}

	if pending >= maxPendingResults {
		l.Info("search held back", "query", item.ID, "reason", "pending results", "pending", pending)
		return nil, nil
	}

	registered, err := s.ReleaseOrigin(ctx, item.ID)
	if err != nil {
		return nil, err
	}

	if !registered {
		return nil, rejectReleases(ctx, s, item.ID, l, "origin not registered")
	}

	page, final, err := pages.Page(ctx, il, item.Query+releasesLimit)
	if err != nil {
		return nil, rejectReleases(ctx, s, item.ID, l, err.Error())
	}

	u, err := url.Parse(final)
	if err != nil || u.Scheme+"://"+u.Host+u.EscapedPath() != item.Query {
		return nil, rejectReleases(ctx, s, item.ID, l, "moved to "+final)
	}

	results := releases(page, item.Query, time.Now().UTC().AddDate(-releaseYears, 0, 0))
	if len(results) == 0 {
		return nil, rejectReleases(ctx, s, item.ID, l, "no releases")
	}

	if err := s.SaveResults(ctx, item.ID, results); err != nil {
		return nil, fmt.Errorf("err save results %s: %w", item.ID, err)
	}

	return results, nil
}

func rejectReleases(ctx context.Context, s searchStore, id string, l *slog.Logger, reason string) error {
	l.Warn("release list rejected", "query", id, "reason", reason)

	if err := s.MarkRejected(ctx, id); err != nil {
		return fmt.Errorf("err mark rejected: %w", err)
	}

	return nil
}

func feed(p string) bool {
	return slices.Contains([]string{".json", ".rss", ".atom", ".xml"}, path.Ext(p))
}

// releases reads an issuer's list page, newest first, from the day of since.
func releases(page []byte, origin string, since time.Time) []SearchResult {
	base, err := url.Parse(origin)
	if err != nil {
		return nil
	}

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return nil
	}

	first := since.Format(time.DateOnly)
	seen := map[string]bool{}

	var out []SearchResult

	doc.Find(".short-item").Each(func(_ int, item *goquery.Selection) {
		date := strings.TrimSpace(item.Find(".compressed-date").First().Text())
		if _, err := time.Parse(time.DateOnly, date); err != nil || date < first {
			return
		}

		a := item.Find("a.title-link").First()

		href, err := url.Parse(a.AttrOr("href", ""))
		if err != nil {
			return
		}

		u := base.ResolveReference(href)
		link := u.String()
		if !verification.Origin(link, origin) || seen[link] || feed(u.Path) {
			return
		}

		seen[link] = true
		out = append(out, SearchResult{URL: link, Title: strings.TrimSpace(a.Text()), PageAge: date})
	})

	slices.SortStableFunc(out, func(a, b SearchResult) int {
		return strings.Compare(b.PageAge, a.PageAge)
	})

	return out
}
