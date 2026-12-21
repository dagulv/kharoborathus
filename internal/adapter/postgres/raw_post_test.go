package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/jackc/pgx/v5"
)

func rawPostDB(t *testing.T) (*database.Database, RawPostStore, domain.RawPost) {
	db := dbtest.New(t)
	ctx := context.Background()

	var p domain.RawPost

	if err := db.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ('https://a.example') RETURNING id`).Scan(&p.DomainID); err != nil {
		t.Fatal(err)
	}

	if err := db.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url) VALUES ($1, 'rss', 'https://a.example/feed') RETURNING id`, p.DomainID).Scan(&p.SourceID); err != nil {
		t.Fatal(err)
	}

	p.Lang = "sv"
	p.Content = "c"

	return db, NewRawPostStore(db), p
}

func create(t *testing.T, s RawPostStore, p domain.RawPost, url string, hash int64) domain.RawPost {
	t.Helper()

	ctx := context.Background()

	out, _, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: url, Lang: p.Lang, SourceID: p.SourceID})
	if err != nil {
		t.Fatal(err)
	}

	out.Lang, out.Content, out.Simhash = p.Lang, p.Content, &hash

	if _, err := s.SaveContent(ctx, out); err != nil {
		t.Fatal(err)
	}

	out, err = s.GetRawPost(ctx, out.ID)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func TestHasDuplicate(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	first := create(t, s, base, "https://a.example/1", 0b1111)
	first.Status = domain.StatusAccepted
	if _, err := s.FinishQuality(ctx, first); err != nil {
		t.Fatal(err)
	}
	near := create(t, s, base, "https://a.example/2", 0b1000)
	far := create(t, s, base, "https://a.example/3", 0b11110000)

	cases := map[string]struct {
		post domain.RawPost
		want bool
	}{
		"first of its kind":    {first, false},
		"within three bits":    {near, true},
		"more than three bits": {far, false},
		"no simhash":           {domain.RawPost{ID: near.ID, CreatedAt: near.CreatedAt}, false},
	}

	for name, c := range cases {
		if got, err := s.HasDuplicate(ctx, c.post); err != nil || got != c.want {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
	}

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET revision_at = now() - interval '8 days' WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}

	if got, err := s.HasDuplicate(ctx, near); err != nil || got {
		t.Errorf("outside window: got %v, %v", got, err)
	}
}

func TestConcurrentApproval(t *testing.T) {
	_, s, base := rawPostDB(t)
	a := create(t, s, base, "https://a.example/1", 1)
	b := create(t, s, base, "https://a.example/2", 3)
	results := make(chan string, 2)
	for _, p := range []domain.RawPost{a, b} {
		go func() {
			p.Status = domain.StatusAccepted
			status, err := s.FinishQuality(context.Background(), p)
			if err != nil {
				t.Error(err)
			}
			results <- status
		}()
	}
	counts := map[string]int{}
	counts[<-results]++
	counts[<-results]++
	if counts["accepted"] != 1 || counts["duplicate"] != 1 {
		t.Fatal(counts)
	}
}

