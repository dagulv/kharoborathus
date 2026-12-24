package postgres

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

type ChangeStore struct {
	db *database.Database
}

func NewChangeStore(db *database.Database) ChangeStore {
	return ChangeStore{
		db: db,
	}
}

// Pending changes have a NULL pos and never match.
func (s *ChangeStore) ListChanges(ctx context.Context, after int64, limit int) ([]domain.Change, error) {
	// Unaliased, pos::text would take the name pos and ORDER BY would sort it as text.
	rows, err := s.db.Query(ctx, `
		SELECT pos::text AS id, kind, op, created_at, data
		FROM changes
		WHERE pos > $1
		ORDER BY pos
		LIMIT $2
		`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("err query changes after %d: %w", after, err)
	}

	changes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c domain.Change, err error) {
		err = row.Scan(&c.ID, &c.Kind, &c.Op, &c.At, &c.Data)
		return
	})
	if err != nil {
		return nil, fmt.Errorf("err scan changes after %d: %w", after, err)
	}

	return changes, nil
}

type reconcileStep struct {
	name string
	sql  string
}

// reconcileCreated and reconcileUpdated each insert pending changes, ordered so a kind's rows keep their created_at order.
var reconcileCreated = []reconcileStep{
	{"created source", `INSERT INTO changes (kind, op, ref) SELECT 'source', 'created', s.id::text FROM sources s
		WHERE NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'source' AND c.ref = s.id::text) ORDER BY s.created_at`},
	{"created tag", `INSERT INTO changes (kind, op, ref) SELECT 'tag', 'created', t.key FROM tags t
		WHERE NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'tag' AND c.ref = t.key) ORDER BY t.created_at`},
	{"created entity", `INSERT INTO changes (kind, op, ref) SELECT 'entity', 'created', e.id::text FROM entities e
		WHERE e.kind <> 'person' AND NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'entity' AND c.ref = e.id::text) ORDER BY e.created_at`},
	{"created post", `INSERT INTO changes (kind, op, ref) SELECT 'post', 'created', p.id::text FROM posts p
		WHERE NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'post' AND c.ref = p.id::text) ORDER BY p.created_at`},
	{"created post_entity", `INSERT INTO changes (kind, op, ref) SELECT 'post_entity', 'created', pe.post_id || ':' || e.id FROM post_entities pe JOIN entities e ON e.key = pe.entity
		WHERE e.kind <> 'person' AND NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'post_entity' AND c.ref = pe.post_id || ':' || e.id) ORDER BY pe.created_at`},
	{"created event", `INSERT INTO changes (kind, op, ref) SELECT 'event', 'created', ev.id::text FROM events ev
		WHERE event_change(ev.id) IS NOT NULL AND NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'event' AND c.ref = ev.id::text) ORDER BY ev.created_at`},
	{"created event_post", `INSERT INTO changes (kind, op, ref) SELECT 'event_post', 'created', ep.event_id || ':' || ep.post_id FROM event_posts ep
		WHERE event_post_change(ep.event_id,ep.post_id) IS NOT NULL AND NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'event_post' AND c.ref = ep.event_id || ':' || ep.post_id) ORDER BY ep.created_at`},
	{"created duplicate", `INSERT INTO changes (kind, op, ref) SELECT 'duplicate', 'created', r.id::text FROM raw_posts r
		WHERE r.duplicate_of IS NOT NULL AND duplicate_change(r.id) IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'duplicate' AND c.ref = r.id::text) ORDER BY r.created_at`},
}

