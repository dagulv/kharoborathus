package discovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/jackc/pgx/v5"
)

type fakeStore struct {
	item       SearchItem
	unfinished []string
	listed     int
	pending    int
	used       int
	depthUsed  int
	rejected   []string
	saved      [][]SearchResult
	kept       [][]int
	urls       [][]string
	savedCtx   error
}

func (s *fakeStore) GetQuery(context.Context, string) (SearchItem, error) { return s.item, nil }

func (s *fakeStore) ListUnfinished(_ context.Context, _, limit int) ([]string, error) {
	s.listed = limit
	return s.unfinished, nil
}

func (s *fakeStore) PendingResults(context.Context, int) (int, error) { return s.pending, nil }

func (s *fakeStore) SearchesLastDay(context.Context) (int, error) { return s.used, nil }

func (s *fakeStore) DepthSearchesLastDay(context.Context) (int, error) { return s.depthUsed, nil }

func (s *fakeStore) MarkRejected(_ context.Context, id string) error {
	s.rejected = append(s.rejected, id)
	return nil
}

func (s *fakeStore) SaveResults(ctx context.Context, _ string, results []SearchResult) error {
	s.savedCtx = ctx.Err()
	s.saved = append(s.saved, results)
	return nil
}

func (s *fakeStore) SaveKept(_ context.Context, _ SearchItem, kept []int, urls []string) ([]string, error) {
	s.kept = append(s.kept, kept)
	s.urls = append(s.urls, urls)
	return urls, nil
}

func (s *fakeStore) writes() int { return len(s.rejected) + len(s.saved) + len(s.kept) }

type fakeSearcher struct {
	results []SearchResult
	err     error
	calls   int
	queries []Query
	cancel  context.CancelFunc
}

func (f *fakeSearcher) Search(_ context.Context, _ *slog.Logger, q Query) ([]SearchResult, error) {
	f.calls++
	f.queries = append(f.queries, q)

	if f.cancel != nil {
		f.cancel()
	}

	return f.results, f.err
}

func testItem() SearchItem {
	return SearchItem{ID: "q", Entity: "volvo_cars", Action: "acquisition", Query: "Volvo Cars köper Northvolt", Lang: "sv", BaseURL: "https://own.example", FromPostID: "p"}
}

func runSearch(ctx context.Context, s *fakeStore, se *fakeSearcher, c *fakeClassifier) error {
	l := slog.New(slog.DiscardHandler)
	return searchQuery(ctx, s, "q", se, NewResultFilter(c), l, l)
}

func TestSearchSkipsDone(t *testing.T) {
	now := time.Now()
	s := &fakeStore{item: testItem()}
	s.item.SearchedAt = &now
	s.item.Done = true
	se := &fakeSearcher{}

	if err := runSearch(context.Background(), s, se, &fakeClassifier{}); err != nil || se.calls != 0 || s.writes() != 0 {
		t.Errorf("err %v, calls %d, writes %d", err, se.calls, s.writes())
	}
}

func TestSearchPendingCap(t *testing.T) {
	s := &fakeStore{item: testItem(), pending: 200}
	se := &fakeSearcher{}

	if err := runSearch(context.Background(), s, se, &fakeClassifier{}); err != nil || se.calls != 0 || s.writes() != 0 {
		t.Errorf("err %v, calls %d, writes %d", err, se.calls, s.writes())
	}
}

func TestSearchBudget(t *testing.T) {
	s := &fakeStore{item: testItem(), used: 322}
	se := &fakeSearcher{}

	if err := runSearch(context.Background(), s, se, &fakeClassifier{}); err != nil || se.calls != 0 || s.writes() != 0 {
		t.Errorf("err %v, calls %d, writes %d", err, se.calls, s.writes())
	}
}

func TestSearchRejected(t *testing.T) {
	s := &fakeStore{item: testItem()}

	if err := runSearch(context.Background(), s, &fakeSearcher{err: errSearchRejected}, &fakeClassifier{}); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(s.rejected, []string{"q"}) || len(s.saved) != 0 || len(s.kept) != 0 {
		t.Errorf("rejected %v, saved %d, kept %d", s.rejected, len(s.saved), len(s.kept))
	}
}

func TestSearchUnavailable(t *testing.T) {
	for _, err := range []error{port.ErrUnavailable, errors.New("brave status 401")} {
		s := &fakeStore{item: testItem()}

		if got := runSearch(context.Background(), s, &fakeSearcher{err: err}, &fakeClassifier{}); got == nil || s.writes() != 0 {
			t.Errorf("%v: err %v, writes %d", err, got, s.writes())
		}
	}
}

