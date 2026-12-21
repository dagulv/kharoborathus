package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/lib/query"
	"github.com/jackc/pgx/v5"
)

var (
	volvoAcquisition = discovery.ResolvedMention{Entity: "volvo_cars", Action: "acquisition", Relevant: true}
	volvoEarnings    = discovery.ResolvedMention{Entity: "volvo_cars", Action: "earnings", Relevant: true}
	northAcquisition = discovery.ResolvedMention{Entity: "northvolt", Action: "acquisition", Relevant: true}
)

var eventDay0 = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func day(n int) time.Time {
	return eventDay0.AddDate(0, 0, n)
}

type eventFixture struct {
	t        *testing.T
	db       *database.Database
	store    EventStore
	domainID string
	sourceID string
}

func eventDB(t *testing.T) *eventFixture {
	t.Helper()

	f := &eventFixture{t: t, db: dbtest.New(t)}
	f.store = NewEventStore(f.db)

	execAll(t, f.db,
		`INSERT INTO tags (key) VALUES ('acquisition'), ('earnings')`,
		`INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active'), ('northvolt', 'Northvolt', 'company', 'proposed')`,
	)

	ctx := context.Background()

	if err := f.db.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ('https://e.example') RETURNING id`).Scan(&f.domainID); err != nil {
		t.Fatalf("err insert domain: %v", err)
	}

	if err := f.db.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', 'https://e.example/feed', true) RETURNING id`, f.domainID).Scan(&f.sourceID); err != nil {
		t.Fatalf("err insert source: %v", err)
	}

	return f
}

func (f *eventFixture) post(postedAt *time.Time, fetchedAt time.Time) domain.Post {
	f.t.Helper()

	return f.postFrom(f.sourceID, postedAt, fetchedAt)
}

func (f *eventFixture) postFrom(sourceID string, postedAt *time.Time, fetchedAt time.Time) domain.Post {
	f.t.Helper()

	p := domain.Post{SourceID: sourceID, DomainID: f.domainID, URL: "https://e.example/" + dbtest.RandomHex(f.t), PostedAt: postedAt, FetchedAt: fetchedAt}

	if err := f.db.QueryRow(context.Background(), `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, posted_at, fetched_at)
		VALUES ($1, $2, 'sv', $3, 't', 's', 'c', $4, $5)
		RETURNING id
		`, p.SourceID, p.URL, p.DomainID, p.PostedAt, p.FetchedAt).Scan(&p.ID); err != nil {
		f.t.Fatalf("err insert post: %v", err)
	}

	return p
}

// at is a post published and fetched at day n.
func (f *eventFixture) at(n int) domain.Post {
	posted := day(n)
	return f.post(&posted, posted)
}

func (f *eventFixture) join(post domain.Post, trusted bool, mentions ...discovery.ResolvedMention) (ids []string) {
	f.t.Helper()

	if err := pgx.BeginFunc(context.Background(), f.db, func(tx pgx.Tx) (err error) {
		ids, err = f.store.Join(context.Background(), tx, post, trusted, mentions)
		return err
	}); err != nil {
		f.t.Fatalf("err join: %v", err)
	}

	return ids
}

func (f *eventFixture) startedAt(id string) time.Time {
	f.t.Helper()

	var at time.Time
	if err := f.db.QueryRow(context.Background(), `SELECT started_at FROM events WHERE id = $1`, id).Scan(&at); err != nil {
		f.t.Fatalf("err get event %s: %v", id, err)
	}

	return at
}

func (f *eventFixture) count(q string, args ...any) (n int) {
	f.t.Helper()

	if err := f.db.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		f.t.Fatalf("err count %q: %v", q, err)
	}

	return n
}

// eventChanges lists the committed event and event_post changes as "kind op", oldest first.
func (f *eventFixture) eventChanges() []string {
	f.t.Helper()

	rows, err := f.db.Query(context.Background(), `
		SELECT kind || ' ' || op FROM changes
		WHERE kind IN ('event', 'event_post') AND pos IS NOT NULL
		ORDER BY pos
		`)
	if err != nil {
		f.t.Fatalf("err query changes: %v", err)
	}

	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatalf("err scan changes: %v", err)
	}

	return out
}

func (f *eventFixture) mergeEntities(from, to string) {
	f.t.Helper()

	s := NewEntityStore(f.db)
	if err := s.MergeEntities(context.Background(), from, to); err != nil {
		f.t.Fatalf("err merge entities: %v", err)
	}
}

func (f *eventFixture) events(entity string) []string {
	f.t.Helper()

	rows, err := f.db.Query(context.Background(), `SELECT id::text FROM events WHERE entity = $1 ORDER BY started_at`, entity)
	if err != nil {
		f.t.Fatalf("err query events: %v", err)
	}

	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatalf("err scan events: %v", err)
	}

	return ids
}

func (f *eventFixture) one(ids []string) string {
	f.t.Helper()

	if len(ids) != 1 {
		f.t.Fatalf("ids = %v, want one", ids)
	}

	return ids[0]
}

func TestJoinCreatesEvent(t *testing.T) {
	f := eventDB(t)
	p := f.at(0)

	id := f.one(f.join(p, true, volvoAcquisition))

	if got := f.startedAt(id); !got.Equal(day(0)) {
		t.Errorf("started_at = %v, want %v", got, day(0))
	}

	if n := f.count(`SELECT count(*) FROM events WHERE id = $1 AND entity = 'volvo_cars' AND action = 'acquisition'`, id); n != 1 {
		t.Errorf("event rows %d", n)
	}

	if n := f.count(`SELECT count(*) FROM event_posts WHERE event_id = $1 AND post_id = $2`, id, p.ID); n != 1 {
		t.Errorf("event_posts rows %d", n)
	}

	if got, want := f.eventChanges(), []string{"event created", "event_post created"}; !slices.Equal(got, want) {
		t.Errorf("changes = %v, want %v", got, want)
	}

	one(t, changesOf(t, f.db, domain.ChangeEvent, id), "event")
	one(t, changesOf(t, f.db, domain.ChangeEventPost, id+":"+p.ID), "event_post")

	proposed := f.at(0)
	f.one(f.join(proposed, true, discovery.ResolvedMention{Entity: "northvolt", Action: "acquisition", Relevant: true}))

	if n := f.count(`SELECT count(*) FROM events WHERE entity = 'northvolt'`); n != 1 {
		t.Errorf("proposed entity events %d", n)
	}
}

