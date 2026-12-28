package researchserver

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

const (
	waits   = "waits"
	missing = "missing"
	done    = "done"
)

// outcome polls the jobs once and checks the first job's result.
func outcome(t *testing.T, w *work, want string) {
	t.Helper()
	w.j.State = ""
	if err := w.intake(); err != nil {
		t.Fatal(err)
	}
	phase, state, gaps := "relations", "", []string(nil)
	switch want {
	case waits:
		phase, state = "intake", "waiting"
	case missing:
		gaps = []string{"missing_" + w.x.Jobs[0].ID}
	}
	if w.j.Phase != phase || w.j.State != state {
		t.Fatalf("phase %q, state %q, want %q and %q", w.j.Phase, w.j.State, phase, state)
	}
	if !slices.Equal(w.x.Gaps, gaps) {
		t.Errorf("gaps = %v, want %v", w.x.Gaps, gaps)
	}
}

// intakeWork answers job0 with one poll after another, then repeats the last.
func intakeWork(t *testing.T, query string, polls ...[]args) *work {
	t.Helper()
	var fetched []string
	w, tools := releaseWork(t, &fetched, query)
	w.j.Phase = "intake"
	tools["get_discovery"] = func(args) (any, error) {
		items := polls[0]
		if len(polls) > 1 {
			polls = polls[1:]
		}
		return args{"company": "t", "instrument": 1, "query": query, "state": "filtered", "intake": items}, nil
	}
	return w
}

// stored is a release with a raw post and a public one.
func stored(rawStatus, known string, archived bool) args {
	return args{"url": listQuery + "/r", "status": "existing", "rawId": "raw", "rawStatus": rawStatus,
		"publicPostId": "post", "archived": archived, "known": known}
}

func without(item args, keys ...string) args {
	for _, k := range keys {
		delete(item, k)
	}
	return item
}

func TestListWaitsForKnown(t *testing.T) {
	type poll struct {
		item args
		want string
	}
	for _, tc := range []struct {
		name  string
		polls []poll
	}{
		{"archived", []poll{
			{stored("published", "pending", false), waits},
			{stored("published", "pending", false), waits},
			{stored("published", "", true), done},
		}},
		{"failed", []poll{
			{stored("published", "pending", false), waits},
			{stored("published", "failed", false), missing},
		}},
		{"news flow first", []poll{
			{stored("pending", "", false), waits},
			{stored("published", "pending", false), waits},
			{stored("published", "", true), done},
		}},
		{"link first", []poll{
			{args{"url": listQuery + "/r", "status": "pending", "archived": false, "known": ""}, waits},
			{without(stored("rejected", "", true), "publicPostId"), done},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var items [][]args
			for _, p := range tc.polls {
				items = append(items, []args{p.item})
			}
			w := intakeWork(t, listQuery, items...)
			for _, p := range tc.polls {
				outcome(t, w, p.want)
			}
		})
	}

	t.Run("poll deadline", func(t *testing.T) {
		w := intakeWork(t, listQuery, []args{stored("published", "pending", false)})
		w.Deadline, w.x.Since = time.Hour, time.Now().Add(-2*time.Hour)
		if err := w.intake(); err != nil {
			t.Fatal(err)
		}
		if w.j.State != "blocked" || w.j.Reason != "poll_deadline" {
			t.Errorf("state %q, reason %q, want blocked by poll_deadline", w.j.State, w.j.Reason)
		}
	})
}

