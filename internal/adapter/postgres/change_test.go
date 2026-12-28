package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/jackc/pgx/v5"
)

type changeFixture struct {
	t  *testing.T
	db *database.Database

	domainID string
	sourceID string // enabled and active, added by hand
	postID   string

	discoveredID     string // proposed, discovered by postID
	discoveredPostID string

	entityID string // volvo_cars
	targetID string // northvolt
}

func changeDB(t *testing.T) *changeFixture {
	t.Helper()

	f := &changeFixture{t: t, db: dbtest.New(t)}
	ctx := context.Background()

	f.exec(
		`INSERT INTO tags (key) VALUES ('batteries')`,
		`INSERT INTO tags (key, status) VALUES ('new_tech', 'proposed')`,
		`INSERT INTO tags (key, enabled) VALUES ('old_tech', false)`,
		`INSERT INTO tag_aliases (alias, key) VALUES ('battery', 'batteries')`,
	)

	if err := f.db.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ('https://c.example') RETURNING id`).Scan(&f.domainID); err != nil {
		t.Fatalf("err insert domain: %v", err)
	}

	if err := f.db.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', 'https://c.example/feed', true) RETURNING id`, f.domainID).Scan(&f.sourceID); err != nil {
		t.Fatalf("err insert source: %v", err)
	}

	if err := f.db.QueryRow(ctx, `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, tags, authors, posted_at)
		VALUES ($1, 'https://c.example/a', 'sv', $2, 't', 's', 'c', '{batteries,new_tech}', '{Anna}', now() - interval '1 day')
		RETURNING id
		`, f.sourceID, f.domainID).Scan(&f.postID); err != nil {
		t.Fatalf("err insert post: %v", err)
	}

	if err := f.db.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url, enabled, status) VALUES ($1, 'page', 'https://c.example/new', false, 'proposed') RETURNING id`, f.domainID).Scan(&f.discoveredID); err != nil {
		t.Fatalf("err insert discovered source: %v", err)
	}

	if _, err := f.db.Exec(ctx, `INSERT INTO source_discovered_by_post (source_id, post_id) VALUES ($1, $2)`, f.discoveredID, f.postID); err != nil {
		t.Fatalf("err insert source_discovered_by_post: %v", err)
	}

	if err := f.db.QueryRow(ctx, `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content)
		VALUES ($1, 'https://c.example/b', 'sv', $2, 't', 's', 'c')
		RETURNING id
		`, f.discoveredID, f.domainID).Scan(&f.discoveredPostID); err != nil {
		t.Fatalf("err insert discovered post: %v", err)
	}

	f.exec(
		`INSERT INTO entities (key, name, kind) VALUES ('volvo_cars', 'Volvo Cars', 'company'), ('northvolt', 'Northvolt', 'company')`,
		`INSERT INTO entity_aliases (alias, key) VALUES ('volvo', 'volvo_cars')`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('volvo_cars', 'sv', 'Volvo Cars')`,
		`INSERT INTO entity_tags (entity, tag) VALUES ('volvo_cars', 'batteries'), ('volvo_cars', 'new_tech'), ('volvo_cars', 'old_tech')`,
	)

	if _, err := f.db.Exec(ctx, `INSERT INTO post_entities (post_id, entity) VALUES ($1, 'volvo_cars')`, f.postID); err != nil {
		t.Fatalf("err insert post_entities: %v", err)
	}

	if err := f.db.QueryRow(ctx, `SELECT id FROM entities WHERE key = 'volvo_cars'`).Scan(&f.entityID); err != nil {
		t.Fatalf("err get entity id: %v", err)
	}

	if err := f.db.QueryRow(ctx, `SELECT id FROM entities WHERE key = 'northvolt'`).Scan(&f.targetID); err != nil {
		t.Fatalf("err get target id: %v", err)
	}

	return f
}

func (f *changeFixture) exec(qs ...string) {
	f.t.Helper()

	for _, q := range qs {
		if _, err := f.db.Exec(context.Background(), q); err != nil {
			f.t.Fatalf("err exec %q: %v", q, err)
		}
	}
}

func (f *changeFixture) tx(fn func(tx pgx.Tx) error) {
	f.t.Helper()

	if err := pgx.BeginFunc(context.Background(), f.db, fn); err != nil {
		f.t.Fatalf("err tx: %v", err)
	}
}

func (f *changeFixture) clock() int64 {
	f.t.Helper()

	var pos int64
	if err := f.db.QueryRow(context.Background(), `SELECT pos FROM change_clock`).Scan(&pos); err != nil {
		f.t.Fatalf("err get change_clock: %v", err)
	}

	return pos
}

func (f *changeFixture) snapshot(q string, args ...any) map[string]any {
	f.t.Helper()

	var b []byte
	if err := f.db.QueryRow(context.Background(), q, args...).Scan(&b); err != nil {
		f.t.Fatalf("err snapshot %q: %v", q, err)
	}

	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		f.t.Fatalf("err decode snapshot %q: %v", b, err)
	}

	return m
}

