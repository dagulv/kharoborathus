package discovery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/dagulv/kharoborathus/internal/lib/links"
	"github.com/dagulv/kharoborathus/internal/lib/schedule"
)

const (
	dedupeWindow = 7
	// $50 a month at $5 per 1k queries, spread over a 31-day month.
	dailySearchBudget = 322
	// Inside dailySearchBudget, so depth searches cannot crowd out events.
	dailyDepthBudget = 50
	DepthAction      = "depth"
	depthFreshness   = "pm"
	// More would age out before discovered ingest gets to them.
	maxPendingResults = 200
)

type searchStore interface {
	GetQuery(ctx context.Context, id string) (SearchItem, error)
	PendingResults(ctx context.Context, windowDays int) (int, error)
	SearchesLastDay(ctx context.Context) (int, error)
	DepthSearchesLastDay(ctx context.Context) (int, error)
	ReserveResearch(context.Context, string) error
	ReleaseOrigin(ctx context.Context, id string) (bool, error)
	MarkRejected(ctx context.Context, id string) error
	SaveResults(ctx context.Context, id string, results []SearchResult) error
	SaveKept(ctx context.Context, item SearchItem, kept []int, urls []string) ([]string, error)
}

// Only one instance may check the budget and submit a paid search at a time.
// A nil se collects release lists only.
func RunSearch(ctx context.Context, s *Store, se Searcher, pages Pages, f *ResultFilter, l, calls *slog.Logger) error {
	return schedule.Always.Poll(ctx, l, func(ctx context.Context) (bool, error) {
		return s.nextSearch(ctx, se, pages, f, l, calls)
	})
}

func (s *Store) nextSearch(ctx context.Context, se Searcher, pages Pages, f *ResultFilter, l, calls *slog.Logger) (bool, error) {
	return s.db.Exclusive(ctx, "search", func() (bool, error) {
		ids, err := s.ListUnfinished(ctx, dedupeWindow, 1, se == nil)
		if err != nil || len(ids) == 0 {
			return false, err
		}
		// A held or failed query yields its place to the next eligible item.
		if _, err = s.db.Exec(ctx, `UPDATE discovery_search_queries SET next_attempt_at = now() + interval '1 minute' WHERE id = $1`, ids[0]); err != nil {
			return false, err
		}
		return true, searchQuery(ctx, s, ids[0], se, pages, f, l, calls)
	})
}

func searchQuery(ctx context.Context, s searchStore, id string, se Searcher, pages Pages, f *ResultFilter, l, calls *slog.Logger) error {
	item, err := s.GetQuery(ctx, id)
	if err != nil || item.Done {
		return err
	}

	il := calls.With("discovery_search_query_id", id)

	if item.Research && ReleaseList(item.Query) {
		return collectReleases(ctx, s, item, pages, l, il)
	}

	results := item.Results
	if item.Research && item.SearchedAt != nil {
		if err := s.ReserveResearch(ctx, id); err != nil {
			return err
		}
	}
	if item.SearchedAt == nil {
		var searched bool

		results, searched, err = search(ctx, s, item, se, l, il)
		if err != nil || !searched {
			return err
		}
	}

	kept, err := f.Keep(ctx, il, strings.ReplaceAll(item.Entity, "_", " "), item.Action, results)
	if err != nil {
		return fmt.Errorf("err filter results %s: %w", id, err)
	}

	return saveKept(ctx, s, item, results, kept, l)
}

func saveKept(ctx context.Context, s searchStore, item SearchItem, results []SearchResult, kept []int, l *slog.Logger) error {
	urls := make([]string, len(kept))
	for i, k := range kept {
		urls[i] = results[k].URL
	}

	// An empty list still marks the query as filtered.
	if kept == nil {
		kept = []int{}
	}

	if _, err := s.SaveKept(context.WithoutCancel(ctx), item, kept, links.Filter(urls, item.BaseURL)); err != nil {
		return fmt.Errorf("err save kept %s: %w", item.ID, err)
	}

	l.Info("search query", "query", item.ID, "results", len(results), "kept", len(kept))

	return nil
}

// Reports false when the search was held back or rejected.
func search(ctx context.Context, s searchStore, item SearchItem, se Searcher, l, il *slog.Logger) ([]SearchResult, bool, error) {
	pending, err := s.PendingResults(ctx, dedupeWindow)
	if err != nil {
		return nil, false, err
	}

	if pending >= maxPendingResults {
		l.Info("search held back", "query", item.ID, "reason", "pending results", "pending", pending)
		return nil, false, nil
	}

	used, err := s.SearchesLastDay(ctx)
	if err != nil {
		return nil, false, err
	}

	if used >= dailySearchBudget {
		l.Info("search held back", "query", item.ID, "reason", "daily budget", "used", used)
		return nil, false, nil
	}

	q := Query{Q: item.Query, Lang: item.Lang}

	if item.Action == DepthAction {
		depthUsed, err := s.DepthSearchesLastDay(ctx)
		if err != nil {
			return nil, false, err
		}

		if depthUsed >= dailyDepthBudget {
			l.Info("search held back", "query", item.ID, "reason", "daily depth budget", "used", depthUsed)
			return nil, false, nil
		}

		q.Freshness = depthFreshness
	}

	if item.Research {
		if err := s.ReserveResearch(ctx, item.ID); err != nil {
			return nil, false, err
		}
		q.Freshness = "py"
	}
	results, err := se.Search(ctx, il, q)
	if errors.Is(err, errSearchRejected) {
		l.Warn("search rejected", "query", item.ID, "err", err)

		if err := s.MarkRejected(ctx, item.ID); err != nil {
			return nil, false, fmt.Errorf("err mark rejected: %w", err)
		}

		return nil, false, nil
	}

	if err != nil {
		return nil, false, fmt.Errorf("err search %s: %w", item.ID, err)
	}

	// Brave billed the search, so its results are kept even when the worker is shutting down.
	if item.Research && len(results) > 5 {
		results = results[:5]
	}
	if err := s.SaveResults(context.WithoutCancel(ctx), item.ID, results); err != nil {
		return nil, false, fmt.Errorf("err save results %s: %w", item.ID, err)
	}

	return results, true, nil
}