func TestIntakeKnown(t *testing.T) {
	const text = "Fiktiva Alfa AB rapport"
	private := func(rawStatus, known string) args {
		return without(stored(rawStatus, known, false), "publicPostId")
	}
	link := func(status string) args {
		return args{"url": listQuery + "/r", "status": status, "rawId": nil, "rawStatus": nil,
			"publicPostId": nil, "archived": false, "known": ""}
	}
	for _, tc := range []struct {
		name  string
		items []args
		// What a list and a text query give.
		list, text string
	}{
		{"archived", []args{stored("published", "", true)}, done, done},
		{"archived wins over failed", []args{stored("published", "failed", true)}, done, done},
		{"archived wins over pending", []args{stored("published", "pending", true)}, done, done},
		{"public post", []args{stored("published", "", false)}, missing, done},
		{"public post, known pending", []args{stored("published", "pending", false)}, waits, done},
		{"public post, known failed", []args{stored("published", "failed", false)}, missing, done},
		{"public post fetched again", []args{stored("pending", "", false)}, waits, done},
		{"public post without a raw post", []args{without(stored("", "", false), "rawId", "rawStatus")}, missing, done},
		{"rejected post", []args{private("rejected", "")}, missing, missing},
		{"rejected post, known pending", []args{private("rejected", "pending")}, waits, missing},
		{"rejected post, known failed", []args{private("rejected", "failed")}, missing, missing},
		{"pending post", []args{private("pending", "")}, waits, waits},
		{"pending link", []args{link("pending")}, waits, waits},
		{"no post and no link", []args{link("existing")}, missing, missing},
		{"no post and a finished link", []args{link("rejected")}, missing, missing},
		{"two failed", []args{stored("published", "failed", false), private("rejected", "failed")}, missing, missing},
		{"one archived, one pending", []args{stored("published", "", true), stored("published", "pending", false)}, waits, done},
	} {
		t.Run("list/"+tc.name, func(t *testing.T) { outcome(t, intakeWork(t, listQuery, tc.items), tc.list) })
		t.Run("text/"+tc.name, func(t *testing.T) { outcome(t, intakeWork(t, text, tc.items), tc.text) })
	}

	t.Run("list waits, text is done", func(t *testing.T) {
		var fetched []string
		w, tools := releaseWork(t, &fetched, listQuery, text)
		w.j.Phase = "intake"
		known := "pending"
		tools["get_discovery"] = func(a args) (any, error) {
			query := listQuery
			if a["id"] == "job1" {
				query = text
			}
			return args{"company": "t", "instrument": 1, "query": query, "state": "filtered",
				"intake": []args{stored("published", known, false)}}, nil
		}
		outcome(t, w, waits)
		known = "failed"
		outcome(t, w, missing)
	})
}

// Core and the worker are deployed apart.
func TestIntakeOlderCore(t *testing.T) {
	for _, tc := range []struct {
		name string
		item args
		want string
	}{
		{"archived", stored("rejected", "", true), done},
		{"public post", stored("published", "", false), missing},
		{"public post without a raw post", without(stored("", "", false), "rawId", "rawStatus"), missing},
		{"rejected post", without(stored("rejected", "", false), "publicPostId"), missing},
		{"pending post", without(stored("pending", "", false), "publicPostId"), waits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome(t, intakeWork(t, listQuery, []args{without(tc.item, "known")}), tc.want)
		})
		t.Run(tc.name+", null", func(t *testing.T) {
			tc.item["known"] = nil
			outcome(t, intakeWork(t, listQuery, []args{tc.item}), tc.want)
		})
	}
}

const (
	alfa    = "fiktiva_alfa"
	beta    = "fiktiva_beta"
	release = "https://news.example/release"
)

// coreFixture is a worker that polls a real Core database for one list.
type coreFixture struct {
	*testing.T
	db    *database.Database
	jobs  discovery.Store
	posts postgres.RawPostStore
	w     *work
}

func (f *coreFixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.db.Exec(f.Context(), sql, args...); err != nil {
		f.Fatal(err)
	}
}

// list is a collected list with one release, handed to intake.
func (f *coreFixture) list(company string, instrument int64) string {
	f.Helper()
	ctx := f.Context()
	id, err := f.jobs.QueueResearch(ctx, discovery.Approval{Company: company, Instrument: instrument, Lang: "sv", Query: "https://lists.example/" + company})
	if err != nil {
		f.Fatal(err)
	}
	if err := f.jobs.SaveResults(ctx, id, []discovery.SearchResult{{URL: release}}); err != nil {
		f.Fatal(err)
	}
	if _, err := f.jobs.SaveKept(ctx, discovery.SearchItem{ID: id}, []int{0}, []string{release}); err != nil {
		f.Fatal(err)
	}
	links := postgres.NewDiscoveredStore(f.db)
	for {
		_, found, err := links.EnqueuePending(ctx, 7)
		if err != nil {
			f.Fatal(err)
		}
		if !found {
			return id
		}
	}
}