func TestGetRawPost(t *testing.T) {
	_, s, base := rawPostDB(t)
	p := create(t, s, base, "https://a.example/1", 1)

	got, err := s.GetRawPost(context.Background(), p.ID)
	if err != nil || got.URL != p.URL || got.Content != "c" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestWorkClaim(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	p := create(t, s, base, "https://a.example/1", 1)
	expire := func() {
		if _, err := db.Exec(ctx, `UPDATE raw_posts SET next_attempt_at=now()`); err != nil {
			t.Fatal(err)
		}
	}
	attempt, ok, err := s.ClaimWork(ctx, domain.StatusExtracted)
	if err != nil || !ok || attempt.ID != p.ID {
		t.Fatalf("claim %v %v", ok, err)
	}
	if _, ok, err := s.ClaimWork(ctx, domain.StatusExtracted); err != nil || ok {
		t.Fatalf("claimed twice %v %v", ok, err)
	}
	expire()
	newer, ok, err := s.ClaimWork(ctx, domain.StatusExtracted)
	if err != nil || !ok {
		t.Fatal("did not recover expired lease", err)
	}
	attempt.Status = domain.StatusAccepted
	if _, err := s.FinishQuality(ctx, attempt); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("stale worker %v", err)
	}
	newer.Status = domain.StatusAccepted
	if _, err := s.FinishQuality(ctx, newer); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		claimed, ok, err := s.ClaimWork(ctx, domain.StatusAccepted)
		if err != nil || !ok || claimed.RetryCount != i {
			t.Fatalf("attempt %d %v %v", i, ok, err)
		}
		if err = s.Retry(ctx, claimed, errors.New("bad input"), true); err != nil {
			t.Fatal(err)
		}
		if _, ok, err = s.ClaimWork(ctx, domain.StatusAccepted); err != nil || ok {
			t.Fatal("no backoff", err)
		}
		expire()
	}
	if got, err := s.GetRawPost(ctx, p.ID); err != nil || got.Status != domain.StatusFailed || got.RetryCount != 10 {
		t.Fatalf("exhausted %+v %v", got, err)
	}
}

func TestReclaim(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	p := create(t, s, base, "https://a.example/1", 1)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'rejected', retry_count = 2, created_at = now() - interval '1 day' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}

	got, ok, err := s.Reclaim(ctx, p.ID, false)
	if err != nil || !ok || got.Content != "" || got.Status != domain.StatusPending {
		t.Fatalf("reclaim ok %v, content %q, status %q, %v", ok, got.Content, got.Status, err)
	}

	var cleared, fresh bool
	var retries int

	if err := db.QueryRow(ctx, `
		SELECT content->>'content' IS NULL AND raw_content IS NULL AND simhash IS NULL, revision_at > now() - interval '1 minute', retry_count
		FROM raw_posts WHERE id = $1
		`, p.ID).Scan(&cleared, &fresh, &retries); err != nil || !cleared || !fresh || retries != 0 {
		t.Errorf("cleared %v, fresh %v, retries %d, %v", cleared, fresh, retries, err)
	}

	if _, ok, err := s.Reclaim(ctx, p.ID, false); err != nil || ok {
		t.Errorf("reclaim in flight: ok %v, %v", ok, err)
	}

	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "nope"} {
		if _, ok, err := s.Reclaim(ctx, id, false); err != nil || ok {
			t.Errorf("%s: ok %v, %v", id, ok, err)
		}
	}
}

func TestGetSourceInvalidID(t *testing.T) {
	db, _, _ := rawPostDB(t)
	s := NewSourceStore(db)

	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "nope"} {
		if _, err := s.GetSource(context.Background(), id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: err %v", id, err)
		}
	}
}