var reconcileUpdated = []reconcileStep{
	{"updated source", `INSERT INTO changes (kind, op, ref) SELECT 'source', 'updated', s.id::text FROM sources s
		JOIN LATERAL (SELECT data FROM changes WHERE kind = 'source' AND ref = s.id::text AND pos IS NOT NULL ORDER BY pos DESC LIMIT 1) l ON true
		WHERE l.data IS DISTINCT FROM source_change(s.id) ORDER BY s.created_at`},
	{"updated entity", `INSERT INTO changes (kind, op, ref) SELECT 'entity', 'updated', e.id::text FROM entities e
		JOIN LATERAL (SELECT data FROM changes WHERE kind = 'entity' AND ref = e.id::text AND pos IS NOT NULL ORDER BY pos DESC LIMIT 1) l ON true
		WHERE e.kind <> 'person' AND l.data IS DISTINCT FROM entity_change(e.id) ORDER BY e.created_at`},
	{"updated tag", `INSERT INTO changes (kind, op, ref) SELECT 'tag', 'updated', t.key FROM tags t
		JOIN LATERAL (SELECT data FROM changes WHERE kind = 'tag' AND ref = t.key AND pos IS NOT NULL ORDER BY pos DESC LIMIT 1) l ON true
		WHERE l.data IS DISTINCT FROM tag_change(t.key) ORDER BY t.created_at`},
	{"updated event", `INSERT INTO changes (kind, op, ref) SELECT 'event', 'updated', ev.id::text FROM events ev
		JOIN LATERAL (SELECT data FROM changes WHERE kind = 'event' AND ref = ev.id::text AND pos IS NOT NULL ORDER BY pos DESC LIMIT 1) l ON true
		WHERE event_change(ev.id) IS NOT NULL AND l.data IS DISTINCT FROM event_change(ev.id) ORDER BY ev.created_at`},
	{"updated duplicate", `INSERT INTO changes (kind, op, ref) SELECT 'duplicate', 'updated', r.id::text FROM raw_posts r
		JOIN LATERAL (SELECT data FROM changes WHERE kind = 'duplicate' AND ref = r.id::text AND pos IS NOT NULL ORDER BY pos DESC LIMIT 1) l ON true
		WHERE r.duplicate_of IS NOT NULL AND duplicate_change(r.id) IS NOT NULL AND l.data IS DISTINCT FROM duplicate_change(r.id) ORDER BY r.created_at`},
}

var reconcileRemoved = []reconcileStep{
	{"removed post_entity", `
	INSERT INTO changes (kind, op, ref, data)
	SELECT 'post_entity', 'removed', l.ref, l.data
	FROM (
		SELECT DISTINCT ON (ref) ref, op, data FROM changes
		WHERE kind = 'post_entity' AND pos IS NOT NULL
		ORDER BY ref, pos DESC
	) l
	WHERE l.op <> 'removed' AND post_entity_change(split_part(l.ref, ':', 1)::uuid, split_part(l.ref, ':', 2)::uuid) IS NULL`},
	{"removed event", `
	INSERT INTO changes (kind, op, ref, data)
	SELECT 'event', 'removed', l.ref, l.data
	FROM (
		SELECT DISTINCT ON (ref) ref, op, data FROM changes
		WHERE kind = 'event' AND pos IS NOT NULL
		ORDER BY ref, pos DESC
	) l
	WHERE l.op <> 'removed' AND event_change(l.ref::uuid) IS NULL`},
	{"removed event_post", `
	INSERT INTO changes (kind, op, ref, data)
	SELECT 'event_post', 'removed', l.ref, l.data
	FROM (
		SELECT DISTINCT ON (ref) ref, op, data FROM changes
		WHERE kind = 'event_post' AND pos IS NOT NULL
		ORDER BY ref, pos DESC
	) l
	WHERE l.op <> 'removed' AND event_post_change(split_part(l.ref, ':', 1)::uuid, split_part(l.ref, ':', 2)::uuid) IS NULL`},
}

// Reconcile records every row that has no change, every source, tag, entity, event or duplicate that moved since its last change, and every link or event that is gone. It returns how many changes it recorded.
func (s *ChangeStore) Reconcile(ctx context.Context) (int, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("err begin reconcile: %w", err)
	}
	defer tx.Rollback(ctx)

	// Two api instances starting together would otherwise both record the same rows.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('changes/reconcile'))`); err != nil {
		return 0, fmt.Errorf("err lock reconcile: %w", err)
	}

	total := 0
	for _, step := range slices.Concat(reconcileCreated, reconcileUpdated, reconcileRemoved) {
		tag, err := tx.Exec(ctx, step.sql)
		if err != nil {
			return 0, fmt.Errorf("err reconcile %s: %w", step.name, err)
		}

		total += int(tag.RowsAffected())
	}

	n, err := syncGraphChanges(ctx, tx, nil, nil, nil)
	if err != nil {
		return 0, err
	}
	total += n
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("err commit reconcile: %w", err)
	}

	return total, nil
}