// changesOf returns the committed changes of one row, oldest first.
func changesOf(t *testing.T, db *database.Database, kind, ref string) []domain.Change {
	t.Helper()

	rows, err := db.Query(context.Background(), `
		SELECT pos::text AS id, kind, op, created_at, data
		FROM changes
		WHERE kind = $1 AND ref = $2 AND pos IS NOT NULL
		ORDER BY pos
		`, kind, ref)
	if err != nil {
		t.Fatalf("err query changes: %v", err)
	}

	changes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Change, error) {
		var c domain.Change
		var data []byte

		if err := row.Scan(&c.ID, &c.Kind, &c.Op, &c.At, &data); err != nil {
			return c, err
		}

		c.Data = data

		return c, nil
	})
	if err != nil {
		t.Fatalf("err scan changes: %v", err)
	}

	return changes
}

func one(t *testing.T, changes []domain.Change, what string) domain.Change {
	t.Helper()

	if len(changes) != 1 {
		t.Fatalf("%s changes = %d, want 1: %+v", what, len(changes), changes)
	}

	return changes[0]
}

func posOf(t *testing.T, c domain.Change) int64 {
	t.Helper()

	pos, err := strconv.ParseInt(c.ID, 10, 64)
	if err != nil {
		t.Fatalf("err parse change id %q: %v", c.ID, err)
	}

	return pos
}

func dataOf(t *testing.T, c domain.Change) map[string]any {
	t.Helper()

	var m map[string]any
	if err := json.Unmarshal(c.Data, &m); err != nil {
		t.Fatalf("err decode change data %q: %v", c.Data, err)
	}

	if m == nil {
		t.Fatalf("change %s has null data", c.ID)
	}

	return m
}

func keysOf(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}

	slices.Sort(keys)

	return keys
}

func sortedStrings(t *testing.T, v any) []string {
	t.Helper()

	list, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %#v", v)
	}

	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, s.(string))
	}

	slices.Sort(out)

	return out
}

func assertKeys(t *testing.T, what string, m map[string]any, want ...string) {
	t.Helper()

	slices.Sort(want)

	if got := keysOf(m); !slices.Equal(got, want) {
		t.Errorf("%s keys = %v, want %v", what, got, want)
	}
}

func TestRecordGivesPositionAtCommit(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()
	before := f.clock()
	link := f.postID + ":" + f.entityID

	f.tx(func(tx pgx.Tx) error {
		if err := record(ctx, tx, domain.ChangePost, domain.OpCreated, f.postID); err != nil {
			return err
		}

		return record(ctx, tx, domain.ChangePostEntity, domain.OpCreated, link)
	})

	post := one(t, changesOf(t, f.db, "post", f.postID), "post")
	pe := one(t, changesOf(t, f.db, "post_entity", link), "post_entity")

	n := posOf(t, post)
	if n <= before {
		t.Errorf("post pos = %d, want above the clock before, %d", n, before)
	}

	if got := posOf(t, pe); got != n+1 {
		t.Errorf("post_entity pos = %d, want %d", got, n+1)
	}

	if got := f.clock(); got != n+1 {
		t.Errorf("change_clock = %d, want %d", got, n+1)
	}

	if post.Op != "created" || pe.Op != "created" {
		t.Errorf("ops = %q, %q, want created", post.Op, pe.Op)
	}

	if got := dataOf(t, post)["id"]; got != f.postID {
		t.Errorf("post data id = %v, want %s", got, f.postID)
	}

	if got := dataOf(t, pe)["postId"]; got != f.postID {
		t.Errorf("post_entity data postId = %v, want %s", got, f.postID)
	}
}

func TestRecordCommitOrder(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()

	a, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatalf("err begin a: %v", err)
	}
	defer a.Rollback(ctx)

	if err := record(ctx, a, domain.ChangePost, domain.OpCreated, f.postID); err != nil {
		t.Fatalf("err record a: %v", err)
	}

	b, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatalf("err begin b: %v", err)
	}
	defer b.Rollback(ctx)

	if err := record(ctx, b, domain.ChangeEntity, domain.OpCreated, f.entityID); err != nil {
		t.Fatalf("err record b: %v", err)
	}

	if err := b.Commit(ctx); err != nil {
		t.Fatalf("err commit b: %v", err)
	}

	if err := a.Commit(ctx); err != nil {
		t.Fatalf("err commit a: %v", err)
	}

	posA := posOf(t, one(t, changesOf(t, f.db, "post", f.postID), "a"))
	posB := posOf(t, one(t, changesOf(t, f.db, "entity", f.entityID), "b"))

	if posB >= posA {
		t.Errorf("pos of b = %d, a = %d, want b before a, which committed later", posB, posA)
	}
}

func TestRecordCollapses(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()

	f.tx(func(tx pgx.Tx) error {
		if err := record(ctx, tx, domain.ChangeEntity, domain.OpCreated, f.entityID); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `UPDATE entities SET status = 'active' WHERE key = 'volvo_cars'`); err != nil {
			return err
		}

		return record(ctx, tx, domain.ChangeEntity, domain.OpUpdated, f.entityID)
	})

	c := one(t, changesOf(t, f.db, "entity", f.entityID), "entity")

	if c.Op != "created" {
		t.Errorf("op = %q, want created", c.Op)
	}

	if got := dataOf(t, c)["status"]; got != "active" {
		t.Errorf("data status = %v, want active", got)
	}

	var n int
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM changes WHERE kind = 'entity' AND ref = $1`, f.entityID).Scan(&n); err != nil {
		t.Fatalf("err count changes: %v", err)
	}

	if n != 1 {
		t.Errorf("entity rows in changes = %d, want 1", n)
	}
}

func TestRecordRollback(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()
	before := f.clock()
	errAbort := errors.New("abort")

	err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
		if err := record(ctx, tx, domain.ChangePost, domain.OpCreated, f.postID); err != nil {
			return err
		}

		return errAbort
	})
	if !errors.Is(err, errAbort) {
		t.Fatalf("err = %v, want abort", err)
	}

	var n int
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM changes WHERE ref = $1`, f.postID).Scan(&n); err != nil {
		t.Fatalf("err count changes: %v", err)
	}

	if n != 0 {
		t.Errorf("changes after rollback = %d, want 0", n)
	}

	if got := f.clock(); got != before {
		t.Errorf("change_clock = %d, want %d", got, before)
	}
}

