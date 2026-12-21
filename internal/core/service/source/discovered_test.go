package source

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
)

// Plain requests, since the safe client refuses the test server's loopback address.
type plainPages struct{}

func (plainPages) Page(ctx context.Context, _ *slog.Logger, url string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("status %s", res.Status)
	}

	page, err := io.ReadAll(res.Body)

	return page, res.Request.URL.String(), err
}

type discoveredExtractor struct {
	fakeExtractor
	postedAt time.Time
	empty    bool
}

func (f *discoveredExtractor) Content(context.Context, *slog.Logger, domain.Domain, string, []byte) (string, error) {
	if f.empty {
		return "", nil
	}

	return "<p>" + article + "</p>", nil
}

func (f *discoveredExtractor) PostedAt(context.Context, *slog.Logger, domain.Domain, string, []byte) (time.Time, error) {
	return f.postedAt, nil
}

type discoveredFixture struct {
	d  Discovered
	db *database.Database
	ex *discoveredExtractor

	fromPost string
	rec      capture
}

func discoveredSetup(t *testing.T) discoveredFixture {
	s, base, db := qualityServiceDB(t, &fakeClassifier{score: 0.9})
	ex := &discoveredExtractor{postedAt: time.Now()}
	s.Extractor = ex
	rec := newCapture()
	s.Calls = slog.New(rec)
	s.Pages = plainPages{}

	f := discoveredFixture{db: db, ex: ex, rec: rec}

	if err := db.QueryRow(context.Background(), `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content)
		VALUES ($1, 'https://a.example/from', 'sv', $2, 't', 's', 'c') RETURNING id
		`, base.SourceID, base.DomainID).Scan(&f.fromPost); err != nil {
		t.Fatal(err)
	}

	store := postgres.NewDiscoveredStore(db)
	f.d = Discovered{Service: s, Store: &store}

	return f
}

func (f discoveredFixture) queue(t *testing.T, url string) string {
	t.Helper()

	var id string
	if err := f.db.QueryRow(context.Background(), `INSERT INTO discovery_posts (url, from_post_id) VALUES ($1, $2) RETURNING id`, url, f.fromPost).Scan(&id); err != nil {
		t.Fatal(err)
	}

	return id
}

func (f discoveredFixture) status(t *testing.T, id string) string {
	t.Helper()

	var status string
	if err := f.db.QueryRow(context.Background(), `SELECT status FROM discovery_posts WHERE id = $1`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}

	return status
}