func TestEnqueueRawPost(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	cases := []struct {
		name    string
		status  string
		content bool
		age     string
		want    bool
	}{
		{"failed fetch", domain.StatusFailed, false, "1 hour", true},
		{"missing content", domain.StatusMissing, false, "1 hour", true},
		{"failed enrich", domain.StatusFailed, true, "1 hour", false},
		{"accepted", domain.StatusAccepted, true, "1 hour", false},
		{"rejected", domain.StatusRejected, true, "1 hour", false},
		{"fresh pending", domain.StatusPending, false, "1 minute", false},
		{"stale pending", domain.StatusPending, false, "10 minutes", false},
	}

	for i, c := range cases {
		url := fmt.Sprintf("https://a.example/%d", i)

		first, ok, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: url, Lang: "sv", SourceID: base.SourceID})
		if err != nil || !ok {
			t.Fatalf("%s: first claim %v, %v", c.name, ok, err)
		}

		content := any(nil)
		if c.content {
			content = `{"content":"c"}`
		}

		if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = $2, content = $3::jsonb, revision_at = now() - $4::interval WHERE id = $1`, first.ID, c.status, content, c.age); err != nil {
			t.Fatal(err)
		}

		again, ok, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: url, Lang: "sv", SourceID: base.SourceID})
		if err != nil || ok != c.want {
			t.Errorf("%s: claimed %v, %v", c.name, ok, err)
			continue
		}

		if c.want && (again.ID != first.ID || again.Status != domain.StatusPending) {
			t.Errorf("%s: reclaimed %+v", c.name, again)
		}
	}
}

func TestEnqueueRawPostNew(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()

	p, ok, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: "https://b.example/new"})
	if err != nil || !ok {
		t.Fatalf("claim %v, %v", ok, err)
	}

	if p.Status != domain.StatusPending || p.DomainID == "" || p.DomainID == base.DomainID || p.SourceID != "" || p.DiscoveryPostID != "" {
		t.Errorf("got %+v", p)
	}

	got, err := s.GetRawPost(ctx, p.ID)
	if err != nil || got.SourceID != "" || got.Content != "" {
		t.Errorf("get %+v, %v", got, err)
	}
}

func TestEnqueueRawPostOnce(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()
	c := domain.RawPost{URL: "https://a.example/once", SourceID: base.SourceID}

	if _, ok, err := s.EnqueueRawPost(ctx, c); err != nil || !ok {
		t.Fatalf("first %v, %v", ok, err)
	}

	if _, ok, err := s.EnqueueRawPost(ctx, c); err != nil || ok {
		t.Errorf("second %v, %v", ok, err)
	}
}

func TestSaveContent(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()
	posted := time.Date(2026, 11, 8, 8, 0, 0, 0, time.UTC)
	hash := int64(7)

	p, _, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: "https://a.example/save"})
	if err != nil {
		t.Fatal(err)
	}

	p.SourceID = base.SourceID
	p.Lang = "en"
	p.RawContent = "<p>x</p>"
	p.Content = "x"
	p.Title = "T"
	p.Authors = []string{"A"}
	p.PostedAt = &posted
	p.Simhash = &hash

	if _, err := s.SaveContent(ctx, p); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetRawPost(ctx, p.ID)
	if err != nil || got.SourceID != base.SourceID || got.Lang != "en" || got.RawContent != "<p>x</p>" || got.Content != "x" || got.Title != "T" || len(got.Authors) != 1 || !got.PostedAt.Equal(posted) || *got.Simhash != 7 {
		t.Fatalf("got %+v, %v", got, err)
	}

	p, _, err = s.Reclaim(ctx, p.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	p.SourceID = ""
	if _, err := s.SaveContent(ctx, p); err != nil {
		t.Fatal(err)
	}

	if got, err := s.GetRawPost(ctx, p.ID); err != nil || got.SourceID != base.SourceID {
		t.Errorf("source kept: %+v, %v", got, err)
	}
}

func TestListsSkipRowsWithoutContent(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	for _, status := range []string{domain.StatusPending, domain.StatusFailed} {
		p, _, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: "https://a.example/" + status, SourceID: base.SourceID})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = $2, created_at = now() - interval '1 hour' WHERE id = $1`, p.ID, status); err != nil {
			t.Fatal(err)
		}
	}

	for _, status := range []string{domain.StatusAccepted, domain.StatusExtracted} {
		if _, ok, err := s.ClaimWork(ctx, status); err != nil || ok {
			t.Errorf("%s %v %v", status, ok, err)
		}
	}
}

func TestEnqueueRawPostSameLinkAgain(t *testing.T) {
	db, s, _ := rawPostDB(t)
	ctx := context.Background()

	var fromPost, link string
	if err := db.QueryRow(ctx, `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content)
		SELECT id, 'https://a.example/from', 'sv', domain_id, 't', 's', 'c' FROM sources LIMIT 1 RETURNING id
		`).Scan(&fromPost); err != nil {
		t.Fatal(err)
	}

	if err := db.QueryRow(ctx, `INSERT INTO discovery_posts (url, from_post_id) VALUES ('https://b.example/x', $1) RETURNING id`, fromPost).Scan(&link); err != nil {
		t.Fatal(err)
	}

	c := domain.RawPost{URL: "https://b.example/x", DiscoveryPostID: link}

	first, _, err := s.EnqueueRawPost(ctx, c)
	if err != nil {
		t.Fatal(err)
	}

	// A second producer cannot steal pending work.
	again, ok, err := s.EnqueueRawPost(ctx, c)
	if err != nil || ok || first.ID == "" {
		t.Errorf("again %v, %v, %+v", ok, err, again)
	}
}