func TestSearchUnreadable(t *testing.T) {
	s := &fakeStore{item: testItem()}

	if err := runSearch(context.Background(), s, &fakeSearcher{err: errSearchUnreadable}, &fakeClassifier{}); err == nil || s.writes() != 0 {
		t.Errorf("err %v, writes %d", err, s.writes())
	}
}

func TestSearchFiltered(t *testing.T) {
	s := &fakeStore{item: testItem()}
	c := keepNorthvolt()

	if err := runSearch(context.Background(), s, &fakeSearcher{results: searchResults}, c); err != nil {
		t.Fatal(err)
	}

	if len(s.saved) != 1 || len(s.saved[0]) != 3 {
		t.Fatalf("saved %v", s.saved)
	}

	if len(s.kept) != 1 || !slices.Equal(s.kept[0], []int{0, 2}) || !slices.Equal(s.urls[0], []string{"https://a.example/1", "https://c.example/3"}) {
		t.Errorf("kept %v, urls %v", s.kept, s.urls)
	}

	if c.states[0]["entity"] != "volvo cars" {
		t.Errorf("state %v", c.states[0])
	}
}

func TestSearchFiltersSaved(t *testing.T) {
	now := time.Now()
	s := &fakeStore{item: testItem()}
	s.item.SearchedAt = &now
	s.item.Results = searchResults
	se := &fakeSearcher{}

	if err := runSearch(context.Background(), s, se, &fakeClassifier{scores: map[string]float64{"Volvo-aktien": 1}}); err != nil {
		t.Fatal(err)
	}

	if se.calls != 0 || len(s.saved) != 0 || len(s.kept) != 1 || !slices.Equal(s.urls[0], []string{"https://b.example/2"}) {
		t.Errorf("calls %d, saved %d, kept %v, urls %v", se.calls, len(s.saved), s.kept, s.urls)
	}
}

func TestSearchFilterError(t *testing.T) {
	s := &fakeStore{item: testItem()}

	if err := runSearch(context.Background(), s, &fakeSearcher{results: searchResults}, &fakeClassifier{err: port.ErrUnavailable}); err == nil {
		t.Error("no error")
	}

	if len(s.saved) != 1 || len(s.kept) != 0 {
		t.Errorf("saved %d, kept %d", len(s.saved), len(s.kept))
	}
}

func TestSearchNoResults(t *testing.T) {
	s := &fakeStore{item: testItem()}
	c := &fakeClassifier{}

	if err := runSearch(context.Background(), s, &fakeSearcher{}, c); err != nil {
		t.Fatal(err)
	}

	if len(s.saved) != 1 || len(s.saved[0]) != 0 || len(s.kept) != 1 || s.kept[0] == nil || len(s.kept[0]) != 0 || c.calls() != 0 {
		t.Errorf("saved %v, kept %v, calls %d", s.saved, s.kept, c.calls())
	}
}

func TestSearchSavesOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &fakeStore{item: testItem()}

	runSearch(ctx, s, &fakeSearcher{results: searchResults, cancel: cancel}, &fakeClassifier{})

	if len(s.saved) != 1 || s.savedCtx != nil {
		t.Errorf("saved %d, ctx err %v", len(s.saved), s.savedCtx)
	}
}