func (f discoveredFixture) count(t *testing.T, sql string, args ...any) (n int) {
	t.Helper()

	if err := f.db.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func pageServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}

		lang := "sv-SE"
		if r.URL.Path == "/mislabeled" {
			lang = "en-US"
		}

		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html lang="` + lang + `"><body><p>` + article + `</p></body></html>`))
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestIngestNewDomain(t *testing.T) {
	f := discoveredSetup(t)
	srv := pageServer(t)
	id := f.queue(t, srv.URL+"/a")

	if _, err := f.next(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if s := f.status(t, id); s != domain.StatusAccepted {
		t.Errorf("status %q", s)
	}

	if n := f.count(t, `SELECT count(*) FROM raw_posts r JOIN sources s ON s.id = r.source_id WHERE r.url = $1 AND r.status = 'accepted' AND r.lang = 'sv' AND s.status = 'proposed'`, srv.URL+"/a"); n != 1 {
		t.Errorf("raw posts %d", n)
	}

	if n := f.count(t, `SELECT count(*) FROM source_discovered_by_post WHERE post_id = $1`, f.fromPost); n != 1 {
		t.Errorf("discovered by post %d", n)
	}

	if _, ok, err := f.d.Service.RawPostStore.ClaimWork(context.Background(), domain.StatusAccepted); err != nil || !ok {
		t.Fatal("no enrichment work", err)
	}
}

func TestIngestMislabeledLang(t *testing.T) {
	f := discoveredSetup(t)
	srv := pageServer(t)
	f.queue(t, srv.URL+"/mislabeled")

	if _, err := f.next(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if n := f.count(t, `SELECT count(*) FROM raw_posts WHERE url = $1 AND lang = 'sv'`, srv.URL+"/mislabeled"); n != 1 {
		t.Errorf("raw posts %d", n)
	}
}

func TestIngestRedirect(t *testing.T) {
	f := discoveredSetup(t)
	target := pageServer(t)
	srv := httptest.NewServer(http.RedirectHandler(target.URL+"/final", http.StatusFound))
	t.Cleanup(srv.Close)

	f.queue(t, srv.URL+"/short")

	if _, err := f.next(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if n := f.count(t, `SELECT count(*) FROM raw_posts r JOIN sources s ON s.id = r.source_id WHERE r.url = $1 AND s.url = $2`, target.URL+"/final", target.URL); n != 1 {
		t.Errorf("raw posts at final url %d", n)
	}
}

func TestIngestRedirectToBlocked(t *testing.T) {
	f := discoveredSetup(t)
	target := pageServer(t)
	srv := httptest.NewServer(http.RedirectHandler(target.URL+"/final", http.StatusFound))
	t.Cleanup(srv.Close)

	ctx := context.Background()

	d, err := f.d.Service.DomainStore.GetOrCreateDomain(ctx, target.URL)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.db.Exec(ctx, `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', $2, false)`, d.ID, target.URL+"/feed"); err != nil {
		t.Fatal(err)
	}

	id := f.queue(t, srv.URL+"/short")

	if _, err := f.next(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if s := f.status(t, id); s != domain.StatusFailed {
		t.Errorf("status %q", s)
	}

	if n := f.count(t, `SELECT count(*) FROM raw_posts WHERE url = $1 AND status = 'failed'`, target.URL+"/final"); n != 1 {
		t.Errorf("failed raw posts %d", n)
	}
}

func TestIngestFinalStatuses(t *testing.T) {
	cases := map[string]struct {
		path     string
		postedAt time.Time
		want     string
	}{
		"stale":   {path: "/old", postedAt: time.Now().AddDate(0, 0, -8), want: domain.StatusRejected},
		"undated": {path: "/undated", want: domain.StatusAccepted},
		"missing": {path: "/missing", postedAt: time.Now(), want: domain.StatusFailed},
	}

	for name, c := range cases {
		f := discoveredSetup(t)
		f.ex.postedAt = c.postedAt
		srv := pageServer(t)
		id := f.queue(t, srv.URL+c.path)

		if _, err := f.next(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}

		if s := f.status(t, id); s != c.want {
			t.Errorf("%s: status %q", name, s)
		}
	}
}