func TestJoinPostTime(t *testing.T) {
	f := eventDB(t)

	dated := time.Date(2023, 3, 1, 9, 0, 0, 0, time.UTC)
	undatedFetch := time.Date(2024, 5, 1, 9, 0, 0, 0, time.UTC)
	lateFetch := time.Date(2025, 7, 1, 9, 0, 0, 0, time.UTC)
	future := lateFetch.Add(48 * time.Hour)

	cases := map[string]struct {
		post domain.Post
		want time.Time
	}{
		"posted_at":            {f.post(&dated, dated.AddDate(0, 0, 1)), dated},
		"undated":              {f.post(nil, undatedFetch), undatedFetch},
		"posted after fetched": {f.post(&future, lateFetch), lateFetch},
	}

	for name, c := range cases {
		id := f.one(f.join(c.post, true, volvoAcquisition))

		if got := f.startedAt(id); !got.Equal(c.want) {
			t.Errorf("%s: started_at = %v, want %v", name, got, c.want)
		}
	}
}

func TestJoinWindow(t *testing.T) {
	f := eventDB(t)
	first := f.one(f.join(f.at(0), true, volvoAcquisition))

	if got := f.one(f.join(f.at(6), true, volvoAcquisition)); got != first {
		t.Errorf("day 6 joined %s, want %s", got, first)
	}

	if got := f.one(f.join(f.at(-6), true, volvoAcquisition)); got != first {
		t.Errorf("day -6 joined %s, want %s", got, first)
	}

	if got := f.startedAt(first); !got.Equal(day(0)) {
		t.Errorf("started_at = %v, want %v", got, day(0))
	}

	second := f.one(f.join(f.at(8), true, volvoAcquisition))
	if second == first {
		t.Fatalf("day 8 joined the day 0 event")
	}

	if got := f.startedAt(second); !got.Equal(day(8)) {
		t.Errorf("second started_at = %v, want %v", got, day(8))
	}

	if n := f.count(`SELECT count(*) FROM events`); n != 2 {
		t.Errorf("events %d", n)
	}
}

func TestJoinWindowEdges(t *testing.T) {
	f := eventDB(t)
	first := f.one(f.join(f.at(0), true, volvoAcquisition))

	if got := f.one(f.join(f.at(7), true, volvoAcquisition)); got != first {
		t.Errorf("exactly 7 days after joined %s, want %s", got, first)
	}

	if got := f.one(f.join(f.at(-7), true, volvoAcquisition)); got != first {
		t.Errorf("exactly 7 days before joined %s, want %s", got, first)
	}

	past := day(7).Add(time.Second)
	if got := f.one(f.join(f.post(&past, past), true, volvoAcquisition)); got == first {
		t.Errorf("7 days and 1 second after joined the day 0 event")
	}

	if n := f.count(`SELECT count(*) FROM events`); n != 2 {
		t.Errorf("events %d, want 2", n)
	}
}

func TestJoinClosest(t *testing.T) {
	f := eventDB(t)
	early := f.one(f.join(f.at(0), true, volvoAcquisition))
	late := f.one(f.join(f.at(10), true, volvoAcquisition))

	if early == late {
		t.Fatalf("day 10 joined the day 0 event")
	}

	if got := f.one(f.join(f.at(6), true, volvoAcquisition)); got != late {
		t.Errorf("day 6 joined %s, want the day 10 event %s", got, late)
	}

	if got := f.one(f.join(f.at(5), true, volvoAcquisition)); got != early {
		t.Errorf("day 5 joined %s, want the day 0 event %s", got, early)
	}
}

func TestJoinUntrusted(t *testing.T) {
	f := eventDB(t)

	if ids := f.join(f.at(0), false, volvoAcquisition); len(ids) != 0 {
		t.Fatalf("untrusted with no event joined %v", ids)
	}

	if n := f.count(`SELECT count(*) FROM events`); n != 0 {
		t.Fatalf("events %d", n)
	}

	id := f.one(f.join(f.at(0), true, volvoAcquisition))
	p := f.at(1)

	if got := f.one(f.join(p, false, volvoAcquisition)); got != id {
		t.Errorf("untrusted joined %s, want %s", got, id)
	}

	if n := f.count(`SELECT count(*) FROM events`); n != 1 {
		t.Errorf("events %d", n)
	}
}

func TestJoinIrrelevant(t *testing.T) {
	f := eventDB(t)
	irrelevant := volvoAcquisition
	irrelevant.Relevant = false

	if ids := f.join(f.at(0), true, irrelevant); len(ids) != 0 {
		t.Fatalf("irrelevant joined %v", ids)
	}

	f.one(f.join(f.at(0), true, volvoAcquisition))

	if ids := f.join(f.at(1), true, irrelevant); len(ids) != 0 {
		t.Errorf("irrelevant joined %v", ids)
	}

	if n := f.count(`SELECT count(*) FROM event_posts`); n != 1 {
		t.Errorf("event_posts %d", n)
	}
}

func TestJoinTwoActions(t *testing.T) {
	f := eventDB(t)
	p := f.at(0)

	ids := f.join(p, true, volvoAcquisition, volvoEarnings)
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("ids = %v, want two events", ids)
	}

	if n := f.count(`SELECT count(*) FROM event_posts WHERE post_id = $1`, p.ID); n != 2 {
		t.Errorf("event_posts %d", n)
	}
}

