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
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM entities WHERE key = $1 AND enabled AND kind <> 'person')`, m.Entity).Scan(&enabled); err != nil {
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

		// A legacy query can still carry the action of a tag merged into this one.
		if _, err := tx.Exec(ctx, `
			UPDATE discovery_search_queries q SET event_id = $1
			FROM discovery_search_query_posts qp
			WHERE qp.query_id = q.id AND qp.post_id = $2 AND q.normalized_entity = $3 AND q.event_id IS NULL
				AND (q.action = $4 OR q.action IN (SELECT alias FROM tag_aliases WHERE key = $4))
			`, id, post.ID, m.Entity, m.Action); err != nil {
			return nil, fmt.Errorf("err link queries to event %s: %w", id, err)
		}

		ids = append(ids, id)
	}

	// Two mentions can resolve to one entity and action, and sorted they sit side by side.
	return slices.Compact(ids), nil
}

// Backfill replays the stored mentions of each post in order of t, as Join would have seen them
// live, with today's trust and relevance. A pair already in an event is skipped.
func (s *EventStore) Backfill(ctx context.Context) (int, error) {
	conn, err := lockedConn(ctx, s.db, "events/backfill")
	if err != nil {
		return 0, err
	}
	defer conn.Close(ctx)

	pairs, err := backfillPairs(ctx, conn)
	if err != nil {
		return 0, err
	}

	n := 0

	for i := 0; i < len(pairs); {
		post := pairs[i].post

		var mentions []discovery.ResolvedMention
		for ; i < len(pairs) && pairs[i].post.ID == post.ID; i++ {
			mentions = append(mentions, pairs[i].mention)
		}

		var ids []string

		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			var trusted bool
			if err := tx.QueryRow(ctx, `SELECT enabled AND status = 'active' FROM sources WHERE id = $1`, post.SourceID).Scan(&trusted); err != nil {
				return fmt.Errorf("err get source trust: %w", err)
			}

			var err error
			ids, err = s.Join(ctx, tx, post, trusted, mentions)

			return err
		})
		if err != nil {
			return n, fmt.Errorf("err backfill events of post %s: %w", post.ID, err)
		}

		n += len(ids)
	}

	return n, nil
}

type backfillPair struct {
	post    domain.Post
	mention discovery.ResolvedMention
}

// backfillPairs selects only the pairs Join could take, so a restart does not replay every
// unjoinable pair. An untrusted post needs an event in its window, or a trusted pair replayed
// before it that can open one.
func backfillPairs(ctx context.Context, conn *pgx.Conn) ([]backfillPair, error) {
	// Tag merges leave a query's action as it was, so it resolves through the merged tag's alias
	// as Discover does. An action that is neither a tag nor an alias can start no event.
	rows, err := conn.Query(ctx, `
		WITH candidates AS (
			SELECT DISTINCT p.id, p.source_id, p.posted_at, p.fetched_at, q.normalized_entity AS entity, tg.key AS action,
				CASE WHEN p.posted_at IS NULL OR p.posted_at > p.fetched_at THEN p.fetched_at ELSE p.posted_at END AS t,
				s.enabled AND s.status = 'active' AS trusted
			FROM discovery_search_query_posts qp
			JOIN discovery_search_queries q ON q.id = qp.query_id
			JOIN posts p ON p.id = qp.post_id
			JOIN sources s ON s.id = p.source_id
			JOIN entities e ON e.key = q.normalized_entity AND e.enabled AND e.kind <> 'person'
			JOIN post_entities pe ON pe.post_id = p.id AND pe.entity = q.normalized_entity
			JOIN tags tg ON tg.key = COALESCE((SELECT a.key FROM tag_aliases a WHERE a.alias = q.action), q.action)
			WHERE q.action <> $1 AND `+relevantLink+`
				AND NOT EXISTS (
					SELECT 1 FROM event_posts ep
					JOIN events ev ON ev.id = ep.event_id
					WHERE ep.post_id = p.id AND ev.entity = q.normalized_entity AND ev.action = tg.key
				)
		)
		SELECT c.id::text, c.source_id::text, c.posted_at, c.fetched_at, c.entity, c.action
		FROM candidates c
		WHERE c.trusted
			OR EXISTS (
				SELECT 1 FROM events ev
				WHERE ev.entity = c.entity AND ev.action = c.action
					AND ev.started_at BETWEEN c.t - $2::float8 * interval '1 second' AND c.t + $2::float8 * interval '1 second'
			)
			OR EXISTS (
				SELECT 1 FROM candidates o
				WHERE o.trusted AND o.entity = c.entity AND o.action = c.action
					AND (o.t, o.id::text) < (c.t, c.id::text)
					AND o.t >= c.t - $2::float8 * interval '1 second'
			)
		ORDER BY c.t, c.id::text, c.entity, c.action
		`, discovery.DepthAction, domain.EventWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("err query stored mentions: %w", err)
	}

	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p backfillPair, err error) {
		err = row.Scan(&p.post.ID, &p.post.SourceID, &p.post.PostedAt, &p.post.FetchedAt, &p.mention.Entity, &p.mention.Action)
		p.mention.Relevant = true

		return
	})
	if err != nil {
		return nil, fmt.Errorf("err scan stored mentions: %w", err)
	}

	return pairs, nil
}

// lockedConn takes key on a connection out of the pool, so closing it releases the lock even when
// ctx is cancelled. The backfills commit as they go, so a transaction lock cannot cover them.
func lockedConn(ctx context.Context, db *database.Database, key string) (*pgx.Conn, error) {
	pooled, err := db.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("err acquire conn for %s: %w", key, err)
	}

	conn := pooled.Hijack()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, key); err != nil {
		conn.Close(ctx)
		return nil, fmt.Errorf("err lock %s: %w", key, err)
	}

	return conn, nil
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

// page narrows the public events ev before any report is read. reports is referenced twice, so
// Postgres computes it once.
func publicEventQuery(page string) string {
	return `
	WITH page AS (
		SELECT ev.id, ev.entity, ev.action, ev.started_at FROM events ev
		WHERE (SELECT true FROM event_posts ep JOIN public_posts p ON p.id=ep.post_id WHERE ep.event_id=ev.id LIMIT 1) AND ` + publicEvent + page + `
	), reports AS (
		SELECT ep.event_id, p.url, p.source_id, p.domain_id, p.fetched_at, false AS duplicate,
			CASE WHEN p.posted_at IS NULL OR p.posted_at > p.fetched_at THEN p.fetched_at ELSE p.posted_at END AS t
		FROM page ev
		JOIN event_posts ep ON ep.event_id = ev.id
		JOIN public_posts p ON p.id = ep.post_id
		UNION ALL
		SELECT ep.event_id, d.url, d.source_id, d.domain_id, d.fetched_at, true, NULL
		FROM page ev
		JOIN event_posts ep ON ep.event_id = ev.id
		JOIN public_posts p ON p.id = ep.post_id
		JOIN raw_posts o ON o.url = p.url
		JOIN raw_posts d ON d.duplicate_of = o.id
	), counts AS (
		SELECT r.event_id, min(r.t) AS earliest_at, max(r.t) AS latest_at,
			count(*) FILTER (WHERE NOT r.duplicate) AS post_count,
			count(*) FILTER (WHERE r.duplicate) AS duplicate_count,
			count(DISTINCT r.source_id) AS source_count,
			count(DISTINCT r.source_id) FILTER (WHERE s.enabled AND s.status = 'active') AS trusted_source_count
		FROM reports r
		JOIN sources s ON s.id = r.source_id
		GROUP BY r.event_id
	), firsts AS (
		SELECT DISTINCT ON (r.event_id) * FROM reports r
		ORDER BY r.event_id, r.fetched_at, r.duplicate, r.url
	)
	SELECT ev.id, e.id, ev.entity, ev.action, ev.started_at, c.earliest_at, c.latest_at,
		c.post_count, c.duplicate_count, c.source_count, c.trusted_source_count,
		fr.url, fr.source_id, fd.base_url, fr.fetched_at, fr.duplicate,
		(
			SELECT avg(pe.sentiment) FROM event_posts ep
			JOIN public_posts visible ON visible.id = ep.post_id
			JOIN post_entities pe ON pe.post_id = ep.post_id AND pe.entity = ev.entity
			WHERE ep.event_id = ev.id
		)
	FROM page ev
	JOIN entities e ON e.key = ev.entity
	JOIN counts c ON c.event_id = ev.id
	JOIN firsts fr ON fr.event_id = ev.id
	JOIN domains fd ON fd.id = fr.domain_id`
}

// listPublicQuery takes $1 entity, $2 action, $3 limit and, after a cursor, $4 the cursor's id.
func listPublicQuery(after string) string {
	return publicEventQuery(`
		AND ($1 = '' OR ev.entity = $1)
		AND ($2 = '' OR ev.action = $2)
		`+after+`
		ORDER BY ev.started_at DESC, ev.id DESC
		LIMIT $3
		`) + `
	ORDER BY ev.started_at DESC, ev.id DESC`
}

func scanEvent(row pgx.Row) (e domain.Event, err error) {
	err = row.Scan(&e.ID, &e.EntityID, &e.Entity, &e.Action, &e.StartedAt, &e.EarliestAt, &e.LatestAt,
		&e.PostCount, &e.DuplicateCount, &e.SourceCount, &e.TrustedSourceCount,
		&e.FirstReport.URL, &e.FirstReport.SourceID, &e.FirstReport.DomainURL, &e.FirstReport.FetchedAt, &e.FirstReport.Duplicate,
		&e.Sentiment)

	return
}

func (s *EventStore) ListPublic(ctx context.Context, f domain.EventFilter) ([]domain.Event, error) {
	args := []any{f.Entity, f.Action, f.GetLimit()}
	after := ""

	if f.After != "" {
		if err := s.checkCursor(ctx, f.After); err != nil {
			return nil, err
		}

		args = append(args, f.After)
		after = `AND (ev.started_at, ev.id) < (SELECT started_at, id FROM events WHERE id = $4)`
	}

	rows, err := s.db.Query(ctx, listPublicQuery(after), args...)
	if err != nil {
		return nil, fmt.Errorf("err query public events: %w", err)
	}

	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Event, error) { return scanEvent(row) })
	if err != nil {
		return nil, fmt.Errorf("err scan public events: %w", err)
	}

	return events, nil
}

// A cursor that names no event would silently return an empty page.
func (s *EventStore) checkCursor(ctx context.Context, after string) error {
	var exists bool

	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE id = $1)`, after).Scan(&exists)
	if isInvalidText(err) {
		return fmt.Errorf("after %q is not an event id: %w", after, domain.ErrInvalidFilter)
	}

	if err != nil {
		return fmt.Errorf("err check event cursor: %w", err)
	}

	if !exists {
		return fmt.Errorf("after %q names no event: %w", after, domain.ErrInvalidFilter)
	}

	return nil
}