func TestIngestNoDailyCap(t *testing.T) {
	f := discoveredSetup(t)
	ctx := context.Background()

	if _, err := f.db.Exec(ctx, `
		INSERT INTO discovery_posts (url, from_post_id, status, checked_at)
		SELECT 'https://b.example/' || i, $1, 'rejected', now() FROM generate_series(1, 200) AS i
		`, f.fromPost); err != nil {
		t.Fatal(err)
	}

	id := f.queue(t, pageServer(t).URL+"/a")

	if _, err := f.next(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if s := f.status(t, id); s != domain.StatusAccepted {
		t.Errorf("status %q", s)
	}
}

func TestIngestCatchUp(t *testing.T) {
	f := discoveredSetup(t)
	srv := pageServer(t)
	ctx := context.Background()

	fresh := f.queue(t, srv.URL+"/fresh")
	old := f.queue(t, srv.URL+"/old")

	if _, err := f.db.Exec(ctx, `UPDATE discovery_posts SET created_at = now() - interval '8 days' WHERE id = $1`, old); err != nil {
		t.Fatal(err)
	}

	if _, err := f.next(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if s := f.status(t, fresh); s != domain.StatusAccepted {
		t.Errorf("fresh %q", s)
	}

	if s := f.status(t, old); s != domain.StatusPending {
		t.Errorf("old %q", s)
	}
}

func (f discoveredFixture) rawPostID(t *testing.T, url string) string {
	t.Helper()

	var id string
	if err := f.db.QueryRow(context.Background(), `SELECT id FROM raw_posts WHERE url = $1`, url).Scan(&id); err != nil {
		t.Fatal(err)
	}

	return id
}

func TestIngestSteps(t *testing.T) {
	cases := []struct {
		name      string
		path      string
		setup     func(t *testing.T, f discoveredFixture, url string)
		raw       string
		discovery string
		steps     string
	}{
		{
			name: "blocked domain",
			path: "/a",
			setup: func(t *testing.T, f discoveredFixture, url string) {
				d, err := f.d.Service.DomainStore.GetOrCreateDomain(context.Background(), url)
				if err != nil {
					t.Fatal(err)
				}

				if _, err := f.db.Exec(context.Background(), `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', $2, false)`, d.ID, url+"/feed"); err != nil {
					t.Fatal(err)
				}
			},
			raw: domain.StatusFailed, discovery: domain.StatusFailed,
			steps: "found_by:passed domain_check:stopped",
		},
		{
			name: "fetch error", path: "/missing",
			raw: domain.StatusFailed, discovery: domain.StatusFailed,
			steps: "found_by:passed domain_check:passed fetch:stopped",
		},
		{
			name: "empty page", path: "/a",
			setup: func(_ *testing.T, f discoveredFixture, _ string) { f.ex.empty = true },
			raw:   domain.StatusMissing, discovery: domain.StatusRejected,
			steps: "found_by:passed domain_check:passed fetch:passed extract:stopped",
		},
		{
			name: "stale", path: "/a",
			setup: func(_ *testing.T, f discoveredFixture, _ string) { f.ex.postedAt = time.Now().AddDate(0, 0, -30) },
			raw:   domain.StatusRejected, discovery: domain.StatusRejected,
			steps: "found_by:passed domain_check:passed fetch:passed extract:passed date_window:stopped",
		},
		{
			name: "accepted", path: "/a",
			raw: domain.StatusAccepted, discovery: domain.StatusAccepted,
			steps: "found_by:passed domain_check:passed fetch:passed extract:passed date_window:passed source_match:passed duplicate_check:passed quality_check:passed",
		},
	}

	for _, c := range cases {
		f := discoveredSetup(t)
		srv := pageServer(t)
		url := srv.URL + c.path

		if c.setup != nil {
			c.setup(t, f, srv.URL)
		}

		id := f.queue(t, url)

		if _, err := f.next(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}

		rawID := f.rawPostID(t, url)

		if got, err := f.d.Service.RawPostStore.GetRawPost(context.Background(), rawID); err != nil || got.Status != c.raw || got.DiscoveryPostID != id {
			t.Errorf("%s: raw %q, discovery post %q, %v", c.name, got.Status, got.DiscoveryPostID, err)
		}

		if s := f.status(t, id); s != c.discovery {
			t.Errorf("%s: discovery status %q", c.name, s)
		}

		if got := f.rec.stepLine(rawID); got != c.steps {
			t.Errorf("%s: steps %q, want %q", c.name, got, c.steps)
		}
	}
}

func TestIngestAlreadyStored(t *testing.T) {
	f := discoveredSetup(t)
	url := pageServer(t).URL + "/a"

	if _, err := f.db.Exec(context.Background(), `INSERT INTO raw_posts (url, domain_id, status, content) SELECT $1, id, 'accepted', '{}' FROM domains LIMIT 1`, url); err != nil {
		t.Fatal(err)
	}

	id := f.queue(t, url)

	if _, err := f.next(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if s := f.status(t, id); s != domain.StatusDuplicate {
		t.Errorf("status %q", s)
	}

	if n := len(*f.rec.records); n != 0 {
		t.Errorf("%d records, want none", n)
	}
}

func TestIngestRedirectToStored(t *testing.T) {
	f := discoveredSetup(t)
	target := pageServer(t)
	srv := httptest.NewServer(http.RedirectHandler(target.URL+"/final", http.StatusFound))
	t.Cleanup(srv.Close)

	ctx := context.Background()

	if _, err := f.db.Exec(ctx, `INSERT INTO raw_posts (url, domain_id, status, content) SELECT $1, id, 'accepted', '{}' FROM domains LIMIT 1`, target.URL+"/final"); err != nil {
		t.Fatal(err)
	}

	id := f.queue(t, srv.URL+"/short")

	if _, err := f.next(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if s := f.status(t, id); s != domain.StatusDuplicate {
		t.Errorf("status %q", s)
	}

	rawID := f.rawPostID(t, srv.URL+"/short")
	if got := f.rec.stepLine(rawID); got != "found_by:passed domain_check:passed fetch:passed duplicate_check:stopped" {
		t.Errorf("steps %q", got)
	}
}

func TestDiscoveryAndRawStatus(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		empty                 bool
		linkStatus, rawStatus string
	}{
		{"empty extraction", true, domain.StatusRejected, domain.StatusMissing},
		{"quality rejection", false, domain.StatusAccepted, domain.StatusRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := discoveredSetup(t)
			f.ex.empty = tc.empty
			f.d.Service.Classifier = &fakeClassifier{score: 0.1}
			url := pageServer(t).URL + "/article"
			id := f.queue(t, url)
			ctx := context.Background()
			if _, err := f.next(ctx, slog.New(slog.DiscardHandler)); err != nil {
				t.Fatal(err)
			}
			p, err := f.d.Service.RawPostStore.GetRawPost(ctx, f.rawPostID(t, url))
			if err != nil {
				t.Fatal(err)
			}
			if status := f.status(t, id); status != tc.linkStatus || p.Status != tc.rawStatus {
				t.Errorf("link %q raw %q", status, p.Status)
			}
		})
	}
}

func (f discoveredFixture) next(ctx context.Context, l *slog.Logger) (bool, error) {
	ok, err := f.d.next(ctx, l)
	if err != nil || !ok {
		return ok, err
	}
	return ok, f.process(ctx, l)
}

func (f discoveredFixture) process(ctx context.Context, l *slog.Logger) error {
	for _, w := range f.d.Service.workers() {
		if _, err := w.Next(ctx, l); err != nil {
			return err
		}
	}
	return nil
}

func TestDiscoverySurvivesInterruptedFetchAndRedirect(t *testing.T) {
	f := discoveredSetup(t)
	ctx := context.Background()
	l := slog.New(slog.DiscardHandler)
	srv := pageServer(t)
	link := f.queue(t, srv.URL+"/start")
	if ok, err := f.d.next(ctx, l); err != nil || !ok {
		t.Fatal("enqueue", err)
	}
	store := f.d.Service.RawPostStore
	stale, ok, err := store.ClaimWork(ctx, domain.StatusPending)
	if err != nil || !ok {
		t.Fatal("claim", err)
	}
	if moved, err := store.MoveURL(ctx, stale, srv.URL+"/a"); err != nil || !moved {
		t.Fatal("redirect", err)
	}
	// The process stops after recording the redirect, before saving content.
	if worked, err := f.d.next(ctx, l); err != nil || worked {
		t.Fatal("link was queued twice", err)
	}
	if _, err = f.db.Exec(ctx, `UPDATE raw_posts SET next_attempt_at=now() WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err = f.d.Service.workers()[0].Next(ctx, l); err != nil || !ok {
		t.Fatal("recover", err)
	}
	// No callback is needed after content commits.
	if got := f.status(t, link); got != domain.StatusAccepted {
		t.Fatal("link after recovery", got)
	}
	if worked, err := f.d.next(ctx, l); err != nil || worked {
		t.Fatal("link replay", err)
	}
	p, ok, err := store.ClaimWork(ctx, domain.StatusExtracted)
	if err != nil || !ok || p.ID != stale.ID || p.DiscoveryPostID != link || p.URL != srv.URL+"/a" {
		t.Fatal("lost article", p, err)
	}
}
