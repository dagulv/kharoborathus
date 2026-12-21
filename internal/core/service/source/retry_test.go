package source

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
)

func TestQualityWorkerRetry(t *testing.T) {
	c := &fakeClassifier{err: port.ErrUnavailable}
	s, base, db := qualityServiceDB(t, c)
	ctx := context.Background()
	l := slog.New(slog.DiscardHandler)

	var ids []string
	for _, url := range []string{"https://a.example/1", "https://a.example/2"} {
		base.Content = url + " " + article

		p, _ := insertAndCheck(t, s, base, url)
		ids = append(ids, p.ID)
	}

	c.calls = 0

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET next_attempt_at=now()`); err != nil {
		t.Fatal(err)
	}
	w := s.workers()[1]
	if _, err := w.Next(ctx, l); !errors.Is(err, port.ErrUnavailable) {
		t.Fatal(err)
	}
	for _, id := range ids {
		if p, err := s.RawPostStore.GetRawPost(ctx, id); err != nil || p.Status != domain.StatusExtracted {
			t.Errorf("outage: status %q, %v", p.Status, err)
		}
	}

	if c.calls != 1 {
		t.Errorf("outage: %d calls", c.calls)
	}

	c.err, c.calls = errors.New("jev: 400 Bad Request"), 0

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET next_attempt_at=now()`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := w.Next(ctx, l); !errors.Is(err, c.err) {
			t.Fatal(err)
		}
	}

	if c.calls != 2 {
		t.Errorf("failed posts: %d calls", c.calls)
	}

	c.err, c.score = nil, 0.9

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET next_attempt_at=now()`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := w.Next(ctx, l); !errors.Is(err, c.err) {
			t.Fatal(err)
		}
	}

	for _, id := range ids {
		if p, err := s.RawPostStore.GetRawPost(ctx, id); err != nil || p.Status == domain.StatusExtracted {
			t.Errorf("status %q, %v", p.Status, err)
		}
	}

	if _, ok, err := s.RawPostStore.ClaimWork(ctx, domain.StatusAccepted); err != nil || !ok {
		t.Fatal("no enrichment work", err)
	}
}

func TestQualityRetryMakesProgress(t *testing.T) {
	c := &fakeClassifier{err: errors.New("bad input")}
	s, p, db := qualityServiceDB(t, c)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO raw_posts(domain_id,source_id,url,status,content,next_attempt_at)
 SELECT $1,$2,'https://a.example/'||i,'extracted','{"content":"body"}',now()-interval '1 hour'+i*interval '1 second' FROM generate_series(1,21) i`, p.DomainID, p.SourceID); err != nil {
		t.Fatal(err)
	}
	l := slog.New(slog.DiscardHandler)
	w := s.workers()[1]
	for range 20 {
		if _, err := w.Next(ctx, l); !errors.Is(err, c.err) {
			t.Fatal(err)
		}
	}
	c.err = nil
	c.score = 1
	if _, err := w.Next(ctx, l); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.RawPostStore.ClaimWork(ctx, domain.StatusAccepted)
	if err != nil || !ok || got.URL != "https://a.example/21" {
		t.Fatal(got.URL, ok, err)
	}
}
