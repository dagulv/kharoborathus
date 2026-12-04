package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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

// foldEvents restores the window rule after a merge. Each event is checked against the last kept
// one, not its neighbour, so a chain of events 6 days apart does not fold into one.
func foldEvents(ctx context.Context, tx pgx.Tx, entity, action string) error {
	if err := discovery.LockEvent(ctx, tx, entity, action); err != nil {
		return err
	}

	rows, err := tx.Query(ctx, `SELECT id::text, started_at FROM events WHERE entity = $1 AND action = $2 ORDER BY started_at, id`, entity, action)
	if err != nil {
		return fmt.Errorf("err list events %s/%s: %w", entity, action, err)
	}

	type event struct {
		id        string
		startedAt time.Time
	}

	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (e event, err error) {
		err = row.Scan(&e.id, &e.startedAt)
		return
	})
	if err != nil {
		return fmt.Errorf("err scan events %s/%s: %w", entity, action, err)
	}

	if len(events) == 0 {
		return nil
	}

	kept := events[0]

	for _, e := range events[1:] {
		if e.startedAt.Sub(kept.startedAt) > domain.EventWindow {
			kept = e
			continue
		}

		if err := foldEvent(ctx, tx, e.id, kept.id); err != nil {
			return err
		}
	}

	return nil
}

func foldEvent(ctx context.Context, tx pgx.Tx, id, keptID string) error {
	if err := recordRemoved(ctx, tx, domain.ChangeEvent, id, map[string]any{"mergedInto": keptID}); err != nil {
		return err
	}

	rows, err := tx.Query(ctx, `
		INSERT INTO event_posts (event_id, post_id, created_at)
		SELECT $2, post_id, created_at FROM event_posts WHERE event_id = $1
		ON CONFLICT DO NOTHING
		RETURNING post_id::text
		`, id, keptID)
	if err != nil {
		return fmt.Errorf("err move posts of event %s: %w", id, err)
	}

	moved, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("err collect moved posts of event %s: %w", id, err)
	}

	for _, postID := range moved {
		if err := record(ctx, tx, domain.ChangeEventPost, domain.OpCreated, keptID+":"+postID); err != nil {
			return err
		}
	}

	rows, err = tx.Query(ctx, `SELECT post_id::text FROM event_posts WHERE event_id = $1`, id)
	if err != nil {
		return fmt.Errorf("err list posts of event %s: %w", id, err)
	}

	old, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("err collect posts of event %s: %w", id, err)
	}

	for _, postID := range old {
		if err := recordRemoved(ctx, tx, domain.ChangeEventPost, id+":"+postID, nil); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE discovery_search_queries SET event_id = $2 WHERE event_id = $1`, id, keptID); err != nil {
		return fmt.Errorf("err repoint queries of event %s: %w", id, err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM events WHERE id = $1`, id); err != nil {
		return fmt.Errorf("err delete event %s: %w", id, err)
	}

	if _, err := tx.Exec(ctx, `UPDATE events SET updated_at = now() WHERE id = $1`, keptID); err != nil {
		return fmt.Errorf("err touch event %s: %w", keptID, err)
	}

	return record(ctx, tx, domain.ChangeEvent, domain.OpUpdated, keptID)
}

// recordMoved runs after the fold, so an event folded away records only its removal.
func recordMoved(ctx context.Context, tx pgx.Tx, ids []string) error {
	rows, err := tx.Query(ctx, `SELECT id::text FROM events WHERE id = ANY($1::uuid[])`, ids)
	if err != nil {
		return fmt.Errorf("err list moved events: %w", err)
	}

	kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("err collect moved events: %w", err)
	}

	for _, id := range ids {
		if !slices.Contains(kept, id) {
			continue
		}

		if err := record(ctx, tx, domain.ChangeEvent, domain.OpUpdated, id); err != nil {
			return err
		}
	}

	return nil
}
