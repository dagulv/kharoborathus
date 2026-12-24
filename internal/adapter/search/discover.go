package discovery

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/links"
	"github.com/jackc/pgx/v5"
)

type ResolvedMention struct {
	Entity, Action string
	Relevant       bool
}

// Queries and Links are new rows only, for the steps after commit.
type Found struct {
	trusted bool
	Queries []string
	Links   []string
	// Mentions whose entity is none of the post's linked entities, so they were dropped.
	Unmatched []Mention
	// Sorted by entity then action, the order they were locked in.
	Mentions []ResolvedMention
}

// Untrusted and old posts only join events a trusted, recent post already found.
func Discover(ctx context.Context, tx pgx.Tx, post domain.Post, mentions []Mention, linked []domain.LinkedEntity) (f Found, err error) {
	linked, err = discoveryLinks(ctx, tx, linked)
	if err != nil {
		return Found{}, err
	}
	trusted, baseURL, err := postSource(ctx, tx, post)
	if err != nil {
		return Found{}, err
	}

	f.trusted = trusted
	if trusted {
		if f.Links, err = insertLinks(ctx, tx, post.ID, links.Outbound(post.Content, baseURL)); err != nil {
			return Found{}, err
		}
	}

	quality, aliases, err := actionKeys(ctx, tx)
	if err != nil {
		return Found{}, err
	}

	type mention struct {
		ResolvedMention
		query      string
		searchable bool
	}

	var resolved []mention

	for _, e := range groundMentions(mentions, post.Content) {
		action, ok := resolveAction(e.Action, quality, aliases)
		if !ok {
			continue
		}

		match, ok := matchEntity(e.Entity, linked)
		if !ok {
			f.Unmatched = append(f.Unmatched, e)
			continue
		}

		resolved = append(resolved, mention{
			ResolvedMention: ResolvedMention{Entity: match.Key, Action: action, Relevant: match.IsRelevant()},
			query:           e.Query,
			searchable:      (match.Status == domain.StatusActive || match.Focus) && match.IsRelevant(),
		})
	}

	// Locking in key order keeps two posts with the same events from deadlocking.
	slices.SortStableFunc(resolved, func(a, b mention) int {
		return cmp.Or(cmp.Compare(a.Entity, b.Entity), cmp.Compare(a.Action, b.Action))
	})

	for _, e := range resolved {
		f.Mentions = append(f.Mentions, e.ResolvedMention)

		if err := LockEvent(ctx, tx, e.Entity, e.Action); err != nil {
			return Found{}, err
		}

		id, found, err := recentQuery(ctx, tx, e.Entity, e.Action, dedupeWindow)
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

		id, created, err := insertQuery(ctx, tx, e.Entity, e.Action, e.query)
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

// A queued job may outlive an alias or merge. Check the stored identity again.
func discoveryLinks(ctx context.Context, tx pgx.Tx, linked []domain.LinkedEntity) ([]domain.LinkedEntity, error) {
	if len(linked) == 0 {
		return linked, nil
	}
	var keys []string
	for _, e := range linked {
		keys = append(keys, e.Key)
		keys = append(keys, e.Aliases...)
		for _, name := range e.Names {
			keys = append(keys, TagKey(name))
		}

	}
	rows, err := tx.Query(ctx, `SELECT k FROM unnest($1::text[]) k LEFT JOIN entity_aliases a ON a.alias=k JOIN entities e ON e.key=coalesce(a.key,k) WHERE e.kind='person'`, keys)
	if err != nil {
		return nil, fmt.Errorf("err check discovery links: %w", err)
	}
	private, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(private) == 0 {
		return linked, nil
	}
	out := slices.DeleteFunc(slices.Clone(linked), func(e domain.LinkedEntity) bool { return slices.Contains(private, e.Key) })
	for i, e := range out {
		out[i].Aliases = slices.DeleteFunc(slices.Clone(e.Aliases), func(alias string) bool { return slices.Contains(private, alias) })
		out[i].Names = slices.DeleteFunc(slices.Clone(e.Names), func(name string) bool { return slices.Contains(private, TagKey(name)) })
	}
	return out, nil
}
