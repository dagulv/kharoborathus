package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/config"
	"github.com/dagulv/kharoborathus/internal/lib/database"
)

const qbimOrigin = "https://mfn.se/beq/a/qbim"

type fakePages struct {
	page []byte
	// Address after redirects. Empty means no redirect.
	final string
	err   error
	urls  []string
}

func (f *fakePages) Page(_ context.Context, _ *slog.Logger, url string) ([]byte, string, error) {
	f.urls = append(f.urls, url)
	if f.err != nil {
		return nil, "", f.err
	}

	final := url
	if f.final != "" {
		final = f.final
	}

	return f.page, final, nil
}

func releaseItem(date, href, title string) string {
	return fmt.Sprintf(`<div class="short-item compressible"><span class="compressed-date">%s</span>
<a class="title-link item-link" href="%s">%s</a></div>
`, date, href, title)
}

func releasePage(items ...string) []byte {
	return []byte("<html><body>" + strings.Join(items, "") + "</body></html>")
}

// n releases, one a day going back from yesterday, newest first.
func recentReleases(n int) []byte {
	return releasePage(recentItems(n)...)
}

func recentItems(n int) []string {
	items := make([]string, n)
	for i := range items {
		date := time.Now().UTC().AddDate(0, 0, -i-1).Format(time.DateOnly)
		items[i] = releaseItem(date, fmt.Sprintf("/beq/a/qbim/r-%02d", i), "Release")
	}

	return items
}

// limitedPages serves only the first "limit" items, as the list site does.
type limitedPages []string

func (p limitedPages) Page(_ context.Context, _ *slog.Logger, address string) ([]byte, string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, "", err
	}

	n, err := strconv.Atoi(u.Query().Get("limit"))
	if err != nil {
		return nil, "", err
	}

	return releasePage(p[:min(n, len(p))]...), address, nil
}

type release struct{ URL, Title, Date string }

func asReleases(results []SearchResult) []release {
	var out []release
	for _, r := range results {
		out = append(out, release{r.URL, r.Title, r.PageAge})
	}

	return out
}