func TestRecordRemovedSnapshotsBeforeDelete(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()

	f.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE entities SET name = 'Volvo Cars AB' WHERE key = 'volvo_cars'`); err != nil {
			return err
		}

		if err := recordRemoved(ctx, tx, domain.ChangeEntity, f.entityID, map[string]any{"mergedInto": f.targetID}); err != nil {
			return err
		}

		_, err := tx.Exec(ctx, `DELETE FROM entities WHERE key = 'volvo_cars'`)

		return err
	})

	c := one(t, changesOf(t, f.db, "entity", f.entityID), "entity")

	if c.Op != "removed" {
		t.Errorf("op = %q, want removed", c.Op)
	}

	data := dataOf(t, c)

	if data["id"] != f.entityID || data["key"] != "volvo_cars" {
		t.Errorf("data id, key = %v, %v, want %s, volvo_cars", data["id"], data["key"], f.entityID)
	}

	if data["name"] != "Volvo Cars AB" {
		t.Errorf("data name = %v, want the last name, Volvo Cars AB", data["name"])
	}

	if data["mergedInto"] != f.targetID {
		t.Errorf("data mergedInto = %v, want %s", data["mergedInto"], f.targetID)
	}
}

func TestSnapshots(t *testing.T) {
	f := changeDB(t)

	post := f.snapshot(`SELECT post_change($1::uuid)`, f.postID)
	assertKeys(t, "post", post,
		"id", "url", "lang", "sourceId", "domainId", "domainUrl", "title", "shortContent",
		"tags", "authors", "postedAt", "fetchedAt", "createdAt", "updatedAt", "source")

	if post["id"] != f.postID || post["sourceId"] != f.sourceID || post["domainUrl"] != "https://c.example" {
		t.Errorf("post id, sourceId, domainUrl = %v, %v, %v", post["id"], post["sourceId"], post["domainUrl"])
	}

	if got := sortedStrings(t, post["tags"]); !slices.Equal(got, []string{"batteries", "new_tech"}) {
		t.Errorf("post tags = %v, want [batteries new_tech], proposed included", got)
	}

	manual := map[string]any{"trusted": true, "status": "active", "origin": "manual"}
	if !reflect.DeepEqual(post["source"], manual) {
		t.Errorf("post source = %v, want %v", post["source"], manual)
	}

	discovered := map[string]any{"trusted": false, "status": "proposed", "origin": "discovered"}
	if got := f.snapshot(`SELECT post_change($1::uuid)`, f.discoveredPostID)["source"]; !reflect.DeepEqual(got, discovered) {
		t.Errorf("discovered post source = %v, want %v", got, discovered)
	}

	entity := f.snapshot(`SELECT entity_change($1::uuid)`, f.entityID)
	assertKeys(t, "entity", entity, "id", "key", "name", "kind", "status", "enabled", "tags", "aliases", "createdAt")

	if entity["id"] != f.entityID || entity["key"] != "volvo_cars" || entity["status"] != "proposed" || entity["enabled"] != true {
		t.Errorf("entity id, key, status, enabled = %v, %v, %v, %v", entity["id"], entity["key"], entity["status"], entity["enabled"])
	}

	if got := sortedStrings(t, entity["tags"]); !slices.Equal(got, []string{"batteries", "new_tech", "old_tech"}) {
		t.Errorf("entity tags = %v, want every linked key [batteries new_tech old_tech]", got)
	}

	if got := sortedStrings(t, entity["aliases"]); !slices.Equal(got, []string{"volvo"}) {
		t.Errorf("entity aliases = %v, want [volvo]", got)
	}

	pe := f.snapshot(`SELECT post_entity_change($1::uuid, $2::uuid)`, f.postID, f.entityID)
	assertKeys(t, "post_entity", pe, "postId", "entityId", "entityKey", "relevance", "sentiment", "createdAt")

	if pe["postId"] != f.postID || pe["entityId"] != f.entityID || pe["entityKey"] != "volvo_cars" {
		t.Errorf("post_entity postId, entityId, entityKey = %v, %v, %v", pe["postId"], pe["entityId"], pe["entityKey"])
	}

	if pe["relevance"] != nil || pe["sentiment"] != nil {
		t.Errorf("post_entity of an old link relevance, sentiment = %v, %v, want null", pe["relevance"], pe["sentiment"])
	}

	source := f.snapshot(`SELECT source_change($1::uuid)`, f.discoveredID)
	assertKeys(t, "source", source, "id", "url", "domainId", "domainUrl", "enabled", "status", "trusted", "origin", "createdAt")

	if source["id"] != f.discoveredID || source["trusted"] != false || source["status"] != "proposed" || source["origin"] != "discovered" {
		t.Errorf("source id, trusted, status, origin = %v, %v, %v, %v", source["id"], source["trusted"], source["status"], source["origin"])
	}

	if got := f.snapshot(`SELECT source_change($1::uuid)`, f.sourceID); got["trusted"] != true || got["origin"] != "manual" {
		t.Errorf("manual source trusted, origin = %v, %v, want true, manual", got["trusted"], got["origin"])
	}

	tag := f.snapshot(`SELECT tag_change($1)`, "batteries")
	assertKeys(t, "tag", tag, "key", "status", "enabled", "aliases", "createdAt")

	if tag["key"] != "batteries" || tag["status"] != "active" || tag["enabled"] != true {
		t.Errorf("tag key, status, enabled = %v, %v, %v", tag["key"], tag["status"], tag["enabled"])
	}

	if got := sortedStrings(t, tag["aliases"]); !slices.Equal(got, []string{"battery"}) {
		t.Errorf("tag aliases = %v, want [battery]", got)
	}
}

func TestPostEntitySnapshotCarriesScores(t *testing.T) {
	f := changeDB(t)

	if _, err := f.db.Exec(context.Background(), `UPDATE post_entities SET relevance = 80, sentiment = -0.5 WHERE post_id = $1`, f.postID); err != nil {
		t.Fatalf("err score link: %v", err)
	}

	pe := f.snapshot(`SELECT post_entity_change($1::uuid, $2::uuid)`, f.postID, f.entityID)

	if pe["relevance"] != float64(80) || pe["sentiment"] != float64(-0.5) {
		t.Errorf("post_entity relevance, sentiment = %v, %v, want 80, -0.5", pe["relevance"], pe["sentiment"])
	}
}

func TestEntitySnapshotListsEveryTag(t *testing.T) {
	f := changeDB(t)

	// changeDB links volvo_cars to batteries (active, enabled), new_tech (proposed) and old_tech (disabled).
	entity := f.snapshot(`SELECT entity_change($1::uuid)`, f.entityID)

	got, ok := entity["tags"].([]any)
	if !ok {
		t.Fatalf("entity tags is not a list: %#v", entity["tags"])
	}

	keys := make([]string, 0, len(got))
	for _, k := range got {
		keys = append(keys, k.(string))
	}

	if want := []string{"batteries", "new_tech", "old_tech"}; !slices.Equal(keys, want) {
		t.Errorf("entity tags = %v, want %v, every linked key ordered by key", keys, want)
	}
}

func TestFlushScales(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()
	const n = 20000

	before := f.clock()

	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatalf("err begin: %v", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `INSERT INTO changes (kind, op, ref) SELECT 'tag', 'created', 'scale_' || g FROM generate_series(1, $1::int) g`, n); err != nil {
		t.Fatalf("err insert pending changes: %v", err)
	}

	start := time.Now()

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("err commit: %v", err)
	}

	// A quadratic flush takes over 50s. A loaded CI runner took 4s for a linear one.
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("commit of %d pending changes took %v, want under 10s", n, took)
	}

	var count, lo, hi int64
	if err := f.db.QueryRow(ctx, `SELECT count(*), COALESCE(min(pos), 0), COALESCE(max(pos), 0) FROM changes WHERE ref LIKE 'scale\_%' AND pos IS NOT NULL`).Scan(&count, &lo, &hi); err != nil {
		t.Fatalf("err count changes: %v", err)
	}

	if count != n {
		t.Fatalf("committed changes = %d, want %d", count, n)
	}

	if lo != before+1 || hi != before+n {
		t.Errorf("positions = %d to %d, want contiguous %d to %d", lo, hi, before+1, before+n)
	}

	if got := f.clock(); got != before+n {
		t.Errorf("change_clock = %d, want %d", got, before+n)
	}
}

func TestSnapshotsIgnoreSessionTimeZone(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()

	conn, err := f.db.Acquire(ctx)
	if err != nil {
		t.Fatalf("err acquire: %v", err)
	}
	defer conn.Release()
	defer conn.Exec(ctx, `RESET timezone`)

	snap := func(zone string) (post, entity string) {
		t.Helper()

		if _, err := conn.Exec(ctx, `SET timezone = '`+zone+`'`); err != nil {
			t.Fatalf("err set timezone %s: %v", zone, err)
		}

		if err := conn.QueryRow(ctx, `SELECT change_data('post', $1)::text, change_data('entity', $2)::text`, f.postID, f.entityID).Scan(&post, &entity); err != nil {
			t.Fatalf("err snapshot under %s: %v", zone, err)
		}

		return post, entity
	}

	utcPost, utcEntity := snap("UTC")
	tokyoPost, tokyoEntity := snap("Asia/Tokyo")

	if utcPost != tokyoPost {
		t.Errorf("post data differs by session zone:\nUTC:   %s\nTokyo: %s", utcPost, tokyoPost)
	}

	if utcEntity != tokyoEntity {
		t.Errorf("entity data differs by session zone:\nUTC:   %s\nTokyo: %s", utcEntity, tokyoEntity)
	}
}

func TestListChanges(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()
	store := NewChangeStore(f.db)
	link := f.postID + ":" + f.entityID
	before := f.clock()

	// One transaction each, so each gets its own position.
	f.tx(func(tx pgx.Tx) error { return record(ctx, tx, domain.ChangePost, domain.OpCreated, f.postID) })
	f.tx(func(tx pgx.Tx) error { return record(ctx, tx, domain.ChangeEntity, domain.OpCreated, f.entityID) })
	f.tx(func(tx pgx.Tx) error { return record(ctx, tx, domain.ChangePostEntity, domain.OpCreated, link) })

	// A pending change has no position yet and must stay invisible.
	pending, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatalf("err begin pending: %v", err)
	}
	defer pending.Rollback(ctx)

	if err := record(ctx, pending, domain.ChangeTag, domain.OpCreated, "batteries"); err != nil {
		t.Fatalf("err record pending: %v", err)
	}

	post := one(t, changesOf(t, f.db, "post", f.postID), "post")
	entity := one(t, changesOf(t, f.db, "entity", f.entityID), "entity")
	pe := one(t, changesOf(t, f.db, "post_entity", link), "post_entity")

	first, err := store.ListChanges(ctx, before, 2)
	if err != nil {
		t.Fatalf("err list first page: %v", err)
	}

	if len(first) != 2 || first[0].ID != post.ID || first[1].ID != entity.ID {
		t.Fatalf("first page = %+v, want post %s then entity %s", first, post.ID, entity.ID)
	}

	if first[0].Kind != domain.ChangePost || first[0].Op != domain.OpCreated || first[1].Kind != domain.ChangeEntity {
		t.Errorf("first page kind, op = %q %q, %q, want post created, entity", first[0].Kind, first[0].Op, first[1].Kind)
	}

	if first[0].At.IsZero() {
		t.Errorf("first change has zero at")
	}

	if got := dataOf(t, first[0])["id"]; got != f.postID {
		t.Errorf("first change data id = %v, want %s", got, f.postID)
	}

	second, err := store.ListChanges(ctx, posOf(t, entity), 10)
	if err != nil {
		t.Fatalf("err list after second: %v", err)
	}

	if len(second) != 1 || second[0].ID != pe.ID || second[0].Kind != domain.ChangePostEntity {
		t.Fatalf("after second = %+v, want only post_entity %s", second, pe.ID)
	}

	rest, err := store.ListChanges(ctx, posOf(t, pe), 10)
	if err != nil {
		t.Fatalf("err list after third: %v", err)
	}

	if len(rest) != 0 {
		t.Errorf("after third = %+v, want none", rest)
	}
}

func TestListChangesPastNine(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()
	store := NewChangeStore(f.db)
	before := f.clock()

	f.exec(`INSERT INTO changes (kind, op, ref) SELECT 'tag', 'created', 'order_' || g FROM generate_series(1, 12) g`)

	changes, err := store.ListChanges(ctx, before, 5)
	if err != nil {
		t.Fatalf("err list changes: %v", err)
	}

	got := make([]int64, 0, len(changes))
	for _, c := range changes {
		got = append(got, posOf(t, c))
	}

	if want := []int64{before + 1, before + 2, before + 3, before + 4, before + 5}; !slices.Equal(got, want) {
		t.Errorf("positions = %v, want %v, numeric order", got, want)
	}
}

// reconcileDB holds one row per kind, inserted with plain SQL so none has a change.
func reconcileDB(t *testing.T) *changeFixture {
	t.Helper()

	f := &changeFixture{t: t, db: dbtest.New(t)}
	ctx := context.Background()

	f.exec(`INSERT INTO tags (key) VALUES ('batteries')`)

	if err := f.db.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ('https://r.example') RETURNING id`).Scan(&f.domainID); err != nil {
		t.Fatalf("err insert domain: %v", err)
	}

	if err := f.db.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', 'https://r.example/feed', true) RETURNING id`, f.domainID).Scan(&f.sourceID); err != nil {
		t.Fatalf("err insert source: %v", err)
	}

	f.exec(`INSERT INTO entities (key, name, kind) VALUES ('volvo_cars', 'Volvo Cars', 'company')`)

	if err := f.db.QueryRow(ctx, `SELECT id FROM entities WHERE key = 'volvo_cars'`).Scan(&f.entityID); err != nil {
		t.Fatalf("err get entity id: %v", err)
	}

	if err := f.db.QueryRow(ctx, `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content)
		VALUES ($1, 'https://r.example/a', 'sv', $2, 't', 's', 'c')
		RETURNING id
		`, f.sourceID, f.domainID).Scan(&f.postID); err != nil {
		t.Fatalf("err insert post: %v", err)
	}

	if _, err := f.db.Exec(ctx, `INSERT INTO post_entities (post_id, entity) VALUES ($1, 'volvo_cars')`, f.postID); err != nil {
		t.Fatalf("err insert post_entities: %v", err)
	}

	return f
}