func TestEnqueueRawPostAfterReclaim(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	c := domain.RawPost{URL: "https://a.example/again", SourceID: base.SourceID}

	p, _, err := s.EnqueueRawPost(ctx, c)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'failed', created_at = now() - interval '1 hour' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.EnqueueRawPost(ctx, c); err != nil || !ok {
		t.Fatalf("reclaim %v, %v", ok, err)
	}

	// A second lane right after the reclaim must not take the row too.
	if _, ok, err := s.EnqueueRawPost(ctx, c); err != nil || ok {
		t.Errorf("second lane claimed %v, %v", ok, err)
	}
}

func TestHasDuplicateByContentTime(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()
	hash := int64(0b1111)

	// a is claimed first, but b's content arrives and is checked first.
	a, _, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: "https://a.example/a", SourceID: base.SourceID})
	if err != nil {
		t.Fatal(err)
	}

	b, _, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: "https://a.example/b", SourceID: base.SourceID})
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []*domain.RawPost{&b, &a} {
		p.Content, p.Simhash = "c", &hash

		if *p, err = s.SaveContent(ctx, *p); err != nil {
			t.Fatal(err)
		}
	}

	b.Status = domain.StatusAccepted
	if _, err = s.FinishQuality(ctx, b); err != nil {
		t.Fatal(err)
	}
	if dup, err := s.HasDuplicate(ctx, b); err != nil || dup {
		t.Errorf("b: %v, %v", dup, err)
	}

	if dup, err := s.HasDuplicate(ctx, a); err != nil || !dup {
		t.Errorf("a must be the duplicate: %v, %v", dup, err)
	}
}

