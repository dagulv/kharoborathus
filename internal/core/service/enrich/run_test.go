package enrich

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func TestStaleEnrichment(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f := setup(t)
		raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
		f.llm.cancel = func() {
			raw.Title = "Replacement"
			f.replace(t, raw)
		}
		if fail {
			f.llm.err = errors.New("old request failed")
		}
		if err := enrich(f); (err != nil) != fail {
			t.Fatal(err)
		}
		if _, ok := f.post(t, raw.URL); ok {
			t.Fatal("stale article published")
		}
		if got := f.raw(t, raw.ID); got.Status != domain.StatusAccepted || got.RetryCount != 0 {
			t.Fatal("stale write", got)
		}
		f.llm.err = nil
		f.llm.cancel = nil
		if err := enrich(f); err != nil {
			t.Fatal(err)
		}
		if p, ok := f.post(t, raw.URL); !ok || p.Title != "Replacement" {
			t.Fatal(p)
		}
	}
}

func TestPublicationSurvivesDiscoveryFailure(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 2)
	if _, err := f.db.Exec(ctx, `ALTER TABLE discovery_posts ADD CONSTRAINT forced_failure CHECK(false)`); err != nil {
		t.Fatal(err)
	}
	p, ok, err := f.rawPosts.ClaimWork(ctx, domain.StatusAccepted)
	if err != nil || !ok {
		t.Fatal("claim", err)
	}
	if err = f.s.Enrich(ctx, slog.Default(), p); err != nil {
		t.Fatal(err)
	}
	f.discover(t)
	if got := f.raw(t, raw.ID); got.Status != domain.StatusPublished || got.RetryCount != 0 {
		t.Fatal(got)
	}
	if _, ok := f.post(t, raw.URL); !ok {
		t.Fatal("post not visible")
	}
	var attempts int
	if err = f.db.QueryRow(ctx, `SELECT retry_count FROM post_discovery WHERE last_error IS NOT NULL AND next_attempt_at>now()`).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatal(attempts, err)
	}
	if _, err = f.db.Exec(ctx, `ALTER TABLE discovery_posts DROP CONSTRAINT forced_failure; UPDATE post_discovery SET next_attempt_at=now()`); err != nil {
		t.Fatal(err)
	}
	f.discover(t)
	var n int
	if err = f.db.QueryRow(ctx, `SELECT count(*) FROM discovery_posts`).Scan(&n); err != nil || n != 1 || f.llm.calls != 1 {
		t.Fatal(n, err, f.llm.calls)
	}
}