// kindOps lists every committed change as "kind op", oldest first.
func kindOps(t *testing.T, store ChangeStore) []string {
	t.Helper()

	changes, err := store.ListChanges(context.Background(), 0, 100)
	if err != nil {
		t.Fatalf("err list changes: %v", err)
	}

	out := make([]string, 0, len(changes))
	for _, c := range changes {
		out = append(out, c.Kind+" "+c.Op)
	}

	return out
}

func reconcile(t *testing.T, store ChangeStore, want int) {
	t.Helper()

	n, err := store.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("err reconcile: %v", err)
	}

	if n != want {
		t.Fatalf("reconcile recorded %d, want %d", n, want)
	}
}

func TestReconcileEmpty(t *testing.T) {
	store := NewChangeStore(dbtest.New(t))

	reconcile(t, store, 0)

	if got := kindOps(t, store); len(got) != 0 {
		t.Errorf("changes = %v, want none", got)
	}
}

func TestReconcileHistory(t *testing.T) {
	f := reconcileDB(t)
	store := NewChangeStore(f.db)
	link := f.postID + ":" + f.entityID

	reconcile(t, store, 5)

	want := []string{"source created", "tag created", "entity created", "post created", "post_entity created"}
	if got := kindOps(t, store); !slices.Equal(got, want) {
		t.Fatalf("changes = %v, want %v", got, want)
	}

	refs := map[string]string{
		"source":      f.sourceID,
		"tag":         "batteries",
		"entity":      f.entityID,
		"post":        f.postID,
		"post_entity": link,
	}

	for kind, ref := range refs {
		c := one(t, changesOf(t, f.db, kind, ref), kind)

		if c.Op != "created" {
			t.Errorf("%s op = %q, want created", kind, c.Op)
		}

		if len(dataOf(t, c)) == 0 {
			t.Errorf("%s has an empty snapshot", kind)
		}
	}

	if got := dataOf(t, one(t, changesOf(t, f.db, "post", f.postID), "post"))["id"]; got != f.postID {
		t.Errorf("post data id = %v, want %s", got, f.postID)
	}
}