func TestJoinDisabledEntity(t *testing.T) {
	f := eventDB(t)
	f.one(f.join(f.at(0), true, volvoAcquisition))
	execAll(t, f.db, `UPDATE entities SET enabled = false WHERE key = 'volvo_cars'`)

	if ids := f.join(f.at(1), true, volvoAcquisition); len(ids) != 0 {
		t.Errorf("joined %v", ids)
	}

	if ids := f.join(f.at(20), true, volvoAcquisition); len(ids) != 0 {
		t.Errorf("created %v", ids)
	}

	if n := f.count(`SELECT count(*) FROM event_posts`); n != 1 {
		t.Errorf("event_posts %d", n)
	}

	if n := f.count(`SELECT count(*) FROM events`); n != 1 {
		t.Errorf("events %d", n)
	}
}

func TestJoinTwice(t *testing.T) {
	f := eventDB(t)
	p := f.at(0)

	first := f.join(p, true, volvoAcquisition, volvoEarnings)
	before := f.eventChanges()

	if again := f.join(p, true, volvoAcquisition, volvoEarnings); !slices.Equal(again, first) {
		t.Errorf("ids = %v, want %v", again, first)
	}

	if got := f.eventChanges(); !slices.Equal(got, before) {
		t.Errorf("changes = %v, want %v", got, before)
	}
}

func TestJoinSetsQueryEvent(t *testing.T) {
	f := eventDB(t)
	ctx := context.Background()
	p := f.at(0)

	var otherEvent string
	if err := f.db.QueryRow(ctx, `INSERT INTO events (entity, action, started_at) VALUES ('volvo_cars', 'acquisition', '2020-01-01') RETURNING id`).Scan(&otherEvent); err != nil {
		t.Fatalf("err insert event: %v", err)
	}

	queries := map[string]string{}

	for name, q := range map[string]string{
		"event":  `INSERT INTO discovery_search_queries (normalized_entity, action, query) VALUES ('volvo_cars', 'acquisition', 'Volvo Cars köper') RETURNING id`,
		"depth":  `INSERT INTO discovery_search_queries (normalized_entity, action, query) VALUES ('volvo_cars', 'depth', 'Volvo Cars') RETURNING id`,
		"linked": `INSERT INTO discovery_search_queries (normalized_entity, action, query, event_id) VALUES ('volvo_cars', 'acquisition', 'Volvo Cars förvärvar', '` + otherEvent + `') RETURNING id`,
	} {
		var id string
		if err := f.db.QueryRow(ctx, q).Scan(&id); err != nil {
			t.Fatalf("err insert %s query: %v", name, err)
		}

		if _, err := f.db.Exec(ctx, `INSERT INTO discovery_search_query_posts (query_id, post_id) VALUES ($1, $2)`, id, p.ID); err != nil {
			t.Fatalf("err link %s query: %v", name, err)
		}

		queries[name] = id
	}

	id := f.one(f.join(p, true, volvoAcquisition))

	want := map[string]*string{"event": &id, "depth": nil, "linked": &otherEvent}

	for name, w := range want {
		var got *string
		if err := f.db.QueryRow(ctx, `SELECT event_id::text FROM discovery_search_queries WHERE id = $1`, queries[name]).Scan(&got); err != nil {
			t.Fatalf("err get %s query: %v", name, err)
		}

		if (got == nil) != (w == nil) || (got != nil && *got != *w) {
			t.Errorf("%s query event_id = %v, want %v", name, deref(got), deref(w))
		}
	}
}

func TestMergeEntitiesMovesEvents(t *testing.T) {
	f := eventDB(t)
	id := f.one(f.join(f.at(0), true, northAcquisition))

	f.mergeEntities("northvolt", "volvo_cars")

	if got := f.events("volvo_cars"); !slices.Equal(got, []string{id}) {
		t.Fatalf("volvo_cars events = %v, want [%s]", got, id)
	}

	changes := changesOf(t, f.db, domain.ChangeEvent, id)
	if len(changes) != 2 || changes[1].Op != domain.OpUpdated {
		t.Fatalf("event changes = %+v, want created then updated", changes)
	}

	if got := dataOf(t, changes[1])["entityKey"]; got != "volvo_cars" {
		t.Errorf("updated entityKey = %v, want volvo_cars", got)
	}
}

func TestMergeEntitiesFoldsEvents(t *testing.T) {
	f := eventDB(t)
	kept := f.one(f.join(f.at(0), true, volvoAcquisition))
	both := f.at(3)
	folded := f.one(f.join(both, true, northAcquisition))
	f.one(f.join(both, true, volvoAcquisition))

	before := len(f.eventChanges())
	f.mergeEntities("northvolt", "volvo_cars")

	if got := f.events("volvo_cars"); !slices.Equal(got, []string{kept}) {
		t.Fatalf("volvo_cars events = %v, want [%s]", got, kept)
	}

	if got := f.startedAt(kept); !got.Equal(day(0)) {
		t.Errorf("started_at = %v, want %v", got, day(0))
	}

	if n := f.count(`SELECT count(*) FROM event_posts WHERE event_id = $1`, kept); n != 2 {
		t.Errorf("kept event posts %d, want 2", n)
	}

	removed := changesOf(t, f.db, domain.ChangeEvent, folded)
	if last := removed[len(removed)-1]; last.Op != domain.OpRemoved || dataOf(t, last)["mergedInto"] != kept {
		t.Errorf("last folded event change = %+v, want removed into %s", last, kept)
	}

	one(t, changesOf(t, f.db, domain.ChangeEventPost, kept+":"+both.ID), "kept event_post")

	if got := changesOf(t, f.db, domain.ChangeEventPost, folded+":"+both.ID); len(got) != 2 || got[1].Op != domain.OpRemoved {
		t.Errorf("folded event_post changes = %+v, want created then removed", got)
	}

	merge := f.eventChanges()[before:]
	removedAt := slices.Index(merge, "event removed")
	postAt := slices.IndexFunc(merge, func(c string) bool { return strings.HasPrefix(c, "event_post ") })

	if removedAt < 0 || postAt < 0 || removedAt > postAt {
		t.Fatalf("merge changes = %v, want event removed before any event_post change", merge)
	}

	if merge[len(merge)-1] != "event updated" {
		t.Errorf("merge changes = %v, want event updated last", merge)
	}
}