// record inserts a pending change. The changes_flush trigger gives it its position and snapshot at commit.
func record(ctx context.Context, tx pgx.Tx, kind, op, ref string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO changes (kind, op, ref) VALUES ($1, $2, $3)`, kind, op, ref); err != nil {
		return fmt.Errorf("err record %s %s %s: %w", kind, op, ref, err)
	}

	return nil
}

// recordDuplicate skips a duplicate whose original is not a post yet, since saving that post records
// it. Its first change is created, whichever original it had then.
func recordDuplicate(ctx context.Context, tx pgx.Tx, id string) error {
	var ready, seen bool
	if err := tx.QueryRow(ctx, `
		SELECT duplicate_change($1::uuid) IS NOT NULL, EXISTS (SELECT 1 FROM changes WHERE kind = $2 AND ref = $1::uuid::text)
		`, id, domain.ChangeDuplicate).Scan(&ready, &seen); err != nil {
		return fmt.Errorf("err snapshot duplicate %s: %w", id, err)
	}

	if !ready {
		return nil
	}

	op := domain.OpCreated
	if seen {
		op = domain.OpUpdated
	}

	return record(ctx, tx, domain.ChangeDuplicate, op, id)
}

// recordRemoved snapshots the row now, so call it before the delete.
func recordRemoved(ctx context.Context, tx pgx.Tx, kind, ref string, extra map[string]any) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO changes (kind, op, ref, data)
		VALUES ($1, $2, $3, change_data($1, $3) || COALESCE($4::jsonb, '{}'))
		`, kind, domain.OpRemoved, ref, extra); err != nil {
		return fmt.Errorf("err record %s removed %s: %w", kind, ref, err)
	}

	return nil
}

// Compare affected references with the last public snapshot. The feed retains
// the preimage even if editorial review has already hidden the supporting post.
// Only startup reconciliation passes nil lists, to include every reference.
func syncGraphChanges(ctx context.Context, tx pgx.Tx, edges, assertions []string, merged map[string]string) (int, error) {
	tag, err := tx.Exec(ctx, `
 WITH refs(kind,ref) AS (
   SELECT 'edge',unnest($1::text[]) UNION ALL SELECT 'edge_assertion',unnest($2::text[])
   UNION ALL SELECT 'edge',id::text FROM edges WHERE $1 IS NULL
   UNION ALL SELECT 'edge_assertion',id::text FROM edge_assertions WHERE $2 IS NULL AND superseded_at IS NULL
   UNION ALL SELECT kind,ref FROM changes WHERE $1 IS NULL AND kind IN ('edge','edge_assertion') AND pos IS NOT NULL
 ), snapshots AS MATERIALIZED (
   SELECT r.kind,r.ref,l.data AS prior,change_data(r.kind,r.ref) AS current_data
   FROM (SELECT DISTINCT kind,ref FROM refs) r
   LEFT JOIN LATERAL (
     SELECT CASE WHEN op<>'removed' THEN data END AS data FROM changes c
     WHERE c.kind=r.kind AND c.ref=r.ref AND pos IS NOT NULL ORDER BY pos DESC LIMIT 1
   ) l ON true
 )
 INSERT INTO changes(kind,ref,op,data)
 SELECT kind,ref,
   CASE WHEN current_data IS NULL THEN 'removed' WHEN prior IS NULL THEN 'created' ELSE 'updated' END,
   COALESCE(current_data, CASE WHEN kind='edge' THEN
      jsonb_strip_nulls(jsonb_build_object('id',ref,'mergedInto',$3::jsonb->>ref))
     ELSE jsonb_build_object('assertionId',ref) END)
 FROM snapshots WHERE current_data IS DISTINCT FROM prior
 ORDER BY CASE WHEN current_data IS NULL THEN CASE kind WHEN 'edge_assertion' THEN 1 ELSE 2 END
               ELSE CASE kind WHEN 'edge' THEN 3 ELSE 4 END END,ref
 `, edges, assertions, merged)
	if err != nil {
		return 0, fmt.Errorf("err sync graph changes: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