func TestReconcileConcurrent(t *testing.T) {
	f := reconcileDB(t)
	store := NewChangeStore(f.db)
	link := f.postID + ":" + f.entityID

	const callers = 2

	var ready, done sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, callers)

	ready.Add(callers)
	done.Add(callers)

	for i := range callers {
		go func() {
			defer done.Done()

			ready.Done()
			<-start

			_, errs[i] = store.Reconcile(context.Background())
		}()
	}

	ready.Wait()
	close(start)
	done.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("err reconcile caller %d: %v", i, err)
		}
	}

	refs := map[string]string{
		"source":      f.sourceID,
		"tag":         "batteries",
		"entity":      f.entityID,
		"post":        f.postID,
		"post_entity": link,
	}

	for kind, ref := range refs {
		changes := changesOf(t, f.db, kind, ref)

		created := 0
		for _, c := range changes {
			if c.Op == domain.OpCreated {
				created++
			}
		}

		if created != 1 {
			t.Errorf("%s created changes = %d, want 1: %+v", kind, created, changes)
		}
	}
}

func TestReconcileTwice(t *testing.T) {
	f := reconcileDB(t)
	store := NewChangeStore(f.db)

	reconcile(t, store, 5)
	reconcile(t, store, 0)

	if got := kindOps(t, store); len(got) != 5 {
		t.Errorf("changes = %v, want the first five only", got)
	}
}