// One snapshot, so the counts match the lists. A malformed, unknown, removed or hidden id is no rows.
func (s *EventStore) GetPublic(ctx context.Context, id string) (d domain.EventDetail, err error) {
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (err error) {
		d.Event, err = scanEvent(tx.QueryRow(ctx, publicEventQuery(` AND ev.id = $1`), id))
		if isInvalidText(err) {
			err = pgx.ErrNoRows
		}

		if err != nil {
			return fmt.Errorf("err get event: %w", err)
		}

		rows, err := tx.Query(ctx, listPostsQuery+` WHERE `+eventFilter(1)+` ORDER BY `+feedOrder, id)
		if err != nil {
			return fmt.Errorf("err query event posts: %w", err)
		}

		d.Posts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Post, error) { return scanPost(row) })
		if err != nil {
			return fmt.Errorf("err scan event posts: %w", err)
		}

		rows, err = tx.Query(ctx, `
			SELECT d.id, p.id, d.url, d.source_id, dd.base_url, d.fetched_at, source_trust(d.source_id)
			FROM event_posts ep
			JOIN public_posts p ON p.id = ep.post_id
			JOIN raw_posts o ON o.url = p.url
			JOIN raw_posts d ON d.duplicate_of = o.id
			JOIN domains dd ON dd.id = d.domain_id
			WHERE ep.event_id = $1
			ORDER BY d.fetched_at, d.id
			`, id)
		if err != nil {
			return fmt.Errorf("err query event duplicates: %w", err)
		}

		d.Duplicates, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (dup domain.EventDuplicate, err error) {
			err = row.Scan(&dup.ID, &dup.PostID, &dup.URL, &dup.SourceID, &dup.DomainURL, &dup.FetchedAt, &dup.Source)
			return
		})
		if err != nil {
			return fmt.Errorf("err scan event duplicates: %w", err)
		}

		return nil
	})
	if err != nil {
		return d, fmt.Errorf("err get public event %s: %w", id, err)
	}

	return d, nil
}
