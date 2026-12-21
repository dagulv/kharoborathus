package source

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/pipeline"
)

type fakeFetcher struct {
	feeds map[string][]domain.RawPost
}

func (f fakeFetcher) Fetch(_ context.Context, l *slog.Logger, url string) (<-chan domain.RawPost, error) {
	l.Info("fetch")

	return send(f.feeds, url)
}

type fakeBackfiller struct {
	fakeFetcher

	archive map[string][]domain.RawPost
}

func (f fakeBackfiller) Backfill(_ context.Context, _ *slog.Logger, url string, a port.Archive) error {
	return a.Save(f.archive[url], 0, "")
}

func send(posts map[string][]domain.RawPost, url string) (<-chan domain.RawPost, error) {
	items, ok := posts[url]
	if !ok {
		return nil, port.ErrNoArchive
	}

	out := make(chan domain.RawPost, len(items))
	for _, p := range items {
		out <- p
	}
	close(out)

	return out, nil
}

// Run logs from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.String()
}

func TestLane(t *testing.T) {
	var calls syncBuffer

	f := fakeFetcher{feeds: map[string][]domain.RawPost{
		"https://a.example/feed": {{URL: "https://a.example/1", Lang: "en-GB"}, {URL: "https://a.example/2"}},
		"https://b.example/feed": {{URL: "https://b.example/1"}},
	}}

	in := make(chan domain.Source, 3)
	in <- domain.Source{ID: "a", URL: "https://a.example/feed", Lang: "sv"}
	in <- domain.Source{ID: "none", URL: "https://none.example/feed"}
	in <- domain.Source{ID: "b", URL: "https://b.example/feed", Lang: "sv"}
	close(in)

	ctx := context.Background()

	var got []string
	for p := range lane(ctx, slog.New(slog.DiscardHandler), slog.New(slog.NewTextHandler(&calls, nil)), in, f.Fetch) {
		got = append(got, p.SourceID+" "+p.URL+" "+p.Lang)
	}

	slices.Sort(got)

	want := []string{"a https://a.example/1 en", "a https://a.example/2 sv", "b https://b.example/1 sv"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}

	if !strings.Contains(calls.String(), "source_id=a") {
		t.Errorf("calls log misses the source: %s", calls.String())
	}
}