func TestReconcileSkipsRecorded(t *testing.T) {
	f := reconcileDB(t)
	ctx := context.Background()
	store := NewChangeStore(f.db)

	f.tx(func(tx pgx.Tx) error { return record(ctx, tx, domain.ChangePost, domain.OpCreated, f.postID) })

	reconcile(t, store, 4)

	if got := changesOf(t, f.db, "post", f.postID); len(got) != 1 {
		t.Errorf("post changes = %d, want 1: %+v", len(got), got)
	}
}

func TestReconcileUpdated(t *testing.T) {
	f := reconcileDB(t)
	store := NewChangeStore(f.db)

	reconcile(t, store, 5)

	f.exec(
		`UPDATE entities SET status = 'active'`,
		`UPDATE tags SET enabled = false`,
	)

	reconcile(t, store, 2)

	if got := kindOps(t, store)[5:]; !slices.Equal(got, []string{"entity updated", "tag updated"}) {
		t.Errorf("new changes = %v, want [entity updated tag updated]", got)
	}

	entity := changesOf(t, f.db, "entity", f.entityID)
	if len(entity) != 2 || dataOf(t, entity[1])["status"] != "active" {
		t.Errorf("entity changes = %+v, want a second one with status active", entity)
	}

	tag := changesOf(t, f.db, "tag", "batteries")
	if len(tag) != 2 || dataOf(t, tag[1])["enabled"] != false {
		t.Errorf("tag changes = %+v, want a second one with enabled false", tag)
	}

	reconcile(t, store, 0)
}

func TestReconcileRemovedLink(t *testing.T) {
	f := reconcileDB(t)
	store := NewChangeStore(f.db)
	link := f.postID + ":" + f.entityID

	reconcile(t, store, 5)

	created := one(t, changesOf(t, f.db, "post_entity", link), "post_entity")

	f.exec(`DELETE FROM post_entities`)

	reconcile(t, store, 1)

	changes := changesOf(t, f.db, "post_entity", link)
	if len(changes) != 2 || changes[1].Op != "removed" {
		t.Fatalf("post_entity changes = %+v, want created then removed", changes)
	}

	if !reflect.DeepEqual(dataOf(t, changes[1]), dataOf(t, created)) {
		t.Errorf("removed data = %v, want the last snapshot %v", dataOf(t, changes[1]), dataOf(t, created))
	}

	reconcile(t, store, 0)
}