func TestFoldChain(t *testing.T) {
	f := eventDB(t)
	first := f.one(f.join(f.at(0), true, volvoAcquisition))
	last := f.one(f.join(f.at(12), true, volvoAcquisition))
	f.one(f.join(f.at(6), true, northAcquisition))

	f.mergeEntities("northvolt", "volvo_cars")

	if got := f.events("volvo_cars"); !slices.Equal(got, []string{first, last}) {
		t.Errorf("volvo_cars events = %v, want [%s %s]", got, first, last)
	}

	if n := f.count(`SELECT count(*) FROM event_posts WHERE event_id = $1`, first); n != 2 {
		t.Errorf("day 0 event posts %d, want 2", n)
	}
}

// The window is inclusive, as in Join, so events exactly a window apart fold.
func TestFoldWindowEdge(t *testing.T) {
	f := eventDB(t)
	kept := f.one(f.join(f.at(0), true, volvoAcquisition))
	edge := f.at(0).FetchedAt.Add(domain.EventWindow)
	f.one(f.join(f.post(&edge, edge), true, northAcquisition))

	f.mergeEntities("northvolt", "volvo_cars")

	if got := f.events("volvo_cars"); !slices.Equal(got, []string{kept}) {
		t.Errorf("volvo_cars events = %v, want [%s]", got, kept)
	}

	if n := f.count(`SELECT count(*) FROM event_posts WHERE event_id = $1`, kept); n != 2 {
		t.Errorf("kept event posts %d, want 2", n)
	}
}

func TestMergeTagFoldsEvents(t *testing.T) {
	f := eventDB(t)
	early := f.at(0)
	kept := f.one(f.join(early, true, volvoAcquisition))
	late := f.at(2)
	folded := f.one(f.join(late, true, volvoEarnings))

	s := NewTagStore(f.db)
	if err := s.MergeTag(context.Background(), "acquisition", "earnings"); err != nil {
		t.Fatalf("err merge tag: %v", err)
	}

	if got := f.events("volvo_cars"); !slices.Equal(got, []string{kept}) {
		t.Fatalf("volvo_cars events = %v, want [%s]", got, kept)
	}

	if n := f.count(`SELECT count(*) FROM events WHERE id = $1 AND action = 'earnings'`, kept); n != 1 {
		t.Errorf("kept event action not earnings")
	}

	for _, p := range []domain.Post{early, late} {
		if n := f.count(`SELECT count(*) FROM event_posts WHERE event_id = $1 AND post_id = $2`, kept, p.ID); n != 1 {
			t.Errorf("post %s in kept event %d times", p.ID, n)
		}
	}

	one(t, changesOf(t, f.db, domain.ChangeEventPost, kept+":"+late.ID), "moved event_post")

	if got := changesOf(t, f.db, domain.ChangeEventPost, folded+":"+late.ID); len(got) != 2 || got[1].Op != domain.OpRemoved {
		t.Errorf("folded event_post changes = %+v, want created then removed", got)
	}
}

func TestFoldRepointsQueries(t *testing.T) {
	f := eventDB(t)
	kept := f.one(f.join(f.at(0), true, volvoAcquisition))
	folded := f.one(f.join(f.at(3), true, northAcquisition))

	var query string
	if err := f.db.QueryRow(context.Background(), `
		INSERT INTO discovery_search_queries (normalized_entity, action, query, event_id) VALUES ('northvolt', 'acquisition', 'Northvolt köps', $1) RETURNING id
		`, folded).Scan(&query); err != nil {
		t.Fatalf("err insert query: %v", err)
	}

	f.mergeEntities("northvolt", "volvo_cars")

	if n := f.count(`SELECT count(*) FROM discovery_search_queries WHERE id = $1 AND event_id = $2`, query, kept); n != 1 {
		t.Errorf("query does not point at the kept event %s", kept)
	}
}

func TestMergeEntitiesFoldedEventNotUpdated(t *testing.T) {
	f := eventDB(t)
	f.one(f.join(f.at(0), true, volvoAcquisition))
	folded := f.one(f.join(f.at(3), true, northAcquisition))
	survivor := f.one(f.join(f.at(20), true, northAcquisition))

	f.mergeEntities("northvolt", "volvo_cars")

	for _, c := range changesOf(t, f.db, domain.ChangeEvent, folded) {
		if c.Op == domain.OpUpdated || len(c.Data) == 0 || string(c.Data) == "null" {
			t.Errorf("folded event change = %+v, want no updated and no null data", c)
		}
	}

	changes := changesOf(t, f.db, domain.ChangeEvent, survivor)
	if len(changes) != 2 || changes[1].Op != domain.OpUpdated {
		t.Errorf("survivor changes = %+v, want created then updated", changes)
	}
}

// mergeTagDuringJoin joins post in an open transaction, starts a tag merge once the join has
// written, and commits the join once the merge waits on it.
func (f *eventFixture) mergeTagDuringJoin(post domain.Post, m discovery.ResolvedMention, from, to string) {
	f.t.Helper()
	ctx := context.Background()

	tx, err := f.db.Begin(ctx)
	if err != nil {
		f.t.Fatalf("err begin join: %v", err)
	}
	defer tx.Rollback(ctx)

	if _, err := f.store.Join(ctx, tx, post, true, []discovery.ResolvedMention{m}); err != nil {
		f.t.Fatalf("err join: %v", err)
	}

	s := NewTagStore(f.db)
	done := make(chan error, 1)
	go func() { done <- s.MergeTag(ctx, from, to) }()

	deadline := time.Now().Add(5 * time.Second)
	for f.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 0 {
		if time.Now().After(deadline) {
			f.t.Fatalf("merge never waited on the join")
		}

		time.Sleep(10 * time.Millisecond)
	}

	if err := tx.Commit(ctx); err != nil {
		f.t.Fatalf("err commit join: %v", err)
	}

	if err := <-done; err != nil {
		f.t.Fatalf("err merge tag: %v", err)
	}
}