// newCore has a release that the news feed fetches while a list finds it.
func newCore(t *testing.T) *coreFixture {
	t.Helper()
	db := dbtest.New(t)
	f := &coreFixture{T: t, db: db, jobs: discovery.NewStore(db), posts: postgres.NewRawPostStore(db)}
	var source string
	if err := db.QueryRow(t.Context(), `WITH d AS (INSERT INTO domains(base_url) VALUES('https://news.example') RETURNING id)
 INSERT INTO sources(domain_id,adapter,url,enabled) SELECT id,'rss','https://news.example/feed',true FROM d RETURNING id`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.posts.EnqueueRawPost(t.Context(), domain.RawPost{URL: release, SourceID: source, Lang: "sv"}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	id := f.list(alfa, 910001)

	var fetched []string
	w, tools := releaseWork(t, &fetched, "https://lists.example/"+alfa)
	w.p.Company, w.p.Instrument, w.x.Jobs, w.j.Phase = alfa, 910001, []Job{{ID: id}}, "intake"
	tools["get_discovery"] = func(a args) (any, error) { return f.jobs.ResearchStatus(t.Context(), a["id"].(string)) }
	f.w = w
	return f
}

func (f *coreFixture) publish() {
	f.Helper()
	f.exec(`UPDATE raw_posts SET status='published'`)
	f.exec(`INSERT INTO posts(source_id,url,lang,domain_id,title,short_content,content,raw_revision)
 SELECT source_id,url,lang,domain_id,'Delårsrapport','summary','text',revision FROM raw_posts`)
}

func (f *coreFixture) claim(company string) postgres.Known {
	f.Helper()
	k, ok, err := f.posts.ClaimKnown(f.Context())
	if err != nil || !ok || k.Target.Company != company {
		f.Fatalf("claimed %v for %q, %v, want %q", ok, k.Target.Company, err, company)
	}
	return k
}

func (f *coreFixture) archive(k postgres.Known) {
	f.Helper()
	at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	k.Post.Title, k.Post.PostedAt = "Delårsrapport", &at
	ok, err := f.posts.ArchiveKnown(f.Context(), k, "body text", "digest", args{"kind": "report", "quotes": []string{}, "relations": []args{}})
	if err != nil || !ok {
		f.Fatal(ok, err)
	}
}

// documents is what the worker reads as evidence.
func (f *coreFixture) documents(want ...string) {
	f.Helper()
	raw, err := f.jobs.History(f.Context(), f.w.x.Jobs[0].ID, 0)
	if err != nil {
		f.Fatal(err)
	}
	var h struct{ Documents []historyDoc }
	if err := json.Unmarshal(raw, &h); err != nil {
		f.Fatal(err)
	}
	var got []string
	for _, d := range h.Documents {
		got = append(got, d.URL)
	}
	if !slices.Equal(got, want) {
		f.Errorf("documents = %v, want %v", got, want)
	}
}

func TestListReadsKnownFromCore(t *testing.T) {
	t.Run("archived", func(t *testing.T) {
		f := newCore(t)
		outcome(t, f.w, waits)
		f.publish()
		outcome(t, f.w, waits)
		k := f.claim(alfa)
		outcome(t, f.w, waits)
		f.documents()
		f.archive(k)
		outcome(t, f.w, done)
		f.documents(release)
	})

	t.Run("unusable", func(t *testing.T) {
		f := newCore(t)
		f.publish()
		if err := f.posts.FailKnown(t.Context(), f.claim(alfa), "unusable text"); err != nil {
			t.Fatal(err)
		}
		outcome(t, f.w, missing)
		f.documents()
	})

	t.Run("three attempts", func(t *testing.T) {
		f := newCore(t)
		f.publish()
		for range 3 {
			f.claim(alfa)
			outcome(t, f.w, waits)
			f.exec(`UPDATE known_releases SET next_attempt_at=now()`)
		}
		// Nothing has looked for more work since, so the row is not marked.
		outcome(t, f.w, missing)
	})

	t.Run("read for another issuer", func(t *testing.T) {
		f := newCore(t)
		f.publish()
		f.exec(`UPDATE discovery_search_queries SET created_at=now()-interval '1 hour'`)
		f.list(beta, 910002)
		f.archive(f.claim(beta))
		outcome(t, f.w, missing)
		f.documents()
	})
}