func TestReleases(t *testing.T) {
	page := releasePage(
		releaseItem("2026-07-07", qbimOrigin+"/utfall", "Utfall i företrädesemissionen"),
		releaseItem("2026-11-10", "/beq/a/qbim/riktad-nyemission-1", "\n\t\tRiktad nyemission &amp; teckning\n\t"),
		releaseItem("2024-01-02", "/beq/a/qbim/gammal", "Gammal"),
		releaseItem("2026-11-09", "/beq/a/other/annan", "Annat bolag"),
		releaseItem("2026-11-08", "/beq/a/qbimx/prefix", "Liknande adress"),
		releaseItem("2026-11-07", "/beq/a/qbim/../other/x", "Utbrytning"),
		releaseItem("2026-11-06", "https://evil.example/beq/a/qbim/x", "Annan värd"),
		releaseItem("2026-11-05", "//evil.example/beq/a/qbim/x", "Annan värd utan schema"),
		releaseItem("2026-11-10", "/beq/a/qbim/riktad-nyemission-1", "Riktad nyemission &amp; teckning"),
		`<div class="short-item"><a class="title-link item-link" href="/beq/a/qbim/utan-datum">Utan datum</a></div>`,
		releaseItem("igår", "/beq/a/qbim/fel-datum", "Fel datum"),
		`<div class="short-item"><span class="compressed-date">2026-11-04</span></div>`,
		`<div class="other"><span class="compressed-date">2026-11-03</span><a class="title-link" href="/beq/a/qbim/annat-block">Annat block</a></div>`,
	)

	got := asReleases(releases(page, qbimOrigin, time.Date(2024, 12, 26, 0, 0, 0, 0, time.UTC)))
	want := []release{
		{qbimOrigin + "/riktad-nyemission-1", "Riktad nyemission & teckning", "2026-11-10"},
		{qbimOrigin + "/utfall", "Utfall i företrädesemissionen", "2026-07-07"},
	}

	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReleasesSince(t *testing.T) {
	page := releasePage(
		releaseItem("2024-12-26", "/beq/a/qbim/on", "On"),
		releaseItem("2024-12-25", "/beq/a/qbim/before", "Before"),
	)

	got := asReleases(releases(page, qbimOrigin, time.Date(2024, 12, 26, 0, 0, 0, 0, time.UTC)))
	if want := []release{{qbimOrigin + "/on", "On", "2024-12-26"}}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReleasesSkipsFeeds(t *testing.T) {
	var items []string
	for _, path := range []string{
		"feed.json", "feed.rss", "feed.atom", "feed.xml",
		"limited.rss?limit=10", "queried.json?lang=sv",
		// Kept: only the end of the path counts.
		"om-rss", "xml", "report.xml-standard", "a.json/release", "release?format=.json",
	} {
		items = append(items, releaseItem("2026-11-10", "/beq/a/qbim/"+path, "Release"))
	}

	var got []string
	for _, r := range releases(releasePage(items...), qbimOrigin, time.Time{}) {
		got = append(got, strings.TrimPrefix(r.URL, qbimOrigin+"/"))
	}

	if want := []string{"om-rss", "xml", "report.xml-standard", "a.json/release", "release?format=.json"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReleasesEmpty(t *testing.T) {
	for name, page := range map[string][]byte{"no bytes": nil, "no items": releasePage(), "not html": []byte("\x00{[<")} {
		if got := releases(page, qbimOrigin, time.Time{}); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestReleaseList(t *testing.T) {
	for query, want := range map[string]bool{
		qbimOrigin:                 true,
		"QBIM nyemission":          false,
		"http://mfn.se/beq/a/qbim": false,
		"QBIM " + qbimOrigin:       false,
		"":                         false,
	} {
		if got := ReleaseList(query); got != want {
			t.Errorf("%q: %v, want %v", query, got, want)
		}
	}
}

func listItem() SearchItem {
	return SearchItem{Research: true, ID: "q", Entity: "qbim", Action: DepthAction, Query: qbimOrigin, Lang: "sv"}
}

func collect(t *testing.T, s *fakeStore, pages *fakePages) (*fakeSearcher, *fakeClassifier, error) {
	t.Helper()

	se, c := &fakeSearcher{}, &fakeClassifier{}
	l := slog.New(slog.DiscardHandler)
	err := searchQuery(t.Context(), s, "q", se, pages, NewResultFilter(c), l, l)

	return se, c, err
}

// The 60 newest of recentReleases are kept, in order.
func assertKept60(t *testing.T, s *fakeStore) {
	t.Helper()

	want := make([]int, 60)
	urls := make([]string, 60)
	for i := range want {
		want[i] = i
		urls[i] = fmt.Sprintf("%s/r-%02d", qbimOrigin, i)
	}

	if len(s.kept) != 1 || !slices.Equal(s.kept[0], want) || !slices.Equal(s.urls[0], urls) {
		t.Errorf("kept %v, urls %v", s.kept, s.urls)
	}
}

func TestSearchReleaseList(t *testing.T) {
	s := &fakeStore{item: listItem(), registered: true}
	pages := &fakePages{page: recentReleases(100)}

	se, c, err := collect(t, s, pages)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{qbimOrigin + "?limit=100"}; !slices.Equal(pages.urls, want) {
		t.Errorf("requested %v, want %v", pages.urls, want)
	}

	if se.calls != 0 || c.calls() != 0 || s.reserved != 0 || len(s.rejected) != 0 {
		t.Errorf("searches %d, classifier %d, reserved %d, rejected %v", se.calls, c.calls(), s.reserved, s.rejected)
	}

	if len(s.saved) != 1 || len(s.saved[0]) != 100 {
		t.Fatalf("saved %v", s.saved)
	}

	assertKept60(t, s)
}

// Dropped items must not hide that there are more releases than are kept.
func TestSearchReleaseListDroppedItems(t *testing.T) {
	recent := recentItems(70)
	date := time.Now().UTC().Format(time.DateOnly)
	items := append([]string{
		recent[0],
		releaseItem("igår", "/beq/a/qbim/undated", "Undated"),
		releaseItem(date, "/beq/a/other/release", "Other issuer"),
		releaseItem(date, "/beq/a/qbim/feed.rss", "Feed"),
	}, recent...)

	s := &fakeStore{item: listItem(), registered: true}
	l := slog.New(slog.DiscardHandler)

	if err := searchQuery(t.Context(), s, "q", &fakeSearcher{}, limitedPages(items), NewResultFilter(&fakeClassifier{}), l, l); err != nil {
		t.Fatal(err)
	}

	if len(s.saved) != 1 || len(s.saved[0]) != 70 {
		t.Fatalf("saved %v, want all 70 releases", s.saved)
	}

	assertKept60(t, s)
}

func TestSearchReleaseListWindow(t *testing.T) {
	now := time.Now().UTC()
	s := &fakeStore{item: listItem(), registered: true}
	pages := &fakePages{page: releasePage(
		releaseItem(now.AddDate(0, -23, 0).Format(time.DateOnly), "/beq/a/qbim/inside", "Inside"),
		releaseItem(now.AddDate(0, -25, 0).Format(time.DateOnly), "/beq/a/qbim/outside", "Outside"),
	)}

	if _, _, err := collect(t, s, pages); err != nil {
		t.Fatal(err)
	}

	if len(s.urls) != 1 || !slices.Equal(s.urls[0], []string{qbimOrigin + "/inside"}) {
		t.Errorf("urls %v", s.urls)
	}
}

func TestSearchReleaseListRedirectDropsQuery(t *testing.T) {
	s := &fakeStore{item: listItem(), registered: true}

	if _, _, err := collect(t, s, &fakePages{page: recentReleases(2), final: qbimOrigin}); err != nil {
		t.Fatal(err)
	}

	if len(s.rejected) != 0 || len(s.urls) != 1 || len(s.urls[0]) != 2 {
		t.Errorf("rejected %v, urls %v", s.rejected, s.urls)
	}
}

// Lists cost no search, so only the pending cap holds them back.
func TestSearchReleaseListLimits(t *testing.T) {
	s := &fakeStore{item: listItem(), registered: true, pending: 200}
	pages := &fakePages{page: recentReleases(2)}

	if _, _, err := collect(t, s, pages); err != nil || len(pages.urls) != 0 || s.writes() != 0 {
		t.Errorf("pending cap: err %v, requested %v, writes %d", err, pages.urls, s.writes())
	}

	s = &fakeStore{item: listItem(), registered: true, pending: 199, used: 322, depthUsed: 50}

	if _, _, err := collect(t, s, pages); err != nil || len(s.saved) != 1 || len(s.kept) != 1 {
		t.Errorf("search budgets: err %v, saved %d, kept %d", err, len(s.saved), len(s.kept))
	}
}

func TestSearchReleaseListRejected(t *testing.T) {
	old := releasePage(releaseItem("2020-01-02", "/beq/a/qbim/old", "Old"))
	feeds := releasePage(releaseItem(time.Now().UTC().Format(time.DateOnly), "/beq/a/qbim/feed.atom", "Feed"))

	cases := map[string]struct {
		unregistered bool
		pages        fakePages
		requests     int
	}{
		"origin not registered": {true, fakePages{page: recentReleases(2)}, 0},
		"fetch error":           {false, fakePages{err: errors.New("status 503")}, 1},
		"moved to another path": {false, fakePages{page: recentReleases(2), final: "https://mfn.se/beq/a/other?limit=100"}, 1},
		"moved below origin":    {false, fakePages{page: recentReleases(2), final: qbimOrigin + "/r-00"}, 1},
		"moved to another host": {false, fakePages{page: recentReleases(2), final: "https://evil.example/beq/a/qbim?limit=100"}, 1},
		"moved to http":         {false, fakePages{page: recentReleases(2), final: "http://mfn.se/beq/a/qbim?limit=100"}, 1},
		"no releases":           {false, fakePages{page: releasePage()}, 1},
		"only old releases":     {false, fakePages{page: old}, 1},
		"only feed links":       {false, fakePages{page: feeds}, 1},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := &fakeStore{item: listItem(), registered: !c.unregistered}

			se, cl, _ := collect(t, s, &c.pages)

			if !slices.Equal(s.rejected, []string{"q"}) || len(s.saved) != 0 || len(s.kept) != 0 {
				t.Errorf("rejected %v, saved %v, kept %v", s.rejected, s.saved, s.kept)
			}

			if len(c.pages.urls) != c.requests || se.calls != 0 || cl.calls() != 0 {
				t.Errorf("requested %v, searches %d, classifier %d", c.pages.urls, se.calls, cl.calls())
			}
		})
	}
}

// A database failure must not reject the job for good.
func TestSearchReleaseListOriginError(t *testing.T) {
	down := errors.New("db down")
	s := &fakeStore{item: listItem(), originErr: down}
	pages := &fakePages{page: recentReleases(2)}

	if _, _, err := collect(t, s, pages); !errors.Is(err, down) || len(pages.urls) != 0 || s.writes() != 0 {
		t.Errorf("err %v, requested %v, writes %d", err, pages.urls, s.writes())
	}
}

func TestSearchReleaseListResumes(t *testing.T) {
	now := time.Now()
	s := &fakeStore{item: listItem(), registered: true}
	s.item.SearchedAt = &now
	for i := range 61 {
		s.item.Results = append(s.item.Results, SearchResult{URL: fmt.Sprintf("%s/r-%02d", qbimOrigin, i), Title: "Release"})
	}
	pages := &fakePages{}

	se, c, err := collect(t, s, pages)
	if err != nil {
		t.Fatal(err)
	}

	if len(pages.urls) != 0 || se.calls != 0 || c.calls() != 0 || s.reserved != 0 || len(s.saved) != 0 || len(s.rejected) != 0 {
		t.Errorf("requested %v, searches %d, classifier %d, reserved %d, saved %d, rejected %v",
			pages.urls, se.calls, c.calls(), s.reserved, len(s.saved), s.rejected)
	}

	assertKept60(t, s)
}

// Only approved research jobs may fetch a page.
func TestSearchAddressOutsideResearch(t *testing.T) {
	s := &fakeStore{item: testItem(), registered: true}
	s.item.Query = qbimOrigin
	se := &fakeSearcher{}

	if err := runSearch(t.Context(), s, se, &fakeClassifier{}); err != nil || se.calls != 1 {
		t.Errorf("err %v, searches %d", err, se.calls)
	}
}

func releaseRegistry(t *testing.T, db *database.Database) {
	t.Helper()

	exec(t, db, `INSERT INTO research_registry(digest,snapshot,expires_at) VALUES('fixture',
 '{"Observed":"2026-12-01T00:00:00Z","MaxAgeDays":30,"Issuers":[
 {"company":"qbim","name":"QBIM AB","ticker":"QBIM","instrument":2592,"Origins":["https://mfn.se/beq/a/qbim"]},
 {"company":"other","name":"Other AB","ticker":"OTHR","instrument":1,"Origins":["https://mfn.se/beq/a/other"]}]}',
 now()+interval '1 day')`)
}

func queueResearch(t *testing.T, s Store, a Approval) string {
	t.Helper()

	id, err := s.QueueResearch(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}

	return id
}

func qbimApproval(query string) Approval {
	return Approval{Company: "qbim", Lang: "sv", Instrument: 2592, Query: query}
}

func getQuery(t *testing.T, s Store, id string) SearchItem {
	t.Helper()

	item, err := s.GetQuery(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}

	return item
}

func TestQueueReleaseList(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	s := NewStore(db)
	a := qbimApproval(qbimOrigin)

	key := func(id string) (k string) {
		t.Helper()
		if err := db.QueryRow(ctx, `SELECT research_key FROM discovery_search_queries WHERE id=$1`, id).Scan(&k); err != nil {
			t.Fatal(err)
		}
		return k
	}

	first := queueResearch(t, s, a)
	if again := queueResearch(t, s, a); again != first {
		t.Fatalf("same day %s, %s", first, again)
	}

	now := time.Now().UTC()
	if want := domain.CaseHash(a) + ":" + now.Format(time.DateOnly); key(first) != want {
		t.Errorf("key %q, want %q", key(first), want)
	}

	exec(t, db, `UPDATE discovery_search_queries SET research_key=$2 WHERE id=$1`,
		first, domain.CaseHash(a)+":"+now.AddDate(0, 0, -1).Format(time.DateOnly))

	next := queueResearch(t, s, a)
	if next == first {
		t.Fatal("no new job the next day")
	}

	if err := s.MarkRejected(ctx, next); err != nil {
		t.Fatal(err)
	}

	if again := queueResearch(t, s, a); again != next {
		t.Fatalf("rejected list got a new id %s, %s", next, again)
	}

	if item := getQuery(t, s, next); item.SearchedAt != nil || item.Done {
		t.Errorf("rejected list not searchable %+v", item)
	}

	if ready, err := s.ListUnfinished(ctx, dedupeWindow, 10, false); err != nil || !slices.Contains(ready, next) {
		t.Errorf("ready %v, %v", ready, err)
	}

	if err := s.SaveResults(ctx, next, searchResults); err != nil {
		t.Fatal(err)
	}

	queueResearch(t, s, a)

	if item := getQuery(t, s, next); item.SearchedAt == nil || len(item.Results) != len(searchResults) {
		t.Errorf("collected list was reset %+v", item)
	}

	ordinary := qbimApproval("QBIM AB Q-Sales")
	id := queueResearch(t, s, ordinary)
	if key(id) != domain.CaseHash(ordinary) {
		t.Errorf("ordinary key %q", key(id))
	}

	if err := s.MarkRejected(ctx, id); err != nil {
		t.Fatal(err)
	}

	if again := queueResearch(t, s, ordinary); again != id || getQuery(t, s, id).SearchedAt == nil {
		t.Errorf("rejected search was reopened: %s, %s", id, again)
	}
}

func TestReleaseOrigin(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	s := NewStore(db)

	exact := queueResearch(t, s, qbimApproval(qbimOrigin))

	registered := func(t *testing.T, id string, want bool) {
		t.Helper()
		if got, err := s.ReleaseOrigin(ctx, id); err != nil || got != want {
			t.Errorf("registered %v, %v, want %v", got, err, want)
		}
	}

	t.Run("no registry", func(t *testing.T) { registered(t, exact, false) })

	releaseRegistry(t, db)

	otherCompany := qbimApproval(qbimOrigin)
	otherCompany.Company = "third"

	for name, c := range map[string]struct {
		approval Approval
		want     bool
	}{
		"exact":                  {qbimApproval(qbimOrigin), true},
		"other company's origin": {qbimApproval("https://mfn.se/beq/a/other"), false},
		"longer path":            {qbimApproval(qbimOrigin + "/release"), false},
		"shorter path":           {qbimApproval("https://mfn.se/beq/a"), false},
		"other company name":     {otherCompany, false},
	} {
		t.Run(name, func(t *testing.T) { registered(t, queueResearch(t, s, c.approval), c.want) })
	}

	t.Run("inactive registry", func(t *testing.T) {
		exec(t, db, `UPDATE research_registry SET active=false`)
		registered(t, exact, false)
		exec(t, db, `UPDATE research_registry SET active=true`)
	})

	t.Run("expired registry", func(t *testing.T) {
		exec(t, db, `UPDATE research_registry SET expires_at=now()-interval '1 second'`)
		registered(t, exact, false)
	})
}

func TestSearchWorkerCollectsReleaseList(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	s := NewStore(db)
	releaseRegistry(t, db)

	se, c := &fakeSearcher{}, &fakeClassifier{}
	pages := &fakePages{page: recentReleases(2)}
	l := slog.New(slog.DiscardHandler)

	run := func(id, wantState string) {
		t.Helper()
		if ok, err := s.nextSearch(ctx, se, pages, NewResultFilter(c), l, l); !ok || err != nil {
			t.Fatal(ok, err)
		}
		raw, err := s.ResearchStatus(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var status struct {
			State    string
			Attempts int
		}
		if err := json.Unmarshal(raw, &status); err != nil {
			t.Fatal(err)
		}
		if status.State != wantState || status.Attempts != 0 {
			t.Errorf("status %s, want %s without attempts", raw, wantState)
		}
	}

	id := queueResearch(t, s, qbimApproval(qbimOrigin))
	run(id, "filtered")

	if n := count(t, db, `SELECT count(*) FROM discovery_posts WHERE discovery_search_query_id=$1 AND url LIKE $2`, id, qbimOrigin+"/r-%"); n != 2 {
		t.Errorf("queued links %d", n)
	}

	run(queueResearch(t, s, qbimApproval("https://mfn.se/beq/a/unknown")), "rejected")

	if len(pages.urls) != 1 || se.calls != 0 || c.calls() != 0 {
		t.Errorf("requested %v, searches %d, classifier %d", pages.urls, se.calls, c.calls())
	}
}

// braveStub stands in for the network under a real Brave client.
type braveStub struct{ queries []string }

func (b *braveStub) RoundTrip(r *http.Request) (*http.Response, error) {
	b.queries = append(b.queries, r.URL.Query().Get("q"))

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
}

func realSearcher(t *testing.T, transport http.RoundTripper) Searcher {
	t.Helper()

	se, err := NewBrave(&config.Environment{BraveAPIKey: "test-key"}, transport)
	if err != nil {
		t.Fatal(err)
	}

	return se
}

// queueOrdinary queues an event query, which outranks every research job.
func queueOrdinary(t *testing.T, db *database.Database, entity, query string) (id string) {
	t.Helper()

	post := seedPost(t, db, seed{Trusted: true})
	if err := db.QueryRow(t.Context(), `INSERT INTO discovery_search_queries (normalized_entity, action, query)
		VALUES ($1, 'acquisition', $2) RETURNING id`, entity, query).Scan(&id); err != nil {
		t.Fatal(err)
	}

	exec(t, db, `INSERT INTO discovery_search_query_posts (query_id, post_id) VALUES ($1, $2)`, id, post.ID)

	return id
}

type queueState struct {
	Searched *time.Time
	Attempts int
	Next     time.Time
}

func stateOf(t *testing.T, db *database.Database, id string) (q queueState) {
	t.Helper()

	if err := db.QueryRow(t.Context(), `SELECT searched_at, research_attempts, next_attempt_at
		FROM discovery_search_queries WHERE id=$1`, id).Scan(&q.Searched, &q.Attempts, &q.Next); err != nil {
		t.Fatal(err)
	}

	return q
}

func TestListsWithoutSearch(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	s := NewStore(db)
	releaseRegistry(t, db)

	// The list is the oldest, so both others outrank it.
	list := queueResearch(t, s, qbimApproval(qbimOrigin))
	text := queueResearch(t, s, qbimApproval("QBIM AB Q-Sales"))
	ordinary := queueOrdinary(t, db, "saab", "Saab köper Kockums")

	before := map[string]queueState{text: stateOf(t, db, text), ordinary: stateOf(t, db, ordinary)}

	pages := &fakePages{page: recentReleases(2)}
	c := &fakeClassifier{}
	l := slog.New(slog.DiscardHandler)

	if ok, err := s.nextSearch(ctx, nil, pages, NewResultFilter(c), l, l); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if !getQuery(t, s, list).Done {
		t.Error("list not collected")
	}

	if n := count(t, db, `SELECT count(*) FROM discovery_posts WHERE discovery_search_query_id=$1 AND url LIKE $2`, list, qbimOrigin+"/r-%"); n != 2 {
		t.Errorf("queued links %d", n)
	}

	if ok, err := s.nextSearch(ctx, nil, pages, NewResultFilter(c), l, l); ok || err != nil {
		t.Errorf("more work without search: %v, %v", ok, err)
	}

	for id, want := range before {
		got := stateOf(t, db, id)
		if got.Searched != nil || got.Attempts != 0 || !got.Next.Equal(want.Next) {
			t.Errorf("held query changed: %+v, was %+v", got, want)
		}
	}

	if want := []string{qbimOrigin + "?limit=100"}; !slices.Equal(pages.urls, want) || c.calls() != 0 {
		t.Errorf("requested %v, classifier %d", pages.urls, c.calls())
	}

	// The held queries are still first in line once search is paid for.
	brave := &braveStub{}
	if ok, err := s.nextSearch(ctx, realSearcher(t, brave), pages, NewResultFilter(c), l, l); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if want := []string{"Saab köper Kockums"}; !slices.Equal(brave.queries, want) {
		t.Errorf("searched %q, want %q", brave.queries, want)
	}
}

// A list whose results are stored but not kept only waits for the save step.
func TestListsWithoutSearchFinishesSave(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	s := NewStore(db)

	list := queueResearch(t, s, qbimApproval(qbimOrigin))
	if err := s.SaveResults(ctx, list, []SearchResult{{URL: qbimOrigin + "/r-00", Title: "Release"}}); err != nil {
		t.Fatal(err)
	}

	// Stored ordinary results outrank the list, but are not a list.
	ordinary := queueOrdinary(t, db, "saab", "Saab köper Kockums")
	if err := s.SaveResults(ctx, ordinary, searchResults); err != nil {
		t.Fatal(err)
	}

	pages := &fakePages{}
	c := &fakeClassifier{}
	l := slog.New(slog.DiscardHandler)

	if ok, err := s.nextSearch(ctx, nil, pages, NewResultFilter(c), l, l); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if !getQuery(t, s, list).Done || getQuery(t, s, ordinary).Done {
		t.Error("want only the list kept")
	}

	if n := count(t, db, `SELECT count(*) FROM discovery_posts WHERE discovery_search_query_id=$1 AND url=$2`, list, qbimOrigin+"/r-00"); n != 1 {
		t.Errorf("queued links %d", n)
	}

	if len(pages.urls) != 0 || c.calls() != 0 {
		t.Errorf("requested %v, classifier %d", pages.urls, c.calls())
	}
}

func TestListCollectedWithOrWithoutSearcher(t *testing.T) {
	for name, paid := range map[string]bool{"without": false, "with": true} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db := testDB(t)
			s := NewStore(db)
			releaseRegistry(t, db)

			brave := &braveStub{}
			var se Searcher
			if paid {
				se = realSearcher(t, brave)
			}

			list := queueResearch(t, s, qbimApproval(qbimOrigin))
			pages := &fakePages{page: recentReleases(2)}
			c := &fakeClassifier{}
			l := slog.New(slog.DiscardHandler)

			if ok, err := s.nextSearch(ctx, se, pages, NewResultFilter(c), l, l); !ok || err != nil {
				t.Fatal(ok, err)
			}

			if got := stateOf(t, db, list); got.Searched == nil || got.Attempts != 0 || !getQuery(t, s, list).Done {
				t.Errorf("list state %+v", got)
			}

			if n := count(t, db, `SELECT count(*) FROM discovery_posts WHERE discovery_search_query_id=$1`, list); n != 2 {
				t.Errorf("queued links %d", n)
			}

			if len(pages.urls) != 1 || len(brave.queries) != 0 || c.calls() != 0 {
				t.Errorf("requested %v, searched %q, classifier %d", pages.urls, brave.queries, c.calls())
			}
		})
	}
}

func TestListUnfinishedLists(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	s := NewStore(db)

	unfinished := func(limit int, lists bool) []string {
		t.Helper()

		ids, err := s.ListUnfinished(ctx, dedupeWindow, limit, lists)
		if err != nil {
			t.Fatal(err)
		}

		return ids
	}

	if got := unfinished(10, true); len(got) != 0 {
		t.Errorf("empty queue: %v", got)
	}

	research := func(query string) string {
		t.Helper()
		return queueResearch(t, s, qbimApproval(query))
	}
	save := func(id string) string {
		t.Helper()
		if err := s.SaveResults(ctx, id, searchResults); err != nil {
			t.Fatal(err)
		}
		return id
	}

	list := research(qbimOrigin)
	saved := save(research("https://mfn.se/beq/a/saved"))

	// Ordinary searches, approved texts and anything that is not an https address.
	others := []string{
		research("QBIM AB Q-Sales"),
		research("QBIM " + qbimOrigin),
		research("http://mfn.se/beq/a/qbim"),
		save(research("QBIM AB delårsrapport")),
		queueOrdinary(t, db, "saab", "https://mfn.se/beq/a/saab"),
		save(queueOrdinary(t, db, "volvo_cars", "Volvo Cars köper Northvolt")),
	}

	// Lists that are not ready stay out.
	kept := save(research("https://mfn.se/beq/a/kept"))
	if _, err := s.SaveKept(ctx, getQuery(t, s, kept), []int{}, nil); err != nil {
		t.Fatal(err)
	}

	if err := s.MarkRejected(ctx, research("https://mfn.se/beq/a/rejected")); err != nil {
		t.Fatal(err)
	}

	exec(t, db, `UPDATE discovery_search_queries SET next_attempt_at=now()+interval '1 hour' WHERE id=$1`, research("https://mfn.se/beq/a/cooling"))
	exec(t, db, `UPDATE discovery_search_queries SET created_at=now()-interval '8 days' WHERE id=$1`, research("https://mfn.se/beq/a/aged"))

	disabled := qbimApproval("https://mfn.se/beq/a/disabled")
	disabled.Company = "disabled"
	queueResearch(t, s, disabled)
	exec(t, db, `INSERT INTO entities (key, name, kind, enabled) VALUES ('disabled', 'D', 'company', false)`)

	if got, want := unfinished(20, true), []string{saved, list}; !slices.Equal(got, want) {
		t.Errorf("lists only %v, want %v", got, want)
	}

	// The limit counts lists, not the queries filtered away.
	if got, want := unfinished(1, true), []string{saved}; !slices.Equal(got, want) {
		t.Errorf("first list %v, want %v", got, want)
	}

	got, want := unfinished(20, false), append(others, list, saved)
	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Errorf("all %v, want %v", got, want)
	}
}

// Set TEST_MFN_PAGE to a saved release page.
func TestSavedReleasePage(t *testing.T) {
	path := os.Getenv("TEST_MFN_PAGE")
	if path == "" {
		t.Skip("TEST_MFN_PAGE not set")
	}

	page, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	got := releases(page, qbimOrigin, time.Now().AddDate(-releaseYears, 0, 0))
	if len(got) == 0 {
		t.Fatal("no releases")
	}

	t.Logf("%d releases, newest %s %s", len(got), got[0].PageAge, got[0].URL)
}