func TestMergeTagWaitsForJoinMembership(t *testing.T) {
	f := eventDB(t)
	kept := f.one(f.join(f.at(0), true, volvoEarnings))
	folded := f.one(f.join(f.at(2), true, volvoAcquisition))
	p := f.at(3)

	f.mergeTagDuringJoin(p, volvoAcquisition, "acquisition", "earnings")

	if n := f.count(`SELECT count(*) FROM event_posts WHERE event_id = $1 AND post_id = $2`, kept, p.ID); n != 1 {
		t.Errorf("concurrent post in kept event %d times, want 1", n)
	}

	one(t, changesOf(t, f.db, domain.ChangeEventPost, kept+":"+p.ID), "moved event_post")

	if got := changesOf(t, f.db, domain.ChangeEventPost, folded+":"+p.ID); len(got) != 2 || got[1].Op != domain.OpRemoved {
		t.Errorf("folded event_post changes = %+v, want created then removed", got)
	}
}

func TestMergeTagWaitsForJoinEvent(t *testing.T) {
	f := eventDB(t)
	f.one(f.join(f.at(0), true, volvoEarnings))
	p := f.at(0)

	f.mergeTagDuringJoin(p, northAcquisition, "acquisition", "earnings")

	created := f.one(f.events("northvolt"))

	if n := f.count(`SELECT count(*) FROM events WHERE id = $1 AND action = 'earnings'`, created); n != 1 {
		t.Errorf("concurrent event did not move to earnings")
	}

	if n := f.count(`SELECT count(*) FROM event_posts WHERE event_id = $1 AND post_id = $2`, created, p.ID); n != 1 {
		t.Errorf("concurrent post in moved event %d times, want 1", n)
	}

	changes := changesOf(t, f.db, domain.ChangeEvent, created)
	if len(changes) != 2 || changes[1].Op != domain.OpUpdated {
		t.Errorf("concurrent event changes = %+v, want created then updated", changes)
	}
}

func (f *eventFixture) source(enabled bool) string {
	f.t.Helper()

	var id string
	if err := f.db.QueryRow(context.Background(), `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', $2, $3) RETURNING id`,
		f.domainID, "https://e.example/"+dbtest.RandomHex(f.t), enabled).Scan(&id); err != nil {
		f.t.Fatalf("err insert source: %v", err)
	}

	return id
}

// duplicate stores a raw post that repeats the raw post of, creating that one if needed.
func (f *eventFixture) duplicate(of domain.Post, sourceID string, fetchedAt time.Time) domain.EventDuplicate {
	f.t.Helper()
	ctx := context.Background()

	var original string
	if err := f.db.QueryRow(ctx, `
		INSERT INTO raw_posts (source_id, url, lang, domain_id, raw_content, content, status, fetched_at)
		VALUES ($1, $2, 'sv', $3, '', '{}', 'accepted', $4)
		ON CONFLICT (url) DO UPDATE SET status = raw_posts.status
		RETURNING id
		`, of.SourceID, of.URL, f.domainID, of.FetchedAt).Scan(&original); err != nil {
		f.t.Fatalf("err insert original: %v", err)
	}

	d := domain.EventDuplicate{PostID: of.ID, URL: "https://e.example/" + dbtest.RandomHex(f.t), SourceID: sourceID, DomainURL: "https://e.example", FetchedAt: fetchedAt}
	if err := f.db.QueryRow(ctx, `
		INSERT INTO raw_posts (source_id, url, lang, domain_id, raw_content, content, status, fetched_at, duplicate_of)
		VALUES ($1, $2, 'sv', $3, '', '{}', 'duplicate', $4, $5)
		RETURNING id
		`, d.SourceID, d.URL, f.domainID, d.FetchedAt, original).Scan(&d.ID); err != nil {
		f.t.Fatalf("err insert duplicate: %v", err)
	}

	return d
}

func (f *eventFixture) link(postID, entity string, sentiment *float64) {
	f.t.Helper()

	if _, err := f.db.Exec(context.Background(), `INSERT INTO post_entities (post_id, entity, relevance, sentiment) VALUES ($1, $2, 80, $3)`, postID, entity, sentiment); err != nil {
		f.t.Fatalf("err link %s: %v", entity, err)
	}
}

func (f *eventFixture) get(id string) domain.EventDetail {
	f.t.Helper()

	e, err := f.store.GetPublic(context.Background(), id)
	if err != nil {
		f.t.Fatalf("err get event %s: %v", id, err)
	}

	return e
}

func (f *eventFixture) list(filter domain.EventFilter) []string {
	f.t.Helper()

	events, err := f.store.ListPublic(context.Background(), filter)
	if err != nil {
		f.t.Fatalf("err list events: %v", err)
	}

	ids := []string{}
	for _, e := range events {
		ids = append(ids, e.ID)
	}

	return ids
}

func TestEventCounts(t *testing.T) {
	f := eventDB(t)
	s2 := f.source(false)
	s3 := f.source(true)

	p1 := f.at(0)
	p2 := f.postFrom(s2, new(day(1)), day(1))
	id := f.one(f.join(p1, true, volvoAcquisition))
	f.join(p2, false, volvoAcquisition)

	f.duplicate(p1, s3, day(2))
	f.duplicate(p2, f.sourceID, day(2))

	other := f.at(0)
	f.duplicate(other, s3, day(2))

	got := f.get(id).Event
	if got.PostCount != 2 || got.DuplicateCount != 2 || got.SourceCount != 3 || got.TrustedSourceCount != 2 {
		t.Errorf("counts %+v", got)
	}

	if got.ID != id || got.Entity != "volvo_cars" || got.Action != "acquisition" || got.EntityID == "" || !got.StartedAt.Equal(day(0)) {
		t.Errorf("event %+v", got)
	}

	execAll(t, f.db, `UPDATE sources SET status = 'flagged' WHERE id = '`+s3+`'`)

	events, err := f.store.ListPublic(context.Background(), domain.EventFilter{})
	if err != nil || len(events) != 1 {
		t.Fatalf("list %v, %v", events, err)
	}

	if e := events[0]; e.PostCount != 2 || e.DuplicateCount != 2 || e.SourceCount != 3 || e.TrustedSourceCount != 1 {
		t.Errorf("list counts after flagging %+v", e)
	}
}