func TestStoreSearch(t *testing.T) {
	db := discoverDB(t)
	early := seedPost(t, db, seed{Trusted: true, Content: volvoArticle, Lang: "sv", Age: time.Hour})
	ids := discover(t, db, early, []domain.LinkedEntity{volvoLinked}, volvoTakeover)
	late := seedPost(t, db, seed{Trusted: true, Content: volvoArticle, Lang: "en"})
	discover(t, db, late, []domain.LinkedEntity{volvoLinked}, volvoTakeover)

	ctx := context.Background()
	s := NewStore(db)

	item, err := s.GetQuery(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}

	if item.Lang != "sv" || item.FromPostID != early.ID || item.BaseURL != "https://own.example" || item.Entity != "volvo_cars" || item.SearchedAt != nil {
		t.Errorf("item %+v", item)
	}

	if unfinished, err := s.ListUnfinished(ctx, dedupeWindow, 10); err != nil || !slices.Equal(unfinished, ids[:1]) {
		t.Errorf("unfinished before search %v, %v", unfinished, err)
	}

	if err := s.SaveResults(ctx, item.ID, searchResults); err != nil {
		t.Fatal(err)
	}

	saved, err := s.GetQuery(ctx, item.ID)
	if err != nil || saved.Done || len(saved.Results) != 3 || saved.Results[2].URL != "https://c.example/3" || saved.Results[2].PageAge == "" {
		t.Errorf("saved %+v, %v", saved, err)
	}

	if unfinished, err := s.ListUnfinished(ctx, dedupeWindow, 10); err != nil || !slices.Equal(unfinished, ids[:1]) {
		t.Errorf("unfinished before filter %v, %v", unfinished, err)
	}

	if n, err := s.SearchesLastDay(ctx); err != nil || n != 1 {
		t.Errorf("searches %d, %v", n, err)
	}

	if linkIDs, err := s.SaveKept(ctx, item, []int{0}, []string{"https://a.example/1"}); err != nil || len(linkIDs) != 1 {
		t.Fatalf("link ids %v, %v", linkIDs, err)
	}

	// The kept result and the posts' outbound link.
	if n, err := s.PendingResults(ctx, dedupeWindow); err != nil || n != 2 {
		t.Errorf("pending %d, %v", n, err)
	}

	if filtered, err := s.GetQuery(ctx, item.ID); err != nil || !filtered.Done {
		t.Errorf("filtered %+v, %v", filtered, err)
	}

	if unfinished, err := s.ListUnfinished(ctx, dedupeWindow, 10); err != nil || len(unfinished) != 0 {
		t.Errorf("unfinished after filter %v, %v", unfinished, err)
	}

	if n := count(t, db, `SELECT count(*) FROM discovery_search_queries WHERE id = $1 AND result->'kept' = '[0]' AND result->'results'->0->>'url' = 'https://a.example/1'`, item.ID); n != 1 {
		t.Errorf("stored result rows %d", n)
	}

	var fresh string
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
		fresh, _, err = insertQuery(ctx, tx, "saab", "acquisition", "Saab köper Kockums")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.MarkRejected(ctx, fresh); err != nil {
		t.Fatal(err)
	}

	if n := count(t, db, `SELECT count(*) FROM discovery_search_queries WHERE id = $1 AND searched_at IS NOT NULL AND result IS NULL`, fresh); n != 1 {
		t.Errorf("rejected rows %d", n)
	}

	if n, err := s.SearchesLastDay(ctx); err != nil || n != 1 {
		t.Errorf("searches after reject %d, %v", n, err)
	}

	if n, err := s.DepthSearchesLastDay(ctx); err != nil || n != 0 {
		t.Errorf("depth searches before %d, %v", n, err)
	}

	exec(t, db, `INSERT INTO discovery_search_queries (normalized_entity, action, query, searched_at, result) VALUES
		('volvo_cars', 'depth', 'Volvo Cars', now(), '{"results": []}'),
		('saab', 'depth', 'Saab', now(), NULL),
		('scania', 'depth', 'Scania', now() - interval '2 days', '{"results": []}'),
		('man', 'depth', 'MAN', NULL, NULL)`)

	if n, err := s.DepthSearchesLastDay(ctx); err != nil || n != 1 {
		t.Errorf("depth searches %d, %v", n, err)
	}
}