func TestSaveContentFetchedAt(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	hash := int64(1)

	p, _, err := s.EnqueueRawPost(ctx, domain.RawPost{URL: "https://a.example/fetched", Lang: base.Lang, SourceID: base.SourceID})
	if err != nil {
		t.Fatal(err)
	}

	if p.FetchedAt != nil {
		t.Errorf("claimed row has fetchedAt %v", p.FetchedAt)
	}

	p.Lang, p.Content, p.Simhash = base.Lang, base.Content, &hash

	saved, err := s.SaveContent(ctx, p)
	if err != nil || saved.FetchedAt == nil || time.Since(*saved.FetchedAt) > time.Minute {
		t.Fatalf("saved fetchedAt %v, %v", saved.FetchedAt, err)
	}

	got, err := s.GetRawPost(ctx, p.ID)
	if err != nil || got.FetchedAt == nil || !got.FetchedAt.Equal(*saved.FetchedAt) {
		t.Fatalf("got fetchedAt %v want %v, %v", got.FetchedAt, saved.FetchedAt, err)
	}

	first := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'rejected', fetched_at = $2, created_at = now() - interval '1 day' WHERE id = $1`, p.ID, first); err != nil {
		t.Fatal(err)
	}

	before, err := s.GetRawPost(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}

	re, ok, err := s.Reclaim(ctx, p.ID, false)
	if err != nil || !ok {
		t.Fatalf("reclaim ok %v, %v", ok, err)
	}

	again, err := s.SaveContent(ctx, re)
	if err != nil {
		t.Fatal(err)
	}

	if again.FetchedAt == nil || !again.FetchedAt.Equal(first) {
		t.Errorf("saved again fetchedAt %v want %v", again.FetchedAt, first)
	}

	got, err = s.GetRawPost(ctx, p.ID)
	if err != nil || got.FetchedAt == nil || !got.FetchedAt.Equal(first) {
		t.Errorf("got fetchedAt %v want %v, %v", got.FetchedAt, first, err)
	}

	if !got.CreatedAt.Equal(before.CreatedAt) || got.Revision <= before.Revision {
		t.Errorf("createdAt %v changed from %v", got.CreatedAt, before.CreatedAt)
	}
}

func TestFailedRepresentativeReleasesCopy(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	first := create(t, s, base, "https://a.example/first", 111)
	copy := create(t, s, base, "https://a.example/second", 111)
	for _, p := range []domain.RawPost{first, copy} {
		p.Status = domain.StatusAccepted
		if _, err := s.FinishQuality(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(ctx, `UPDATE raw_posts SET retry_count=9 WHERE id=$1`, first.ID); err != nil {
		t.Fatal(err)
	}
	p, ok, err := s.ClaimWork(ctx, domain.StatusAccepted)
	if err != nil || !ok || p.ID != first.ID {
		t.Fatal(p, err)
	}
	if err = s.Retry(ctx, p, errors.New("bad article"), true); err != nil {
		t.Fatal(err)
	}
	p, ok, err = s.ClaimWork(ctx, domain.StatusExtracted)
	if err != nil || !ok || p.ID != copy.ID {
		t.Fatal("copy not released", p, err)
	}
}

func TestPendingRecoveryKeepsFeedAndFencesOldWorker(t *testing.T) {
	db, s, p := rawPostDB(t)
	ctx := context.Background()
	p.URL, p.Title, p.Content = "https://a.example/archive", "Feed title", "Feed body"
	if _, ok, err := s.EnqueueRawPost(ctx, p); err != nil || !ok {
		t.Fatal(err)
	}
	old, ok, err := s.ClaimWork(ctx, domain.StatusPending)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, `UPDATE raw_posts SET next_attempt_at=now() WHERE id=$1`, old.ID); err != nil {
		t.Fatal(err)
	}
	current, ok, err := s.ClaimWork(ctx, domain.StatusPending)
	if err != nil || !ok || current.Title != p.Title || current.Content != p.Content || current.ClaimID == old.ClaimID {
		t.Fatal(current, err)
	}
	if err = s.Stop(ctx, old, domain.StatusFailed, "late"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveContent(ctx, old); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("stale write", err)
	}
	if _, err = s.SaveContent(ctx, current); err != nil {
		t.Fatal(err)
	}
}

func TestResyncRechecksCopiesAfterDecision(t *testing.T) {
	for _, outcome := range []string{domain.StatusAccepted, domain.StatusRejected} {
		t.Run(outcome, func(t *testing.T) {

			_, s, base := rawPostDB(t)
			ctx := context.Background()
			first := create(t, s, base, "https://a.example/first", 111)
			copy := create(t, s, base, "https://a.example/copy", 111)
			first.Status, copy.Status = domain.StatusAccepted, domain.StatusAccepted
			if _, err := s.FinishQuality(ctx, first); err != nil {
				t.Fatal(err)
			}
			if status, err := s.FinishQuality(ctx, copy); err != nil || status != domain.StatusDuplicate {
				t.Fatal(status, err)
			}
			if _, ok, err := s.Reclaim(ctx, first.ID, false); err != nil || !ok {
				t.Fatal(err)
			}
			re, ok, err := s.ClaimWork(ctx, domain.StatusPending)
			if err != nil || !ok || re.ID != first.ID {
				t.Fatal(err)
			}
			if _, ok, err := s.ClaimWork(ctx, domain.StatusExtracted); err != nil || ok {
				t.Fatal("copy raced the replacement", err)
			}
			re.Content, re.Simhash = first.Content, first.Simhash
			if _, err = s.SaveContent(ctx, re); err != nil {
				t.Fatal(err)
			}
			p, ok, err := s.ClaimWork(ctx, domain.StatusExtracted)
			if err != nil || !ok || p.ID != first.ID {
				t.Fatal("expected original", p, err)
			}
			p.Status = outcome
			if _, err = s.FinishQuality(ctx, p); err != nil {
				t.Fatal(err)
			}
			p, ok, err = s.ClaimWork(ctx, domain.StatusExtracted)
			if err != nil || !ok || p.ID != copy.ID {
				t.Fatal("stranded copy", p, err)
			}
			p.Status = domain.StatusAccepted
			if _, err = s.FinishQuality(ctx, p); err != nil {
				t.Fatal(err)
			}
			want := first.ID
			if outcome == domain.StatusRejected {
				want = copy.ID
			}
			if got, ok, err := s.ClaimWork(ctx, domain.StatusAccepted); err != nil || !ok || got.ID != want {
				t.Fatal("wrong representative", got, err)
			}
			if _, ok, err := s.ClaimWork(ctx, domain.StatusAccepted); err != nil || ok {
				t.Fatal("two representatives", err)
			}
		})
	}
}

func TestClaimPeakSlot(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	posts := make([]domain.RawPost, 4)
	for i := range posts {
		posts[i] = create(t, s, base, fmt.Sprintf("https://a.example/%d", i), int64(i))
		if _, err := db.Exec(ctx, "UPDATE raw_posts SET status='accepted' WHERE id=$1", posts[i].ID); err != nil {
			t.Fatal(err)
		}
	}

	claim := func(name string, id domain.RawPost, limit int, want bool) {
		t.Helper()

		if got, err := s.ClaimPeakSlot(ctx, id, limit); err != nil || got != want {
			t.Errorf("%s: got %v, %v, want %v", name, got, err, want)
		}
	}

	rushed := func() int {
		t.Helper()

		var n int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM raw_posts WHERE rushed_at IS NOT NULL`).Scan(&n); err != nil {
			t.Fatal(err)
		}

		return n
	}

	claim("first", posts[0], 2, true)
	claim("second", posts[1], 2, true)
	claim("third over the cap", posts[2], 2, false)

	if n := rushed(); n != 2 {
		t.Errorf("rushed after cap = %d, want 2", n)
	}

	if got, err := s.GetRawPost(ctx, posts[2].ID); err != nil || got.RushedAt != nil {
		t.Errorf("refused post rushedAt %v, %v", got.RushedAt, err)
	}

	first, err := s.GetRawPost(ctx, posts[0].ID)
	if err != nil || first.RushedAt == nil || time.Since(*first.RushedAt) > time.Minute {
		t.Fatalf("first rushedAt %v, %v", first.RushedAt, err)
	}

	claim("first again", posts[0], 2, true)

	if n := rushed(); n != 2 {
		t.Errorf("rushed after repeat = %d, want 2", n)
	}

	if again, err := s.GetRawPost(ctx, posts[0].ID); err != nil || again.RushedAt == nil || !again.RushedAt.Equal(*first.RushedAt) {
		t.Errorf("first again rushedAt %v want %v, %v", again.RushedAt, first.RushedAt, err)
	}

	claim("zero limit", posts[3], 0, false)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET rushed_at = date_trunc('day', now() AT TIME ZONE 'utc') AT TIME ZONE 'utc' - interval '1 hour' WHERE id = $1`, posts[0].ID); err != nil {
		t.Fatal(err)
	}

	claim("third after yesterday does not count", posts[2], 2, true)
	claim("fourth over the cap again", posts[3], 2, false)
}

func TestClaimPeakSlotConcurrent(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	const workers = 5

	posts := make([]domain.RawPost, workers)
	for i := range posts {
		posts[i] = create(t, s, base, fmt.Sprintf("https://a.example/%d", i), int64(i))
		if _, err := db.Exec(ctx, "UPDATE raw_posts SET status='accepted' WHERE id=$1", posts[i].ID); err != nil {
			t.Fatal(err)
		}
	}

	// Repeated so a check-then-set race has more than one chance to show.
	for round := range 20 {
		if _, err := db.Exec(ctx, `UPDATE raw_posts SET rushed_at = NULL`); err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		start := make(chan struct{})
		granted := make([]bool, workers)
		errs := make([]error, workers)

		for i, id := range posts {
			wg.Add(1)

			go func() {
				defer wg.Done()

				<-start

				granted[i], errs[i] = s.ClaimPeakSlot(ctx, id, 1)
			}()
		}

		close(start)
		wg.Wait()

		wins := 0
		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("round %d worker %d: %v", round, i, errs[i])
			}

			if granted[i] {
				wins++
			}
		}

		var rushed int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM raw_posts WHERE rushed_at IS NOT NULL`).Scan(&rushed); err != nil {
			t.Fatal(err)
		}

		if wins != 1 || rushed != 1 {
			t.Fatalf("round %d: %d granted, %d rushed, want 1 and 1", round, wins, rushed)
		}
	}
}