func (f *changeFixture) rawPost(sourceID, domainID, url, status string, duplicateOf any) string {
	f.t.Helper()

	var id string
	if err := f.db.QueryRow(context.Background(), `
		INSERT INTO raw_posts (source_id, domain_id, url, lang, status, content, fetched_at, duplicate_of)
		VALUES ($1, $2, $3, 'sv', $4, '{"content": "c"}', '2026-12-01T10:00:00+01:00', $5)
		RETURNING id
		`, sourceID, domainID, url, status, duplicateOf).Scan(&id); err != nil {
		f.t.Fatalf("err insert raw post %s: %v", url, err)
	}

	return id
}

func TestEventSnapshots(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()

	f.exec(`INSERT INTO tags (key) VALUES ('acquisition')`)

	var eventID string
	if err := f.db.QueryRow(ctx, `INSERT INTO events (entity, action, started_at) VALUES ('volvo_cars', 'acquisition', '2026-11-30T12:00:00+01:00') RETURNING id`).Scan(&eventID); err != nil {
		t.Fatalf("err insert event: %v", err)
	}

	if _, err := f.db.Exec(ctx, `INSERT INTO event_posts (event_id, post_id) VALUES ($1, $2)`, eventID, f.postID); err != nil {
		t.Fatalf("err insert event_posts: %v", err)
	}

	var copyDomainID, copySourceID string
	if err := f.db.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ('https://d.example') RETURNING id`).Scan(&copyDomainID); err != nil {
		t.Fatalf("err insert copy domain: %v", err)
	}

	if err := f.db.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url) VALUES ($1, 'rss', 'https://d.example/feed') RETURNING id`, copyDomainID).Scan(&copySourceID); err != nil {
		t.Fatalf("err insert copy source: %v", err)
	}

	originalID := f.rawPost(f.sourceID, f.domainID, "https://c.example/a", "accepted", nil)
	duplicateID := f.rawPost(copySourceID, copyDomainID, "https://d.example/a", "duplicate", originalID)

	event := f.snapshot(`SELECT event_change($1::uuid)`, eventID)
	assertKeys(t, "event", event, "id", "entityId", "entityKey", "action", "startedAt", "createdAt", "updatedAt")

	if event["id"] != eventID || event["entityId"] != f.entityID || event["entityKey"] != "volvo_cars" || event["action"] != "acquisition" {
		t.Errorf("event id, entityId, entityKey, action = %v, %v, %v, %v", event["id"], event["entityId"], event["entityKey"], event["action"])
	}

	if event["startedAt"] != "2026-11-30T11:00:00+00:00" {
		t.Errorf("event startedAt = %v, want 2026-11-30T11:00:00+00:00", event["startedAt"])
	}

	ep := f.snapshot(`SELECT event_post_change($1::uuid, $2::uuid)`, eventID, f.postID)
	assertKeys(t, "event_post", ep, "eventId", "postId", "createdAt")

	if ep["eventId"] != eventID || ep["postId"] != f.postID {
		t.Errorf("event_post eventId, postId = %v, %v", ep["eventId"], ep["postId"])
	}

	dup := f.snapshot(`SELECT duplicate_change($1::uuid)`, duplicateID)
	assertKeys(t, "duplicate", dup, "id", "postId", "url", "sourceId", "domainUrl", "fetchedAt", "source")

	if dup["id"] != duplicateID || dup["postId"] != f.postID {
		t.Errorf("duplicate id, postId = %v, %v, want %s, the original's post %s", dup["id"], dup["postId"], duplicateID, f.postID)
	}

	if dup["url"] != "https://d.example/a" || dup["sourceId"] != copySourceID || dup["domainUrl"] != "https://d.example" || dup["fetchedAt"] != "2026-12-01T09:00:00+00:00" {
		t.Errorf("duplicate url, sourceId, domainUrl, fetchedAt = %v, %v, %v, %v, want its own", dup["url"], dup["sourceId"], dup["domainUrl"], dup["fetchedAt"])
	}

	untrusted := map[string]any{"trusted": false, "status": "active", "origin": "manual"}
	if !reflect.DeepEqual(dup["source"], untrusted) {
		t.Errorf("duplicate source = %v, want %v", dup["source"], untrusted)
	}
}

func TestDuplicateSnapshotNullWithoutPost(t *testing.T) {
	f := changeDB(t)

	originalID := f.rawPost(f.sourceID, f.domainID, "https://c.example/pending", "pending", nil)
	duplicateID := f.rawPost(f.sourceID, f.domainID, "https://c.example/pending-copy", "duplicate", originalID)

	var null bool
	if err := f.db.QueryRow(context.Background(), `SELECT duplicate_change($1::uuid) IS NULL`, duplicateID).Scan(&null); err != nil {
		t.Fatalf("err snapshot duplicate: %v", err)
	}

	if !null {
		t.Errorf("duplicate of a pending original has a snapshot, want NULL")
	}
}

// addEvent gives reconcileDB's post an event and a duplicate, plus a duplicate whose original is still pending.
func (f *changeFixture) addEvent() (eventID, duplicateID, pendingCopyID string) {
	f.t.Helper()

	if err := f.db.QueryRow(context.Background(), `INSERT INTO events (entity, action, started_at) VALUES ('volvo_cars', 'batteries', now()) RETURNING id`).Scan(&eventID); err != nil {
		f.t.Fatalf("err insert event: %v", err)
	}

	if _, err := f.db.Exec(context.Background(), `INSERT INTO event_posts (event_id, post_id) VALUES ($1, $2)`, eventID, f.postID); err != nil {
		f.t.Fatalf("err insert event_posts: %v", err)
	}

	originalID := f.rawPost(f.sourceID, f.domainID, "https://r.example/a", "accepted", nil)
	duplicateID = f.rawPost(f.sourceID, f.domainID, "https://r.example/copy", "duplicate", originalID)

	pendingID := f.rawPost(f.sourceID, f.domainID, "https://r.example/pending", "pending", nil)
	pendingCopyID = f.rawPost(f.sourceID, f.domainID, "https://r.example/pending-copy", "duplicate", pendingID)

	return eventID, duplicateID, pendingCopyID
}