func TestListUnfinishedPriority(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	exec(t, db, `INSERT INTO entities (key, name, kind, focus) VALUES
		('focused', 'F', 'company', true),
		('strong', 'S', 'company', false),
		('weak', 'W', 'company', false)`)
	exec(t, db, `INSERT INTO entities (key, name, kind, focus, enabled) VALUES ('disabled', 'D', 'company', true, false)`)

	// Inserted out of the wanted order, so created_at alone cannot satisfy the test.
	queries := []struct {
		name, entity, action string
		posts                int
		paid                 bool
	}{
		{"weak", "weak", "acquisition", 1, false},
		{"depth", "focused", "depth", 0, false},
		{"strong", "strong", "acquisition", 5, false},
		{"paid", "paid", "acquisition", 0, true},
		{"unknown", "unknown", "acquisition", 0, false},
		{"focused", "focused", "acquisition", 0, false},
		{"disabled", "disabled", "acquisition", 0, false},
		{"disabled depth", "disabled", "depth", 0, false},
	}

	ids := map[string]string{}
	for _, q := range queries {
		post := seedPost(t, db, seed{Trusted: true})
		for range q.posts {
			linked := seedPost(t, db, seed{Trusted: true})
			exec(t, db, `INSERT INTO post_entities (post_id, entity) VALUES ($1, $2)`, linked.ID, q.entity)
		}

		searchedAt := "NULL"
		if q.paid {
			searchedAt = "now()"
		}

		var id string
		if err := db.QueryRow(ctx, `
			INSERT INTO discovery_search_queries (normalized_entity, action, query, searched_at, result)
			VALUES ($1, $2, $3, `+searchedAt+`, CASE WHEN $4 THEN '{"results": []}'::jsonb END)
			RETURNING id
			`, q.entity, q.action, fmt.Sprintf("%s %s", q.entity, q.action), q.paid).Scan(&id); err != nil {
			t.Fatal(err)
		}

		exec(t, db, `INSERT INTO discovery_search_query_posts (query_id, post_id) VALUES ($1, $2)`, id, post.ID)
		ids[q.name] = id
	}

	store := NewStore(db)
	got, err := store.ListUnfinished(ctx, dedupeWindow, 10)
	if err != nil {
		t.Fatal(err)
	}

	var want []string
	for _, name := range []string{"paid", "focused", "strong", "weak", "unknown", "depth"} {
		want = append(want, ids[name])
	}

	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCatchUpOrderRelevant(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	exec(t, db, `INSERT INTO entities (key, name, kind) VALUES ('relevant', 'R', 'company'), ('noisy', 'N', 'company')`)

	// The noisy query is created last, so the created_at tiebreak alone would rank it first.
	links := []struct {
		entity    string
		relevance int
		n         int
	}{
		{"relevant", 80, 1},
		{"noisy", 10, 2},
	}

	ids := map[string]string{}
	for _, l := range links {
		post := seedPost(t, db, seed{Trusted: true})

		for range l.n {
			linked := seedPost(t, db, seed{Trusted: true})
			exec(t, db, `INSERT INTO post_entities (post_id, entity, relevance) VALUES ($1, $2, $3)`, linked.ID, l.entity, l.relevance)
		}

		var id string
		if err := db.QueryRow(ctx, `
			INSERT INTO discovery_search_queries (normalized_entity, action, query) VALUES ($1, 'acquisition', $2) RETURNING id
			`, l.entity, l.entity+" acquisition").Scan(&id); err != nil {
			t.Fatal(err)
		}

		exec(t, db, `INSERT INTO discovery_search_query_posts (query_id, post_id) VALUES ($1, $2)`, id, post.ID)
		ids[l.entity] = id
	}

	store := NewStore(db)
	got, err := store.ListUnfinished(ctx, dedupeWindow, 10)
	if want := []string{ids["relevant"], ids["noisy"]}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v, want the entity with one link at 80 before the one with two links at 10: %v", got, err, want)
	}
}

func TestSearchHeldBackLogged(t *testing.T) {
	cases := map[string]*fakeStore{
		"pending results": {item: testItem(), pending: 200},
		"daily budget":    {item: testItem(), used: 322},
	}

	for reason, s := range cases {
		var buf bytes.Buffer
		l := slog.New(slog.NewTextHandler(&buf, nil))

		if err := searchQuery(context.Background(), s, "q", &fakeSearcher{}, NewResultFilter(&fakeClassifier{}), l, l); err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(buf.String(), "search held back") || !strings.Contains(buf.String(), reason) {
			t.Errorf("%s: log %q", reason, buf.String())
		}
	}
}

func depthItem() SearchItem {
	i := testItem()
	i.Action = DepthAction
	i.Query = "Volvo Cars"

	return i
}

func TestSearchDepthFreshness(t *testing.T) {
	cases := map[string]struct {
		item SearchItem
		want string
	}{
		"depth": {depthItem(), "pm"},
		"event": {testItem(), ""},
	}

	for name, c := range cases {
		se := &fakeSearcher{}

		if err := runSearch(context.Background(), &fakeStore{item: c.item}, se, &fakeClassifier{}); err != nil {
			t.Fatal(err)
		}

		if len(se.queries) != 1 || se.queries[0].Freshness != c.want {
			t.Errorf("%s: queries %+v", name, se.queries)
		}
	}
}