func TestEventFirstReport(t *testing.T) {
	f := eventDB(t)
	s3 := f.source(true)

	p1 := f.post(new(day(0)), day(1))
	p2 := f.at(0)
	id := f.one(f.join(p1, true, volvoAcquisition))
	f.join(p2, true, volvoAcquisition)

	want := domain.EventReport{URL: p2.URL, SourceID: f.sourceID, DomainURL: "https://e.example", FetchedAt: day(0)}
	if got := f.firstReport(id); got != want {
		t.Errorf("first report %+v, want %+v", got, want)
	}

	d := f.duplicate(p1, s3, day(-1))

	want = domain.EventReport{URL: d.URL, SourceID: s3, DomainURL: "https://e.example", FetchedAt: day(-1), Duplicate: true}
	if got := f.firstReport(id); got != want {
		t.Errorf("first report %+v, want %+v", got, want)
	}
}

func (f *eventFixture) firstReport(id string) domain.EventReport {
	f.t.Helper()

	r := f.get(id).FirstReport
	r.FetchedAt = r.FetchedAt.UTC()

	return r
}

func TestEventSentiment(t *testing.T) {
	f := eventDB(t)

	p1, p2 := f.at(0), f.at(1)
	id := f.one(f.join(p1, true, volvoAcquisition))
	f.join(p2, true, volvoAcquisition)
	f.link(p1.ID, "volvo_cars", new(0.5))
	f.link(p2.ID, "volvo_cars", new(-0.1))
	f.link(p1.ID, "northvolt", new(1.0))
	f.duplicate(p1, f.sourceID, day(2))

	got := f.get(id).Sentiment
	if got == nil || *got < 0.2-1e-6 || *got > 0.2+1e-6 {
		t.Errorf("sentiment %v, want 0.2", got)
	}

	p3 := f.at(0)
	unscored := f.one(f.join(p3, true, volvoEarnings))
	f.link(p3.ID, "volvo_cars", nil)

	if got := f.get(unscored).Sentiment; got != nil {
		t.Errorf("unscored sentiment %v, want nil", *got)
	}
}

func TestEventEarliestAt(t *testing.T) {
	f := eventDB(t)

	id := f.one(f.join(f.at(0), true, volvoAcquisition))
	f.join(f.post(new(day(-3)), day(2)), true, volvoAcquisition)
	f.join(f.post(new(day(5)), day(1)), true, volvoAcquisition)

	got := f.get(id)
	if !got.StartedAt.Equal(day(0)) || !got.EarliestAt.Equal(day(-3)) || !got.LatestAt.Equal(day(1)) {
		t.Errorf("startedAt %v, earliestAt %v, latestAt %v", got.StartedAt, got.EarliestAt, got.LatestAt)
	}
}

func TestListEventsFilters(t *testing.T) {
	f := eventDB(t)
	execAll(t, f.db, `INSERT INTO entities (key, name, kind, status) VALUES ('ericsson', 'Ericsson', 'company', 'active')`)

	volvoAcq := f.one(f.join(f.at(0), true, volvoAcquisition))
	volvoEarn := f.one(f.join(f.at(1), true, volvoEarnings))
	ericssonAcq := f.one(f.join(f.at(2), true, discovery.ResolvedMention{Entity: "ericsson", Action: "acquisition", Relevant: true}))
	f.one(f.join(f.at(3), true, northAcquisition))

	cases := map[string]struct {
		filter domain.EventFilter
		want   []string
	}{
		"all":     {domain.EventFilter{}, []string{ericssonAcq, volvoEarn, volvoAcq}},
		"entity":  {domain.EventFilter{Entity: "volvo_cars"}, []string{volvoEarn, volvoAcq}},
		"action":  {domain.EventFilter{Action: "acquisition"}, []string{ericssonAcq, volvoAcq}},
		"both":    {domain.EventFilter{Entity: "volvo_cars", Action: "earnings"}, []string{volvoEarn}},
		"after":   {domain.EventFilter{After: ericssonAcq}, []string{volvoEarn, volvoAcq}},
		"limit":   {domain.EventFilter{Filter: query.Filter{Limit: "1"}, After: volvoEarn}, []string{volvoAcq}},
		"hidden":  {domain.EventFilter{Entity: "northvolt"}, []string{}},
		"unknown": {domain.EventFilter{Entity: "nope"}, []string{}},
	}

	for name, c := range cases {
		if got := f.list(c.filter); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}

	for _, after := range []string{"abc", "00000000-0000-0000-0000-000000000000"} {
		if _, err := f.store.ListPublic(context.Background(), domain.EventFilter{After: after}); !errors.Is(err, domain.ErrInvalidFilter) {
			t.Errorf("after %q: err %v", after, err)
		}
	}
}

func TestListEventsPagesTies(t *testing.T) {
	f := eventDB(t)
	execAll(t, f.db, `INSERT INTO entities (key, name, kind, status) VALUES ('ericsson', 'Ericsson', 'company', 'active')`)

	want := []string{
		f.one(f.join(f.at(0), true, volvoAcquisition)),
		f.one(f.join(f.at(0), true, volvoEarnings)),
		f.one(f.join(f.at(0), true, discovery.ResolvedMention{Entity: "ericsson", Action: "acquisition", Relevant: true})),
	}
	slices.Sort(want)
	slices.Reverse(want)

	got := []string{}
	after := ""

	for range want {
		page := f.list(domain.EventFilter{Filter: query.Filter{Limit: "1"}, After: after})
		if len(page) != 1 {
			t.Fatalf("page after %q = %v, want one event", after, page)
		}

		got = append(got, page[0])
		after = page[0]
	}

	if !slices.Equal(got, want) {
		t.Errorf("pages %v, want %v", got, want)
	}

	if rest := f.list(domain.EventFilter{After: after}); len(rest) != 0 {
		t.Errorf("after the last page %v, want none", rest)
	}
}