func sorted(ids []string) []string { out := slices.Clone(ids); slices.Sort(out); return out }

func TestBackfillDuplicates(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	o := create(t, s, base, "https://a.example/o", 0b111)
	d1 := create(t, s, base, "https://a.example/d1", 0b11111)
	if _, err := db.Exec(ctx, "UPDATE raw_posts SET status='published' WHERE id=$1", o.ID); err != nil {
		t.Fatal(err)
	}
	d2 := create(t, s, base, "https://a.example/d2", 0b1111)
	postID := addPost(t, db, domain.Post{SourceID: base.SourceID, DomainID: base.DomainID}, o.URL, []string{}, "0")

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'duplicate' WHERE id IN ($1, $2)`, d1.ID, d2.ID); err != nil {
		t.Fatal(err)
	}

	if n, err := s.BackfillDuplicates(ctx); err != nil || n != 2 {
		t.Fatalf("set %d, %v, want 2", n, err)
	}

	for _, d := range []domain.RawPost{d1, d2} {
		got, err := s.GetRawPost(ctx, d.ID)
		if err != nil || got.DuplicateOf == nil || *got.DuplicateOf != o.ID {
			t.Errorf("%s duplicateOf %v, %v, want %s", d.URL, got.DuplicateOf, err, o.ID)
		}

		c := one(t, changesOf(t, db, domain.ChangeDuplicate, d.ID), d.URL)
		if c.Op != domain.OpCreated || dataOf(t, c)["postId"] != postID {
			t.Errorf("%s op %s, postId %v, want %s %s", d.URL, c.Op, dataOf(t, c)["postId"], domain.OpCreated, postID)
		}
	}

	if n, err := s.BackfillDuplicates(ctx); err != nil || n != 0 {
		t.Errorf("second run set %d, %v, want 0", n, err)
	}

	for _, d := range []domain.RawPost{d1, d2} {
		one(t, changesOf(t, db, domain.ChangeDuplicate, d.ID), d.URL+" after second run")
	}
}

func TestUrgentClaimAndResync(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	a := create(t, s, base, "https://a.example/first", 1)
	b := create(t, s, base, "https://a.example/second", 2)
	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status='accepted',urgency=0.8,retry_count=CASE WHEN id=$1 THEN 1 ELSE 0 END`, b.ID); err != nil {
		t.Fatal(err)
	}
	claim := func(want string) domain.RawPost {
		t.Helper()
		got, ok, err := s.ClaimUrgent(ctx, 6*time.Hour, 0.8, 1)
		if err != nil || !ok || got.ID != want {
			t.Fatalf("got %s, %v, want %s", got.ID, err, want)
		}
		return got
	}
	p := claim(a.ID)
	if ok, err := s.ClaimPeakSlot(ctx, p, 1); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := db.Exec(ctx, `UPDATE raw_posts SET next_attempt_at=now() WHERE id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	retry := claim(a.ID)
	if _, ok, err := s.ClaimUrgent(ctx, 6*time.Hour, 0.8, 1); ok || err != nil {
		t.Fatal("cap bypass", err)
	}
	if got, ok, err := s.Reclaim(ctx, a.ID, false); err != nil || !ok || got.Urgency != nil || got.RushedAt == nil {
		t.Fatal(got, err)
	}
	if ok, err := s.ClaimPeakSlot(ctx, retry, 1); err != nil || ok {
		t.Fatal("stale claim", err)
	}
}
