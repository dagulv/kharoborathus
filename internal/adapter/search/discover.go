package discovery

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// New rows only, for the steps after commit.
type Found struct {
	Queries []string
	Links   []string
	// Events whose entity is none of the post's linked entities, so they were dropped.
	Unmatched []Keyword
}

// Untrusted and old posts only join events a trusted, recent post already found.
func Discover(ctx context.Context, tx pgx.Tx, post domain.Post, events []Keyword, linked []domain.LinkedEntity) (f Found, err error) {
	trusted, baseURL, err := postSource(ctx, tx, post)
	if err != nil {
		return Found{}, err
	}

	if trusted {
		if f.Links, err = insertLinks(ctx, tx, post.ID, outboundLinks(post.Content, baseURL)); err != nil {
			return Found{}, err
		}
	}

	quality, aliases, err := actionKeys(ctx, tx)
	if err != nil {
		return Found{}, err
	}

	type event struct {
		entity, action, query string
		searchable            bool
	}

	var resolved []event

	for _, e := range groundKeywords(events, post.Content) {
		action, ok := resolveAction(e.Action, quality, aliases)
		if !ok {
			continue
		}

		match, ok := matchEntity(e.Entity, linked)
		if !ok {
			f.Unmatched = append(f.Unmatched, e)
			continue
		}

		resolved = append(resolved, event{
			entity:     match.Key,
			action:     action,
			query:      e.Query,
			searchable: (match.Status == domain.StatusActive || match.Focus) && match.IsRelevant(),
		})
	}

	// Locking in key order keeps two posts with the same events from deadlocking.
	slices.SortStableFunc(resolved, func(a, b event) int {
		return cmp.Or(cmp.Compare(a.entity, b.entity), cmp.Compare(a.action, b.action))
	})

	for _, e := range resolved {
		if err := lockEvent(ctx, tx, e.entity, e.action); err != nil {
			return Found{}, err
		}

		id, found, err := recentQuery(ctx, tx, e.entity, e.action, dedupeWindow)
		if err != nil {
			return Found{}, err
		}

		if found {
			if err := linkQuery(ctx, tx, id, post.ID); err != nil {
				return Found{}, err
			}

			continue
		}

		if !trusted || old(post) || !e.searchable {
			continue
		}

		id, created, err := insertQuery(ctx, tx, e.entity, e.action, e.query)
		if err != nil {
			return Found{}, err
		}

		if err := linkQuery(ctx, tx, id, post.ID); err != nil {
			return Found{}, err
		}

		if created {
			f.Queries = append(f.Queries, id)
		}
	}

	if !trusted {
		return f, nil
	}

	focused := slices.DeleteFunc(slices.Clone(linked), func(l domain.LinkedEntity) bool { return !l.Focus || !l.IsRelevant() })
	slices.SortFunc(focused, func(a, b domain.LinkedEntity) int { return cmp.Compare(a.Key, b.Key) })

	for _, l := range focused {
		id, created, err := QueueDepth(ctx, tx, l.Key, post.ID, l.Term)
		if err != nil {
			return Found{}, err
		}

		if created {
			f.Queries = append(f.Queries, id)
		}
	}

	return f, nil
}

// An undated post counts as new.
func old(post domain.Post) bool {
	return post.PostedAt != nil && post.PostedAt.Before(time.Now().AddDate(0, 0, -dedupeWindow))
}

func resolveAction(action string, quality map[string]bool, aliases map[string]string) (string, bool) {
	action = TagKey(action)
	if key, ok := aliases[action]; ok {
		action = key
	}

	if !quality[action] {
		return "", false
	}

	return action, true
}

func matchEntity(entity string, linked []domain.LinkedEntity) (domain.LinkedEntity, bool) {
	key := TagKey(entity)
	name := strings.ToLower(entity)

	matches := []func(domain.LinkedEntity) bool{
		func(l domain.LinkedEntity) bool { return l.Key == key },
		func(l domain.LinkedEntity) bool { return slices.Contains(l.Aliases, key) },
		func(l domain.LinkedEntity) bool { return slices.Contains(l.Names, name) },
	}

	for _, match := range matches {
		if i := slices.IndexFunc(linked, match); i >= 0 {
			return linked[i], true
		}
	}

	return domain.LinkedEntity{}, false
}