// Many events of few entities, so reading the newest page off the index beats sorting them all.
func TestListEventsUsesStartedIndex(t *testing.T) {
	f := eventDB(t)
	ctx := context.Background()

	execAll(t, f.db,
		`INSERT INTO events (entity, action, started_at) SELECT 'volvo_cars', 'acquisition', now() - g * interval '1 hour' FROM generate_series(1, 5000) g`,
		`ANALYZE`,
	)

	rows, err := f.db.Query(ctx, `EXPLAIN `+listPublicQuery(""), "", "", 30)
	if err != nil {
		t.Fatal(err)
	}

	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}

	if !slices.ContainsFunc(plan, func(l string) bool { return strings.Contains(l, "events_started_idx") }) {
		t.Errorf("plan does not use events_started_idx:\n%s", strings.Join(plan, "\n"))
	}
}

func TestGetEventHidden(t *testing.T) {
	f := eventDB(t)

	off := f.one(f.join(f.at(0), true, volvoAcquisition))
	removed := f.one(f.join(f.at(0), true, volvoEarnings))
	f.get(off)

	execAll(t, f.db,
		`UPDATE entities SET enabled = false WHERE key = 'volvo_cars'`,
		`DELETE FROM events WHERE id = '`+removed+`'`,
	)

	for _, id := range []string{off, removed, "abc"} {
		if _, err := f.store.GetPublic(context.Background(), id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: err %v", id, err)
		}
	}
}

func TestGetEventLists(t *testing.T) {
	f := eventDB(t)
	s3 := f.source(true)

	p1, p2 := f.at(0), f.at(1)
	id := f.one(f.join(p1, true, volvoAcquisition))
	f.join(p2, true, volvoAcquisition)
	d := f.duplicate(p1, s3, day(2))
	d.Source = domain.PostSource{Trusted: true, Status: "active", Origin: domain.OriginManual}

	outside := f.at(0)
	f.duplicate(outside, s3, day(2))

	got := f.get(id)

	if len(got.Posts) != 2 || got.Posts[0].ID != p2.ID || got.Posts[1].ID != p1.ID {
		t.Fatalf("posts %+v", got.Posts)
	}

	for _, p := range got.Posts {
		if p.Content != "" || p.Title != "t" || !slices.Equal(p.Events, []string{id}) {
			t.Errorf("post %+v", p)
		}
	}

	if len(got.Duplicates) == 1 {
		got.Duplicates[0].FetchedAt = got.Duplicates[0].FetchedAt.UTC()
	}

	if len(got.Duplicates) != 1 || got.Duplicates[0] != d {
		t.Errorf("duplicates %+v, want %+v", got.Duplicates, d)
	}

	empty := f.get(f.one(f.join(f.at(0), true, volvoEarnings)))
	if empty.Duplicates == nil || len(empty.Duplicates) != 0 {
		t.Errorf("no duplicates %v", empty.Duplicates)
	}
}