func TestSearchDepthBudget(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, nil))
	s := &fakeStore{item: depthItem(), depthUsed: 50}
	se := &fakeSearcher{}

	if err := searchQuery(context.Background(), s, "q", se, NewResultFilter(&fakeClassifier{}), l, l); err != nil || se.calls != 0 || s.writes() != 0 {
		t.Errorf("err %v, calls %d, writes %d", err, se.calls, s.writes())
	}

	if !strings.Contains(buf.String(), "daily depth budget") {
		t.Errorf("log %q", buf.String())
	}

	s = &fakeStore{item: testItem(), depthUsed: 50}
	se = &fakeSearcher{}

	if err := runSearch(context.Background(), s, se, &fakeClassifier{}); err != nil || se.calls != 1 {
		t.Errorf("event: err %v, calls %d", err, se.calls)
	}
}

func TestSearchSkipsDisabledEntity(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	exec(t, db, `INSERT INTO entities (key, name, kind, enabled) VALUES ('disabled', 'D', 'company', false)`)

	post := seedPost(t, db, seed{Trusted: true})

	var id string
	if err := db.QueryRow(ctx, `
		INSERT INTO discovery_search_queries (normalized_entity, action, query) VALUES ('disabled', 'acquisition', 'D köper X')
		RETURNING id
		`).Scan(&id); err != nil {
		t.Fatal(err)
	}

	exec(t, db, `INSERT INTO discovery_search_query_posts (query_id, post_id) VALUES ($1, $2)`, id, post.ID)

	s := NewStore(db)
	se := &fakeSearcher{results: searchResults}
	l := slog.New(slog.DiscardHandler)

	if err := searchQuery(ctx, &s, id, se, NewResultFilter(&fakeClassifier{}), l, l); err != nil || se.calls != 0 {
		t.Errorf("err %v, calls %d", err, se.calls)
	}

	if n := count(t, db, `SELECT count(*) FROM discovery_search_queries WHERE id = $1 AND searched_at IS NULL`, id); n != 1 {
		t.Errorf("disabled query was marked searched")
	}
}

func TestSearchWorkerResumesPaidResults(t *testing.T) {
	db := discoverDB(t)
	p := seedPost(t, db, seed{Trusted: true, Content: volvoArticle, Lang: "sv"})
	ids := discover(t, db, p, []domain.LinkedEntity{volvoLinked}, volvoTakeover)
	ctx := context.Background()
	s := NewStore(db)
	se := &fakeSearcher{results: searchResults}
	l := slog.New(slog.DiscardHandler)
	work := func() (bool, error) { return s.nextSearch(ctx, se, NewResultFilter(keepNorthvolt()), l, l) }
	if _, err := db.Exclusive(ctx, "search", func() (bool, error) {
		ok, err := work()
		if ok || err != nil {
			t.Errorf("concurrent budget check %v %v", ok, err)
		}
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.nextSearch(ctx, se, NewResultFilter(&fakeClassifier{err: port.ErrUnavailable}), l, l); !ok || err == nil {
		t.Fatal(ok, err)
	}
	if ok, err := work(); ok || err != nil {
		t.Fatal("retried too soon", ok, err)
	}
	exec(t, db, `UPDATE discovery_search_queries SET next_attempt_at=now()`)
	if ok, err := work(); !ok || err != nil {
		t.Fatal("retry", ok, err)
	}
	if n := count(t, db, `SELECT count(*) FROM discovery_posts WHERE discovery_search_query_id=$1`, ids[0]); n != 2 || se.calls != 1 {
		t.Fatalf("links %d searches %d", n, se.calls)
	}
}
func (*fakeStore) ReserveResearch(context.Context, string) error { return nil }

func TestResearchReservation(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	s := NewStore(db)
	exec(t, db, "INSERT INTO discovery_search_queries(normalized_entity,action,query) VALUES('qbim','depth','orphan')")
	a := Approval{Company: "qbim", Lang: "sv", Instrument: 2592, Query: "QBIM AB Q-Sales"}
	id, err := s.QueueResearch(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ReserveResearch(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err = s.ReserveResearch(ctx, id); err == nil {
		t.Error("redispatched unknown request")
	}
	if ready, err := s.ListUnfinished(ctx, 7, 5); err != nil || len(ready) > 0 {
		t.Fatal(ready, err)
	}
	if err = s.SaveResults(ctx, id, searchResults); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = s.ReserveResearch(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if ready, err := s.ListUnfinished(ctx, 7, 5); err != nil || len(ready) > 0 {
		t.Fatal(ready, err)
	}
	exec(t, db, "INSERT INTO entities(key,name,kind) VALUES('qbim','Test','person')")
	if _, err = s.QueueResearch(ctx, a); err == nil {
		t.Fatal("person allowed")
	}
}