func TestReconcileEvents(t *testing.T) {
	f := reconcileDB(t)
	store := NewChangeStore(f.db)
	eventID, duplicateID, pendingCopyID := f.addEvent()

	reconcile(t, store, 8)

	want := []string{
		"source created", "tag created", "entity created", "post created", "post_entity created",
		"event created", "event_post created", "duplicate created",
	}
	if got := kindOps(t, store); !slices.Equal(got, want) {
		t.Fatalf("changes = %v, want %v", got, want)
	}

	refs := map[string]string{
		"event":      eventID,
		"event_post": eventID + ":" + f.postID,
		"duplicate":  duplicateID,
	}

	for kind, ref := range refs {
		if len(dataOf(t, one(t, changesOf(t, f.db, kind, ref), kind))) == 0 {
			t.Errorf("%s has an empty snapshot", kind)
		}
	}

	if got := dataOf(t, one(t, changesOf(t, f.db, "duplicate", duplicateID), "duplicate"))["postId"]; got != f.postID {
		t.Errorf("duplicate data postId = %v, want %s", got, f.postID)
	}

	if got := changesOf(t, f.db, "duplicate", pendingCopyID); len(got) != 0 {
		t.Errorf("duplicate of a pending original changes = %+v, want none", got)
	}

	reconcile(t, store, 0)
}

func TestReconcileEventUpdated(t *testing.T) {
	f := reconcileDB(t)
	store := NewChangeStore(f.db)
	_, duplicateID, pendingCopyID := f.addEvent()

	reconcile(t, store, 8)

	f.exec(
		`UPDATE events SET updated_at = updated_at + interval '1 hour'`,
		`UPDATE raw_posts SET fetched_at = fetched_at + interval '1 hour' WHERE url IN ('https://r.example/copy', 'https://r.example/pending-copy')`,
	)

	reconcile(t, store, 2)

	if got := kindOps(t, store)[8:]; !slices.Equal(got, []string{"event updated", "duplicate updated"}) {
		t.Errorf("new changes = %v, want [event updated duplicate updated]", got)
	}

	if got := changesOf(t, f.db, "duplicate", pendingCopyID); len(got) != 0 {
		t.Errorf("duplicate of a pending original changes = %+v, want none", got)
	}

	// A resync clears the pointer. Without a snapshot there is nothing to update.
	if _, err := f.db.Exec(context.Background(), `UPDATE raw_posts SET duplicate_of = NULL WHERE id = $1`, duplicateID); err != nil {
		t.Fatalf("err clear duplicate_of: %v", err)
	}

	reconcile(t, store, 0)
}

func TestReconcileEventRemoved(t *testing.T) {
	f := reconcileDB(t)
	store := NewChangeStore(f.db)
	eventID, _, _ := f.addEvent()
	link := eventID + ":" + f.postID

	reconcile(t, store, 8)

	event := one(t, changesOf(t, f.db, "event", eventID), "event")
	ep := one(t, changesOf(t, f.db, "event_post", link), "event_post")

	f.exec(`DELETE FROM events`)

	reconcile(t, store, 2)

	if got := kindOps(t, store)[8:]; !slices.Equal(got, []string{"event removed", "event_post removed"}) {
		t.Fatalf("new changes = %v, want [event removed event_post removed]", got)
	}

	for _, c := range []struct {
		kind, ref string
		last      domain.Change
	}{
		{"event", eventID, event},
		{"event_post", link, ep},
	} {
		changes := changesOf(t, f.db, c.kind, c.ref)
		if len(changes) != 2 || changes[1].Op != "removed" {
			t.Fatalf("%s changes = %+v, want created then removed", c.kind, changes)
		}

		if !reflect.DeepEqual(dataOf(t, changes[1]), dataOf(t, c.last)) {
			t.Errorf("%s removed data = %v, want the last snapshot %v", c.kind, dataOf(t, changes[1]), dataOf(t, c.last))
		}
	}

	reconcile(t, store, 0)
}

func TestReconcileUpdatedDuplicateUsesIndex(t *testing.T) {
	f := reconcileDB(t)
	ctx := context.Background()

	i := slices.IndexFunc(reconcileUpdated, func(s reconcileStep) bool { return s.name == "updated duplicate" })
	if i < 0 {
		t.Fatal("no updated duplicate step")
	}

	conn, err := f.db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SET enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, `RESET enable_seqscan`)

	rows, err := conn.Query(ctx, `EXPLAIN `+reconcileUpdated[i].sql)
	if err != nil {
		t.Fatal(err)
	}

	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}

	if !slices.ContainsFunc(plan, func(l string) bool { return strings.Contains(l, "raw_posts_duplicate_of_idx") }) {
		t.Errorf("plan does not use raw_posts_duplicate_of_idx:\n%s", strings.Join(plan, "\n"))
	}
}