// mention stores a non-depth query of entity and action that found post, and links post to entity at relevance.
func (f *eventFixture) mention(post domain.Post, entity, action string, relevance *int) (queryID string) {
	f.t.Helper()
	ctx := context.Background()

	if err := f.db.QueryRow(ctx, `
		INSERT INTO discovery_search_queries (normalized_entity, action, query) VALUES ($1, $2, $1 || ' ' || $2)
		ON CONFLICT (query) WHERE action <> 'depth' DO UPDATE SET query = EXCLUDED.query
		RETURNING id
		`, entity, action).Scan(&queryID); err != nil {
		f.t.Fatalf("err insert query: %v", err)
	}

	if _, err := f.db.Exec(ctx, `INSERT INTO discovery_search_query_posts (query_id, post_id) VALUES ($1, $2)`, queryID, post.ID); err != nil {
		f.t.Fatalf("err link query: %v", err)
	}

	if _, err := f.db.Exec(ctx, `INSERT INTO post_entities (post_id, entity, relevance) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, post.ID, entity, relevance); err != nil {
		f.t.Fatalf("err link %s: %v", entity, err)
	}

	return queryID
}

func (f *eventFixture) backfill() int {
	f.t.Helper()

	n, err := f.store.Backfill(context.Background())
	if err != nil {
		f.t.Fatalf("err backfill: %v", err)
	}

	return n
}

func (f *eventFixture) members(id string) []string {
	f.t.Helper()

	rows, err := f.db.Query(context.Background(), `SELECT post_id::text FROM event_posts WHERE event_id = $1 ORDER BY post_id`, id)
	if err != nil {
		f.t.Fatalf("err query members: %v", err)
	}

	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatalf("err scan members: %v", err)
	}

	return ids
}

func TestBackfillEventsReplays(t *testing.T) {
	f := eventDB(t)
	ctx := context.Background()

	// Stored newest first, so only replaying by t lets the trusted day 0 post open the window.
	posted := day(2)
	untrusted := f.postFrom(f.source(false), &posted, posted)
	recent := f.at(0)
	old := f.at(-730)

	var q string
	for _, p := range []domain.Post{untrusted, recent, old} {
		q = f.mention(p, "volvo_cars", "acquisition", new(80))
	}

	if n := f.backfill(); n != 3 {
		t.Errorf("memberships %d, want 3", n)
	}

	events := f.events("volvo_cars")
	if len(events) != 2 {
		t.Fatalf("events %v, want 2", events)
	}

	if got := f.startedAt(events[0]); !got.Equal(day(-730)) {
		t.Errorf("old event started %v, want %v", got, day(-730))
	}

	if got, want := f.members(events[0]), []string{old.ID}; !slices.Equal(got, want) {
		t.Errorf("old event posts %v, want %v", got, want)
	}

	if got := f.startedAt(events[1]); !got.Equal(day(0)) {
		t.Errorf("recent event started %v, want %v", got, day(0))
	}

	if got, want := f.members(events[1]), sorted([]string{recent.ID, untrusted.ID}); !slices.Equal(got, want) {
		t.Errorf("recent event posts %v, want %v", got, want)
	}

	var eventID string
	if err := f.db.QueryRow(ctx, `SELECT event_id::text FROM discovery_search_queries WHERE id = $1`, q).Scan(&eventID); err != nil {
		t.Fatalf("err get query: %v", err)
	}

	if eventID != events[0] {
		t.Errorf("query event %s, want the old event %s", eventID, events[0])
	}
}

func TestBackfillEventsSkipsIrrelevant(t *testing.T) {
	f := eventDB(t)

	f.mention(f.at(0), "volvo_cars", "acquisition", new(20))

	unlinked := f.at(0)
	f.mention(unlinked, "volvo_cars", "acquisition", nil)

	if _, err := f.db.Exec(context.Background(), `DELETE FROM post_entities WHERE post_id = $1`, unlinked.ID); err != nil {
		t.Fatalf("err unlink: %v", err)
	}

	if n := f.backfill(); n != 0 {
		t.Errorf("memberships %d, want 0", n)
	}

	if n := f.count(`SELECT count(*) FROM events`); n != 0 {
		t.Errorf("events %d, want 0", n)
	}
}

func TestBackfillEventsTwice(t *testing.T) {
	f := eventDB(t)

	f.mention(f.at(0), "volvo_cars", "acquisition", new(80))
	f.mention(f.at(1), "volvo_cars", "acquisition", nil)

	if n := f.backfill(); n != 2 {
		t.Fatalf("first run memberships %d, want 2", n)
	}

	before := f.eventChanges()

	if n := f.backfill(); n != 0 {
		t.Errorf("second run memberships %d, want 0", n)
	}

	if got := f.eventChanges(); !slices.Equal(got, before) {
		t.Errorf("changes = %v, want %v", got, before)
	}
}

func TestBackfillEventsResolvesMergedActions(t *testing.T) {
	f := eventDB(t)

	execAll(t, f.db, `INSERT INTO tag_aliases (alias, key) VALUES ('buyout', 'acquisition')`)

	merged := f.at(0)
	q := f.mention(merged, "volvo_cars", "buyout", new(80))
	f.mention(f.at(0), "volvo_cars", "unknown_action", new(80))

	if n := f.backfill(); n != 1 {
		t.Errorf("memberships %d, want 1", n)
	}

	var action string
	if err := f.db.QueryRow(context.Background(), `
		SELECT ev.action FROM events ev JOIN event_posts ep ON ep.event_id = ev.id WHERE ep.post_id = $1
		`, merged.ID).Scan(&action); err != nil {
		t.Fatalf("err get event of merged post: %v", err)
	}

	if action != "acquisition" {
		t.Errorf("event action %s, want acquisition", action)
	}

	var queryEvent *string
	if err := f.db.QueryRow(context.Background(), `SELECT event_id::text FROM discovery_search_queries WHERE id = $1`, q).Scan(&queryEvent); err != nil {
		t.Fatalf("err get query: %v", err)
	}

	if want := f.one(f.events("volvo_cars")); queryEvent == nil || *queryEvent != want {
		t.Errorf("aliased query event %v, want %s", deref(queryEvent), want)
	}

	if n := f.count(`SELECT count(*) FROM events`); n != 1 {
		t.Errorf("events %d, want 1", n)
	}

	if n := f.backfill(); n != 0 {
		t.Errorf("second run memberships %d, want 0", n)
	}
}

func (f *eventFixture) backfillPairs() []string {
	f.t.Helper()
	ctx := context.Background()

	conn, err := f.db.Acquire(ctx)
	if err != nil {
		f.t.Fatalf("err acquire: %v", err)
	}
	defer conn.Release()

	pairs, err := backfillPairs(ctx, conn.Conn())
	if err != nil {
		f.t.Fatalf("err select backfill pairs: %v", err)
	}

	out := []string{}
	for _, p := range pairs {
		out = append(out, p.post.ID+" "+p.mention.Entity)
	}

	return sorted(out)
}

func TestBackfillEventsSelectsJoinable(t *testing.T) {
	f := eventDB(t)
	execAll(t, f.db, `INSERT INTO entities (key, name, kind, status, enabled) VALUES ('ericsson', 'Ericsson', 'company', 'active', false)`)
	untrusted := f.source(false)

	f.one(f.join(f.at(0), true, volvoAcquisition))

	trusted := f.at(50)
	f.mention(trusted, "volvo_cars", "acquisition", new(80))

	nearEvent := f.postFrom(untrusted, new(day(7)), day(7))
	f.mention(nearEvent, "volvo_cars", "acquisition", nil)

	nearTrusted := f.postFrom(untrusted, new(day(57)), day(57))
	f.mention(nearTrusted, "volvo_cars", "acquisition", new(80))

	// Replayed before the trusted post opens its event.
	beforeTrusted := f.postFrom(untrusted, new(day(45)), day(45))
	f.mention(beforeTrusted, "volvo_cars", "acquisition", new(80))

	alone := f.postFrom(untrusted, new(day(-20)), day(-20))
	f.mention(alone, "volvo_cars", "acquisition", new(80))

	irrelevant := f.at(50)
	f.mention(irrelevant, "volvo_cars", "acquisition", new(domain.RelevantThreshold-1))

	disabled := f.at(50)
	f.mention(disabled, "ericsson", "acquisition", new(80))

	want := sorted([]string{trusted.ID + " volvo_cars", nearEvent.ID + " volvo_cars", nearTrusted.ID + " volvo_cars"})
	if got := f.backfillPairs(); !slices.Equal(got, want) {
		t.Errorf("pairs %v, want %v", got, want)
	}

	if n := f.backfill(); n != 3 {
		t.Errorf("memberships %d, want 3", n)
	}
}
