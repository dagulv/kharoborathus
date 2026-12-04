package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

type EventStore struct {
	db *database.Database
}

func NewEventStore(db *database.Database) EventStore {
	return EventStore{
		db: db,
	}
}

// Join expects mentions in the order Discover locked them, so two posts cannot deadlock.
// Only a trusted post starts an event. It returns the ids of the events the post is in.
func (s *EventStore) Join(ctx context.Context, tx pgx.Tx, post domain.Post, trusted bool, mentions []discovery.ResolvedMention) ([]string, error) {
	t := post.FetchedAt
	if post.PostedAt != nil && !post.PostedAt.After(post.FetchedAt) {
		t = *post.PostedAt
	}

	var ids []string

	for _, m := range mentions {
		if !m.Relevant {
			continue
		}

		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT enabled FROM entities WHERE key = $1`, m.Entity).Scan(&enabled); err != nil {
			return nil, fmt.Errorf("err get entity %s: %w", m.Entity, err)
		}

		if !enabled {
			continue
		}

		if err := discovery.LockEvent(ctx, tx, m.Entity, m.Action); err != nil {
			return nil, err
		}

		var id string
		err := tx.QueryRow(ctx, `
			SELECT id FROM events
			WHERE entity = $1 AND action = $2 AND started_at >= $3 AND started_at <= $4
			ORDER BY abs(extract(epoch FROM started_at - $5::timestamptz)), started_at
			LIMIT 1
			`, m.Entity, m.Action, t.Add(-domain.EventWindow), t.Add(domain.EventWindow), t).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("err find event %s/%s: %w", m.Entity, m.Action, err)
		}

		if id == "" && !trusted {
			continue
		}

		if id == "" {
			if err := tx.QueryRow(ctx, `INSERT INTO events (entity, action, started_at) VALUES ($1, $2, $3) RETURNING id`, m.Entity, m.Action, t).Scan(&id); err != nil {
				return nil, fmt.Errorf("err create event %s/%s: %w", m.Entity, m.Action, err)
			}

			if err := record(ctx, tx, domain.ChangeEvent, domain.OpCreated, id); err != nil {
				return nil, err
			}
		}

		tag, err := tx.Exec(ctx, `INSERT INTO event_posts (event_id, post_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, post.ID)
		if err != nil {
			return nil, fmt.Errorf("err join event %s: %w", id, err)
		}

		if tag.RowsAffected() == 1 {
			if err := record(ctx, tx, domain.ChangeEventPost, domain.OpCreated, id+":"+post.ID); err != nil {
				return nil, err
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE discovery_search_queries q SET event_id = $1
			FROM discovery_search_query_posts qp
			WHERE qp.query_id = q.id AND qp.post_id = $2 AND q.normalized_entity = $3 AND q.action = $4 AND q.event_id IS NULL
			`, id, post.ID, m.Entity, m.Action); err != nil {
			return nil, fmt.Errorf("err link queries to event %s: %w", id, err)
		}

		ids = append(ids, id)
	}

	// Two mentions can resolve to one entity and action, and sorted they sit side by side.
	return slices.Compact(ids), nil
}