func TestArchiveResume(t *testing.T) {
	s, base, db := qualityServiceDB(t, nil)
	ctx := context.Background()
	if _, err := db.Exec(context.Background(), `UPDATE sources SET enabled=true WHERE id=$1`, base.SourceID); err != nil {
		t.Fatal(err)
	}
	if err := s.SourceStore.QueueBackfill(ctx, base.SourceID); err != nil {
		t.Fatal(err)
	}
	_, err := s.SourceStore.Backfill(ctx, "rss", func(_ domain.Source, a port.Archive) error {
		if err := a.Save([]domain.RawPost{{URL: "https://a.example/first"}}, 2, "page2"); err != nil {
			t.Fatal(err)
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, `UPDATE backfill_jobs SET ready_at=now()`); err != nil {
		t.Fatal(err)
	}
	ok, err := s.SourceStore.Backfill(ctx, "rss", func(_ domain.Source, a port.Archive) error {
		if a.Page != 2 || a.NextURL != "page2" {
			t.Fatal("lost cursor", a.Page)
		}
		return a.Save([]domain.RawPost{{URL: "https://a.example/next"}}, 0, "")
	})
	if err != nil || !ok {
		t.Fatal(err)
	}
	var count int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM raw_posts`).Scan(&count); err != nil || count != 2 {
		t.Fatal(err, count)
	}
}

func TestRouteStopsOnContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	in := make(chan domain.Source)
	ins := map[string]chan domain.Source{"rss": in}

	done := make(chan struct{})
	go func() {
		route(ctx, make(chan domain.Source), ins, slog.New(slog.DiscardHandler), "no backfill strategy")
		close(done)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("route kept running after ctx ended on an open channel")
	}

	if _, ok := <-in; ok {
		t.Error("input left open")
	}
}

type errPages struct{}

func (errPages) Page(context.Context, *slog.Logger, string) ([]byte, string, error) {
	return nil, "", errors.New("status 404 Not Found")
}

func fetchFailed(t *testing.T, feed string) (*Service, capture, domain.RawPost, error) {
	t.Helper()

	s, base := qualityService(t, &fakeClassifier{score: 0.9})
	s.Pages = errPages{}
	rec := newCapture()
	s.Calls = slog.New(rec)
	ctx := context.Background()

	p, err := s.claim(ctx, domain.RawPost{URL: "https://a.example/1", SourceID: base.SourceID, Content: feed})
	if err != nil {
		t.Fatal(err)
	}

	out, err := s.fetch(ctx, p)

	return s, rec, out, err
}

func TestFetchFailedStopsPost(t *testing.T) {
	s, rec, p, err := fetchFailed(t, "")
	if !errors.Is(err, pipeline.ErrSkip) {
		t.Fatalf("err %v", err)
	}

	got, err := s.RawPostStore.GetRawPost(context.Background(), p.ID)
	if err != nil || got.Status != domain.StatusFailed {
		t.Errorf("status %q, %v", got.Status, err)
	}

	reason, _ := rec.last(p.ID).attrs["reason"].(string)
	if line := rec.stepLine(p.ID); line != "fetch:stopped" || !strings.HasPrefix(reason, "fetch failed:") {
		t.Errorf("steps %q, reason %q", line, reason)
	}
}

func TestFetchFailedKeepsFeedContent(t *testing.T) {
	_, rec, p, err := fetchFailed(t, "<p>feed article</p>")
	if err != nil {
		t.Fatalf("err %v", err)
	}

	reason, _ := rec.last(p.ID).attrs["reason"].(string)
	if line := rec.stepLine(p.ID); line != "fetch:passed" || !strings.HasPrefix(reason, "article fetch failed") || p.Content != "<p>feed article</p>" {
		t.Errorf("steps %q, reason %q, content %q", line, reason, p.Content)
	}
}

func TestRunBackfillToEnrichment(t *testing.T) {
	s, base, db := qualityServiceDB(t, &fakeClassifier{score: 0.9})
	s.Pages = errPages{}
	src := domain.Source{ID: base.SourceID, Adapter: "rss", URL: "https://a.example/feed", Lang: "en"}
	item := domain.RawPost{URL: "https://a.example/post", Title: "Feed title", Content: "<p>" + article + "</p>"}
	fetcher := fakeBackfiller{archive: map[string][]domain.RawPost{src.URL: {item}}}
	if _, err := db.Exec(context.Background(), `UPDATE sources SET enabled=true WHERE id=$1`, base.SourceID); err != nil {
		t.Fatal(err)
	}
	if err := s.SourceStore.QueueBackfill(context.Background(), src.ID); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	done := make(chan error, 1)
	l := slog.New(slog.DiscardHandler)
	go func() { done <- Run(ctx, s, map[string]port.Fetcher{"rss": fetcher}, l, l) }()
	defer func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("shutdown: %v", err)
		}
	}()

	for ctx.Err() == nil {
		p, ok, err := s.RawPostStore.ClaimWork(ctx, domain.StatusAccepted)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		hash, _ := simhash(article)
		if p.Status != domain.StatusAccepted || p.SourceID != src.ID || p.Title != item.Title || p.Content != article || p.Lang != "sv" || p.Simhash == nil || uint64(*p.Simhash) != hash {
			t.Errorf("stored post %+v", p)
		}
		return
	}
	t.Fatal("backfill did not reach enrichment")
}

func TestSchedulerIncludesAllActiveSources(t *testing.T) {
	s, p, db := qualityServiceDB(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := db.Exec(ctx, `INSERT INTO sources(domain_id,adapter,url,enabled) SELECT $1,'rss','https://a.example/'||i,true FROM generate_series(1,201) i`, p.DomainID); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for src := range s.sourceStream(ctx, slog.Default()) {
		if src.ID == p.SourceID {
			t.Fatal("disabled source scheduled")
		}
		seen[src.ID] = true
		if len(seen) == 201 {
			return
		}
	}
	t.Fatalf("scheduled %d of 201", len(seen))
}

func TestArchiveCheckpointAtomicity(t *testing.T) {
	s, p, db := qualityServiceDB(t, nil)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `UPDATE sources SET enabled=true WHERE id=$1`, p.SourceID); err != nil {
		t.Fatal(err)
	}
	if err := s.SourceStore.QueueBackfill(ctx, p.SourceID); err != nil {
		t.Fatal(err)
	}
	ok, err := s.SourceStore.Backfill(ctx, "rss", func(_ domain.Source, a port.Archive) error {
		return a.Save([]domain.RawPost{{URL: "https://a.example/valid"}, {URL: ""}}, 2, "page2")
	})
	if !ok || err == nil {
		t.Fatal("expected invalid item", ok, err)
	}
	var intact bool
	if err = db.QueryRow(ctx, `SELECT page=1 AND next_url='' AND last_error IS NOT NULL AND NOT EXISTS (SELECT FROM raw_posts) FROM backfill_jobs WHERE source_id=$1`, p.SourceID).Scan(&intact); err != nil || !intact {
		t.Fatal("partially saved page", err)
	}
}
