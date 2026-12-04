package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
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

	out, _, err := s.ClaimRawPost(ctx, Claim{URL: url, Lang: p.Lang, SourceID: p.SourceID})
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

func TestFindDuplicate(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	first := create(t, s, base, "https://a.example/1", 0b1111)
	near := create(t, s, base, "https://a.example/2", 0b1000)
	far := create(t, s, base, "https://a.example/3", 0b11110000)

	cases := map[string]struct {
		post  domain.RawPost
		found bool
	}{
		"first of its kind":    {first, false},
		"within three bits":    {near, true},
		"more than three bits": {far, false},
		"no simhash":           {domain.RawPost{ID: near.ID, CreatedAt: near.CreatedAt}, false},
	}

	for name, c := range cases {
		id, found, err := s.FindDuplicate(ctx, c.post)
		if err != nil || found != c.found {
			t.Errorf("%s: found %v, %v", name, found, err)
		}

		if found && id != first.ID {
			t.Errorf("%s: original %s, want %s", name, id, first.ID)
		}
	}

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET created_at = now() - interval '8 days' WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}

	if id, found, err := s.FindDuplicate(ctx, near); err != nil || found {
		t.Errorf("outside window: %s, %v, %v", id, found, err)
	}
}

func TestFindDuplicateSameInstant(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	a := create(t, s, base, "https://a.example/1", 0b1111)
	b := create(t, s, base, "https://a.example/2", 0b1111)

	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := db.Exec(ctx, `UPDATE raw_posts SET created_at = $1`, at); err != nil {
		t.Fatal(err)
	}

	a.CreatedAt, b.CreatedAt = at, at

	idA, gotA, errA := s.FindDuplicate(ctx, a)
	idB, gotB, errB := s.FindDuplicate(ctx, b)

	if errA != nil || errB != nil || gotA == gotB {
		t.Fatalf("exactly one must be the duplicate: a %v, b %v, %v %v", gotA, gotB, errA, errB)
	}

	if gotA && idA != b.ID || gotB && idB != a.ID {
		t.Errorf("a points at %q, b at %q, want the other", idA, idB)
	}
}

func TestFindDuplicateEarliest(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	older := create(t, s, base, "https://a.example/older", 0b1111)
	newer := create(t, s, base, "https://a.example/newer", 0b1111)
	p := create(t, s, base, "https://a.example/p", 0b1111)

	// Inserted newest first, so the earliest is not the first row stored.
	if _, err := db.Exec(ctx, `UPDATE raw_posts SET created_at = now() - CASE id WHEN $1::uuid THEN interval '2 hours' WHEN $2::uuid THEN interval '3 hours' END WHERE id IN ($1, $2)`, newer.ID, older.ID); err != nil {
		t.Fatal(err)
	}

	if id, found, err := s.FindDuplicate(ctx, p); err != nil || !found || id != older.ID {
		t.Errorf("got %s, %v, %v, want the earlier %s", id, found, err, older.ID)
	}
}

func TestFindDuplicateResolvesChain(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	o := create(t, s, base, "https://a.example/o", 0b1111_0000_0000)
	d := create(t, s, base, "https://a.example/d", 0b1111)
	p := create(t, s, base, "https://a.example/p", 0b1111)

	// d is within three bits of p, o is not, so only the pointer leads to o.
	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'duplicate', duplicate_of = $2 WHERE id = $1`, d.ID, o.ID); err != nil {
		t.Fatal(err)
	}

	if id, found, err := s.FindDuplicate(ctx, p); err != nil || !found || id != o.ID {
		t.Errorf("got %s, %v, %v, want the match's original %s", id, found, err, o.ID)
	}
}

func TestFindDuplicateSkipsOwnDuplicates(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	o := create(t, s, base, "https://a.example/o", 0b1111)
	d := create(t, s, base, "https://a.example/d", 0b1111)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'duplicate', duplicate_of = $2, created_at = now() - interval '1 hour' WHERE id = $1`, d.ID, o.ID); err != nil {
		t.Fatal(err)
	}

	// A resync moves o's created_at past d's.
	if _, err := db.Exec(ctx, `UPDATE raw_posts SET created_at = now() WHERE id = $1`, o.ID); err != nil {
		t.Fatal(err)
	}

	o, err := s.GetRawPost(ctx, o.ID)
	if err != nil {
		t.Fatal(err)
	}

	if id, found, err := s.FindDuplicate(ctx, o); err != nil || found {
		t.Errorf("o found its own duplicate: %s, %v, %v", id, found, err)
	}
}

func TestSetStatus(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	p := create(t, s, base, "https://a.example/1", 1)

	if err := s.SetStatus(ctx, p.ID, domain.StatusAccepted); err != nil {
		t.Fatal(err)
	}

	var status string
	if err := db.QueryRow(ctx, `SELECT status FROM raw_posts WHERE id = $1`, p.ID).Scan(&status); err != nil || status != domain.StatusAccepted {
		t.Errorf("status %q, %v", status, err)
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

func TestListPending(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	mk := func(url, status, age string) string {
		p := create(t, s, base, url, 1)
		if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = $2, created_at = now() - $3::interval WHERE id = $1`, p.ID, status, age); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}

	pending := mk("https://a.example/pending", domain.StatusPending, "1 hour")
	older := mk("https://a.example/older", domain.StatusPending, "2 hours")
	mk("https://a.example/fresh", domain.StatusPending, "1 minute")
	mk("https://a.example/accepted", domain.StatusAccepted, "1 hour")

	posts, err := s.ListPending(ctx, 20, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	ids := make([]string, len(posts))
	for i, p := range posts {
		ids[i] = p.ID
	}

	if want := []string{older, pending}; !slices.Equal(ids, want) || posts[0].Content != "c" {
		t.Errorf("got %v, want %v", ids, want)
	}
}

func TestListUnenriched(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	mk := func(url, status string, retries int, age string) string {
		p := create(t, s, base, url, 1)
		if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = $2, retry_count = $3, created_at = now() - $4::interval WHERE id = $1`, p.ID, status, retries, age); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}

	accepted := mk("https://a.example/accepted", domain.StatusAccepted, 0, "1 hour")
	older := mk("https://a.example/older", domain.StatusAccepted, 0, "2 hours")
	retried := mk("https://a.example/retried", domain.StatusFailed, 3, "3 hours")
	mk("https://a.example/exhausted", domain.StatusFailed, 10, "3 hours")
	mk("https://a.example/fresh", domain.StatusAccepted, 0, "1 minute")
	mk("https://a.example/rejected", domain.StatusRejected, 0, "1 hour")
	posted := mk("https://a.example/posted", domain.StatusAccepted, 0, "1 hour")
	resynced := mk("https://a.example/resynced", domain.StatusAccepted, 0, "90 minutes")

	for id, updated := range map[string]string{posted: "0 minutes", resynced: "2 hours"} {
		if _, err := db.Exec(ctx, `
			INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, updated_at)
			SELECT source_id, url, lang, domain_id, 't', 's', 'c', now() - $2::interval FROM raw_posts WHERE id = $1
			`, id, updated); err != nil {
			t.Fatal(err)
		}
	}

	ids, err := s.ListUnenriched(ctx, 20, 5*time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{older, resynced, accepted, retried}; !slices.Equal(ids, want) {
		t.Errorf("got %v, want %v", ids, want)
	}
}

func TestListUnenrichedRetryCap(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	p := create(t, s, base, "https://a.example/1", 1)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'failed', retry_count = 10, created_at = now() - interval '1 hour' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}

	if ids, err := s.ListUnenriched(ctx, 20, 5*time.Minute, 10); err != nil || len(ids) != 0 {
		t.Errorf("got %v, %v", ids, err)
	}
}

func TestReclaim(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	p := create(t, s, base, "https://a.example/1", 1)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'rejected', retry_count = 2, created_at = now() - interval '1 day' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}

	got, ok, err := s.Reclaim(ctx, p.ID)
	if err != nil || !ok || got.Content != "c" || got.Status != domain.StatusPending {
		t.Fatalf("reclaim ok %v, content %q, status %q, %v", ok, got.Content, got.Status, err)
	}

	var cleared, fresh bool
	var retries int

	if err := db.QueryRow(ctx, `
		SELECT content IS NULL AND raw_content IS NULL AND simhash IS NULL, created_at > now() - interval '1 minute', retry_count
		FROM raw_posts WHERE id = $1
		`, p.ID).Scan(&cleared, &fresh, &retries); err != nil || !cleared || !fresh || retries != 0 {
		t.Errorf("cleared %v, fresh %v, retries %d, %v", cleared, fresh, retries, err)
	}

	if _, ok, err := s.Reclaim(ctx, p.ID); err != nil || ok {
		t.Errorf("reclaim in flight: ok %v, %v", ok, err)
	}

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET created_at = now() - interval '10 minutes' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.Reclaim(ctx, p.ID); err != nil || !ok {
		t.Errorf("reclaim stuck: ok %v, %v", ok, err)
	}

	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "nope"} {
		if _, ok, err := s.Reclaim(ctx, id); err != nil || ok {
			t.Errorf("%s: ok %v, %v", id, ok, err)
		}
	}
}

func TestFailEnrich(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()
	p := create(t, s, base, "https://a.example/1", 1)

	for range 2 {
		if err := s.FailEnrich(ctx, p.ID); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.GetRawPost(ctx, p.ID)
	if err != nil || got.Status != domain.StatusFailed || got.RetryCount != 2 {
		t.Errorf("status %q, retries %d, %v", got.Status, got.RetryCount, err)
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

func TestClaimRawPost(t *testing.T) {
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
		{"stale pending", domain.StatusPending, false, "10 minutes", true},
	}

	for i, c := range cases {
		url := fmt.Sprintf("https://a.example/%d", i)

		first, ok, err := s.ClaimRawPost(ctx, Claim{URL: url, Lang: "sv", SourceID: base.SourceID})
		if err != nil || !ok {
			t.Fatalf("%s: first claim %v, %v", c.name, ok, err)
		}

		content := any(nil)
		if c.content {
			content = `{"content":"c"}`
		}

		if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = $2, content = $3::jsonb, created_at = now() - $4::interval WHERE id = $1`, first.ID, c.status, content, c.age); err != nil {
			t.Fatal(err)
		}

		again, ok, err := s.ClaimRawPost(ctx, Claim{URL: url, Lang: "sv", SourceID: base.SourceID})
		if err != nil || ok != c.want {
			t.Errorf("%s: claimed %v, %v", c.name, ok, err)
			continue
		}

		if c.want && (again.ID != first.ID || again.Status != domain.StatusPending) {
			t.Errorf("%s: reclaimed %+v", c.name, again)
		}
	}
}

func TestClaimRawPostNew(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()

	p, ok, err := s.ClaimRawPost(ctx, Claim{URL: "https://b.example/new"})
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

func TestClaimRawPostOnce(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()
	c := Claim{URL: "https://a.example/once", SourceID: base.SourceID}

	if _, ok, err := s.ClaimRawPost(ctx, c); err != nil || !ok {
		t.Fatalf("first %v, %v", ok, err)
	}

	if _, ok, err := s.ClaimRawPost(ctx, c); err != nil || ok {
		t.Errorf("second %v, %v", ok, err)
	}
}

func TestSaveContent(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()
	posted := time.Date(2026, 11, 8, 8, 0, 0, 0, time.UTC)
	hash := int64(7)

	p, _, err := s.ClaimRawPost(ctx, Claim{URL: "https://a.example/save"})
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
		p, _, err := s.ClaimRawPost(ctx, Claim{URL: "https://a.example/" + status, SourceID: base.SourceID})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = $2, created_at = now() - interval '1 hour' WHERE id = $1`, p.ID, status); err != nil {
			t.Fatal(err)
		}
	}

	pending, err := s.ListPending(ctx, 20, 5*time.Minute)
	if err != nil || len(pending) != 0 {
		t.Errorf("pending %v, %v", pending, err)
	}

	unenriched, err := s.ListUnenriched(ctx, 20, 5*time.Minute, 10)
	if err != nil || len(unenriched) != 0 {
		t.Errorf("unenriched %v, %v", unenriched, err)
	}
}

func TestClaimRawPostSameLinkAgain(t *testing.T) {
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

	c := Claim{URL: "https://b.example/x", DiscoveryPostID: link}

	first, _, err := s.ClaimRawPost(ctx, c)
	if err != nil {
		t.Fatal(err)
	}

	// The same link, retried by the catch-up after an error, claims its own pending row again.
	again, ok, err := s.ClaimRawPost(ctx, c)
	if err != nil || !ok || again.ID != first.ID {
		t.Errorf("again %v, %v, %+v", ok, err, again)
	}
}

func TestClaimRawPostAfterReclaim(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	c := Claim{URL: "https://a.example/again", SourceID: base.SourceID}

	p, _, err := s.ClaimRawPost(ctx, c)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'failed', created_at = now() - interval '1 hour' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.ClaimRawPost(ctx, c); err != nil || !ok {
		t.Fatalf("reclaim %v, %v", ok, err)
	}

	// A second lane right after the reclaim must not take the row too.
	if _, ok, err := s.ClaimRawPost(ctx, c); err != nil || ok {
		t.Errorf("second lane claimed %v, %v", ok, err)
	}
}

func TestFindDuplicateByContentTime(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()
	hash := int64(0b1111)

	// a is claimed first, but b's content arrives and is checked first.
	a, _, err := s.ClaimRawPost(ctx, Claim{URL: "https://a.example/a", SourceID: base.SourceID})
	if err != nil {
		t.Fatal(err)
	}

	b, _, err := s.ClaimRawPost(ctx, Claim{URL: "https://a.example/b", SourceID: base.SourceID})
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []*domain.RawPost{&b, &a} {
		p.Content, p.Simhash = "c", &hash

		if *p, err = s.SaveContent(ctx, *p); err != nil {
			t.Fatal(err)
		}
	}

	if _, dup, err := s.FindDuplicate(ctx, b); err != nil || dup {
		t.Errorf("b: %v, %v", dup, err)
	}

	if id, dup, err := s.FindDuplicate(ctx, a); err != nil || !dup || id != b.ID {
		t.Errorf("a must be the duplicate of b %s: %s, %v, %v", b.ID, id, dup, err)
	}
}

func TestSaveContentFetchedAt(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	hash := int64(1)

	p, _, err := s.ClaimRawPost(ctx, Claim{URL: "https://a.example/fetched", Lang: base.Lang, SourceID: base.SourceID})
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

	re, ok, err := s.Reclaim(ctx, p.ID)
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

	if !got.CreatedAt.After(before.CreatedAt) {
		t.Errorf("createdAt %v did not move past %v", got.CreatedAt, before.CreatedAt)
	}
}

func TestSaveStatusUrgency(t *testing.T) {
	_, s, base := rawPostDB(t)
	ctx := context.Background()
	p := create(t, s, base, "https://a.example/1", 1)

	if p.Urgency != nil || p.RushedAt != nil {
		t.Errorf("new post urgency %v, rushedAt %v", p.Urgency, p.RushedAt)
	}

	if err := s.SaveStatus(ctx, p.ID, domain.StatusAccepted, new(0.9), nil); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetRawPost(ctx, p.ID)
	if err != nil || got.Status != domain.StatusAccepted || got.Urgency == nil || math.Abs(*got.Urgency-0.9) > 1e-6 {
		t.Fatalf("status %q, urgency %v, %v", got.Status, got.Urgency, err)
	}

	if err := s.SaveStatus(ctx, p.ID, domain.StatusRejected, nil, nil); err != nil {
		t.Fatal(err)
	}

	got, err = s.GetRawPost(ctx, p.ID)
	if err != nil || got.Status != domain.StatusRejected || got.Urgency != nil {
		t.Errorf("status %q, urgency %v, %v", got.Status, got.Urgency, err)
	}
}

func TestReclaimClearsUrgency(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()
	p := create(t, s, base, "https://a.example/1", 1)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'accepted', urgency = 0.9, rushed_at = now(), created_at = now() - interval '1 day' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}

	before, err := s.GetRawPost(ctx, p.ID)
	if err != nil || before.Urgency == nil || before.RushedAt == nil {
		t.Fatalf("before urgency %v, rushedAt %v, %v", before.Urgency, before.RushedAt, err)
	}

	got, ok, err := s.Reclaim(ctx, p.ID)
	if err != nil || !ok {
		t.Fatalf("reclaim ok %v, %v", ok, err)
	}

	if got.Urgency != nil || got.RushedAt != nil {
		t.Errorf("returned post kept urgency %v, rushedAt %v", got.Urgency, got.RushedAt)
	}

	var cleared bool
	if err := db.QueryRow(ctx, `SELECT urgency IS NULL AND rushed_at IS NULL FROM raw_posts WHERE id = $1`, p.ID).Scan(&cleared); err != nil || !cleared {
		t.Errorf("stored urgency and rushed_at not cleared: %v, %v", cleared, err)
	}
}

func TestClaimPeakSlot(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	posts := make([]string, 4)
	for i := range posts {
		posts[i] = create(t, s, base, fmt.Sprintf("https://a.example/%d", i), int64(i)).ID
	}

	claim := func(name, id string, limit int, want bool) {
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

	if got, err := s.GetRawPost(ctx, posts[2]); err != nil || got.RushedAt != nil {
		t.Errorf("refused post rushedAt %v, %v", got.RushedAt, err)
	}

	first, err := s.GetRawPost(ctx, posts[0])
	if err != nil || first.RushedAt == nil || time.Since(*first.RushedAt) > time.Minute {
		t.Fatalf("first rushedAt %v, %v", first.RushedAt, err)
	}

	claim("first again", posts[0], 2, true)

	if n := rushed(); n != 2 {
		t.Errorf("rushed after repeat = %d, want 2", n)
	}

	if again, err := s.GetRawPost(ctx, posts[0]); err != nil || again.RushedAt == nil || !again.RushedAt.Equal(*first.RushedAt) {
		t.Errorf("first again rushedAt %v want %v, %v", again.RushedAt, first.RushedAt, err)
	}

	claim("zero limit", posts[3], 0, false)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET rushed_at = date_trunc('day', now() AT TIME ZONE 'utc') AT TIME ZONE 'utc' - interval '1 hour' WHERE id = $1`, posts[0]); err != nil {
		t.Fatal(err)
	}

	claim("third after yesterday does not count", posts[2], 2, true)
	claim("fourth over the cap again", posts[3], 2, false)
}

func TestClaimPeakSlotConcurrent(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	const workers = 5

	posts := make([]string, workers)
	for i := range posts {
		posts[i] = create(t, s, base, fmt.Sprintf("https://a.example/%d", i), int64(i)).ID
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

func TestListUrgent(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	mk := func(url, status string, urgency *float64, retries int, fetched, created string) string {
		p := create(t, s, base, url, 1)
		if _, err := db.Exec(ctx, `
			UPDATE raw_posts
			SET status = $2, urgency = $3, retry_count = $4, fetched_at = now() - $5::interval, created_at = now() - $6::interval
			WHERE id = $1
			`, p.ID, status, urgency, retries, fetched, created); err != nil {
			t.Fatal(err)
		}

		return p.ID
	}

	high, low := 0.9, 0.5

	urgent := mk("https://a.example/urgent", domain.StatusAccepted, &high, 0, "1 hour", "1 hour")
	retried := mk("https://a.example/retried", domain.StatusFailed, &high, 3, "90 minutes", "90 minutes")
	mk("https://a.example/low", domain.StatusAccepted, &low, 0, "1 hour", "1 hour")
	mk("https://a.example/no-score", domain.StatusAccepted, nil, 0, "1 hour", "1 hour")
	mk("https://a.example/old", domain.StatusAccepted, &high, 0, "7 hours", "1 hour")
	mk("https://a.example/rejected", domain.StatusRejected, &high, 0, "1 hour", "1 hour")
	mk("https://a.example/exhausted", domain.StatusFailed, &high, 10, "1 hour", "1 hour")
	mk("https://a.example/fresh", domain.StatusAccepted, &high, 0, "1 minute", "1 minute")
	enriched := mk("https://a.example/enriched", domain.StatusAccepted, &high, 0, "1 hour", "1 hour")

	if _, err := db.Exec(ctx, `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content)
		SELECT source_id, url, lang, domain_id, 't', 's', 'c' FROM raw_posts WHERE id = $1
		`, enriched); err != nil {
		t.Fatal(err)
	}

	ids, err := s.ListUrgent(ctx, 20, 5*time.Minute, 6*time.Hour, 0.8, 10, 5)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{urgent, retried}; !slices.Equal(ids, want) {
		t.Errorf("got %v, want %v", ids, want)
	}
}

func TestListUrgentNewestFetchedFirst(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	// created_at runs the other way, so the order can only come from fetched_at.
	mk := func(url, fetched, created string) string {
		p := create(t, s, base, url, 1)
		if _, err := db.Exec(ctx, `
			UPDATE raw_posts
			SET status = 'accepted', urgency = 0.9, fetched_at = now() - $2::interval, created_at = now() - $3::interval
			WHERE id = $1
			`, p.ID, fetched, created); err != nil {
			t.Fatal(err)
		}

		return p.ID
	}

	older := mk("https://a.example/older", "3 hours", "10 minutes")
	newer := mk("https://a.example/newer", "1 hour", "2 hours")
	middle := mk("https://a.example/middle", "2 hours", "1 hour")

	ids, err := s.ListUrgent(ctx, 20, 5*time.Minute, 6*time.Hour, 0.8, 10, 5)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{newer, middle, older}; !slices.Equal(ids, want) {
		t.Errorf("got %v, want %v", ids, want)
	}

	ids, err = s.ListUrgent(ctx, 1, 5*time.Minute, 6*time.Hour, 0.8, 10, 5)
	if err != nil || !slices.Equal(ids, []string{newer}) {
		t.Errorf("limit 1: got %v, %v, want [%s]", ids, err, newer)
	}
}

func TestListUrgentThreshold(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	// 0.5 and 0.25 are exact in REAL, so the comparison has no rounding to hide behind.
	mk := func(url string, urgency float64) string {
		p := create(t, s, base, url, 1)
		if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'accepted', urgency = $2, fetched_at = now() - interval '1 hour', created_at = now() - interval '1 hour' WHERE id = $1`, p.ID, urgency); err != nil {
			t.Fatal(err)
		}

		return p.ID
	}

	at := mk("https://a.example/at", 0.5)
	mk("https://a.example/below", 0.25)

	ids, err := s.ListUrgent(ctx, 20, 5*time.Minute, 6*time.Hour, 0.5, 10, 5)
	if err != nil || !slices.Equal(ids, []string{at}) {
		t.Errorf("got %v, %v, want [%s]", ids, err, at)
	}
}

func TestListUrgentCapFull(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	mk := func(url string) string {
		p := create(t, s, base, url, 1)
		if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'accepted', urgency = 0.9, fetched_at = now() - interval '1 hour', created_at = now() - interval '1 hour' WHERE id = $1`, p.ID); err != nil {
			t.Fatal(err)
		}

		return p.ID
	}

	rush := func(id, at string) {
		if _, err := db.Exec(ctx, `UPDATE raw_posts SET rushed_at = `+at+` WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}

	const slots = 2

	holder := mk("https://a.example/holder")
	rush(holder, "now()")

	// A slot taken before today's UTC midnight does not count against the cap.
	yesterday := mk("https://a.example/yesterday")
	rush(yesterday, "date_trunc('day', now() AT TIME ZONE 'utc') AT TIME ZONE 'utc' - interval '1 hour'")

	fresh := mk("https://a.example/fresh")

	ids, err := s.ListUrgent(ctx, 20, 5*time.Minute, 6*time.Hour, 0.8, 10, slots)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{fresh, yesterday, holder}; !slices.Equal(sorted(ids), sorted(want)) {
		t.Errorf("one slot left: got %v, want %v", ids, want)
	}

	filler := mk("https://a.example/filler")
	rush(filler, "now()")

	ids, err = s.ListUrgent(ctx, 20, 5*time.Minute, 6*time.Hour, 0.8, 10, slots)
	if err != nil {
		t.Fatal(err)
	}

	// Cap full: only posts already holding today's slot are listed.
	if want := []string{filler, holder}; !slices.Equal(sorted(ids), sorted(want)) {
		t.Errorf("cap full: got %v, want %v", ids, want)
	}

	ids, err = s.ListUrgent(ctx, 20, 5*time.Minute, 6*time.Hour, 0.8, 10, 0)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{filler, holder}; !slices.Equal(sorted(ids), sorted(want)) {
		t.Errorf("zero slots: got %v, want %v", ids, want)
	}
}

func TestListUrgentFewestRetriesFirst(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	mk := func(url, status string, retries int, fetched string) string {
		p := create(t, s, base, url, 1)
		if _, err := db.Exec(ctx, `
			UPDATE raw_posts
			SET status = $2, urgency = 0.9, retry_count = $3, fetched_at = now() - $4::interval, created_at = now() - interval '5 hours'
			WHERE id = $1
			`, p.ID, status, retries, fetched); err != nil {
			t.Fatal(err)
		}

		return p.ID
	}

	failedNewest := mk("https://a.example/failed-newest", domain.StatusFailed, 3, "10 minutes")
	accepted := mk("https://a.example/accepted", domain.StatusAccepted, 0, "3 hours")
	retriedNewer := mk("https://a.example/retried-newer", domain.StatusFailed, 1, "30 minutes")
	retriedOlder := mk("https://a.example/retried-older", domain.StatusFailed, 1, "2 hours")

	ids, err := s.ListUrgent(ctx, 20, 5*time.Minute, 6*time.Hour, 0.8, 10, 5)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{accepted, retriedNewer, retriedOlder, failedNewest}; !slices.Equal(ids, want) {
		t.Errorf("got %v, want %v", ids, want)
	}
}

func sorted(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)

	return out
}

func TestSaveStatusDuplicate(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	o := create(t, s, base, "https://a.example/o", 1)
	waiting := create(t, s, base, "https://a.example/waiting", 1)

	if err := s.SaveStatus(ctx, waiting.ID, domain.StatusDuplicate, nil, &o.ID); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetRawPost(ctx, waiting.ID)
	if err != nil || got.Status != domain.StatusDuplicate || got.DuplicateOf == nil || *got.DuplicateOf != o.ID {
		t.Fatalf("status %q, duplicateOf %v, %v", got.Status, got.DuplicateOf, err)
	}

	if changes := changesOf(t, db, domain.ChangeDuplicate, waiting.ID); len(changes) != 0 {
		t.Errorf("original without a post recorded %+v", changes)
	}

	postID := addPost(t, db, domain.Post{SourceID: base.SourceID, DomainID: base.DomainID}, o.URL, []string{}, "0")
	d := create(t, s, base, "https://a.example/d", 1)

	if err := s.SaveStatus(ctx, d.ID, domain.StatusDuplicate, nil, &o.ID); err != nil {
		t.Fatal(err)
	}

	c := one(t, changesOf(t, db, domain.ChangeDuplicate, d.ID), "duplicate")
	if c.Op != domain.OpCreated || dataOf(t, c)["postId"] != postID {
		t.Errorf("op %s, postId %v, want %s %s", c.Op, dataOf(t, c)["postId"], domain.OpCreated, postID)
	}
}

func TestSaveStatusRepoints(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	x := create(t, s, base, "https://a.example/x", 1)
	o := create(t, s, base, "https://a.example/o", 1)
	d1 := create(t, s, base, "https://a.example/d1", 1)
	d2 := create(t, s, base, "https://a.example/d2", 1)

	// o was a post before a resync made it a duplicate.
	addPost(t, db, domain.Post{SourceID: base.SourceID, DomainID: base.DomainID}, o.URL, []string{}, "0")

	for _, d := range []domain.RawPost{d1, d2} {
		if err := s.SaveStatus(ctx, d.ID, domain.StatusDuplicate, nil, &o.ID); err != nil {
			t.Fatal(err)
		}
	}

	postID := addPost(t, db, domain.Post{SourceID: base.SourceID, DomainID: base.DomainID}, x.URL, []string{}, "0")

	if err := s.SaveStatus(ctx, o.ID, domain.StatusDuplicate, nil, &x.ID); err != nil {
		t.Fatal(err)
	}

	for _, d := range []domain.RawPost{d1, d2} {
		got, err := s.GetRawPost(ctx, d.ID)
		if err != nil || got.DuplicateOf == nil || *got.DuplicateOf != x.ID {
			t.Errorf("%s duplicateOf %v, %v, want %s", d.URL, got.DuplicateOf, err, x.ID)
		}

		changes := changesOf(t, db, domain.ChangeDuplicate, d.ID)
		if len(changes) != 2 || changes[0].Op != domain.OpCreated {
			t.Fatalf("%s changes %+v, want created then %s", d.URL, changes, domain.OpUpdated)
		}

		if c := changes[1]; c.Op != domain.OpUpdated || dataOf(t, c)["postId"] != postID {
			t.Errorf("%s op %s, postId %v, want %s %s", d.URL, c.Op, dataOf(t, c)["postId"], domain.OpUpdated, postID)
		}
	}

	if c := one(t, changesOf(t, db, domain.ChangeDuplicate, o.ID), "o"); c.Op != domain.OpCreated {
		t.Errorf("o op %s, want %s", c.Op, domain.OpCreated)
	}
}

func TestReclaimClearsDuplicateOf(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	o := create(t, s, base, "https://a.example/o", 1)
	d := create(t, s, base, "https://a.example/d", 1)

	if err := s.SaveStatus(ctx, d.ID, domain.StatusDuplicate, nil, &o.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET created_at = now() - interval '1 day' WHERE id = $1`, d.ID); err != nil {
		t.Fatal(err)
	}

	got, ok, err := s.Reclaim(ctx, d.ID)
	if err != nil || !ok || got.DuplicateOf != nil {
		t.Fatalf("reclaim ok %v, duplicateOf %v, %v", ok, got.DuplicateOf, err)
	}

	if got, err = s.GetRawPost(ctx, d.ID); err != nil || got.DuplicateOf != nil {
		t.Errorf("stored duplicateOf %v, %v", got.DuplicateOf, err)
	}
}

func TestSaveStatusResaveRecordsUpdated(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	o := create(t, s, base, "https://a.example/o", 1)
	d := create(t, s, base, "https://a.example/d", 1)
	addPost(t, db, domain.Post{SourceID: base.SourceID, DomainID: base.DomainID}, o.URL, []string{}, "0")

	for range 2 {
		if err := s.SaveStatus(ctx, d.ID, domain.StatusDuplicate, nil, &o.ID); err != nil {
			t.Fatal(err)
		}
	}

	changes := changesOf(t, db, domain.ChangeDuplicate, d.ID)
	if len(changes) != 2 || changes[0].Op != domain.OpCreated || changes[1].Op != domain.OpUpdated {
		t.Errorf("changes %+v, want created then updated", changes)
	}
}

func TestSaveStatusRepointRecordsCreated(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	x := create(t, s, base, "https://a.example/x", 1)
	o := create(t, s, base, "https://a.example/o", 1)
	d := create(t, s, base, "https://a.example/d", 1)

	if err := s.SaveStatus(ctx, d.ID, domain.StatusDuplicate, nil, &o.ID); err != nil {
		t.Fatal(err)
	}

	postID := addPost(t, db, domain.Post{SourceID: base.SourceID, DomainID: base.DomainID}, x.URL, []string{}, "0")

	if err := s.SaveStatus(ctx, o.ID, domain.StatusDuplicate, nil, &x.ID); err != nil {
		t.Fatal(err)
	}

	c := one(t, changesOf(t, db, domain.ChangeDuplicate, d.ID), "d")
	if c.Op != domain.OpCreated || dataOf(t, c)["postId"] != postID {
		t.Errorf("op %s, postId %v, want %s %s", c.Op, dataOf(t, c)["postId"], domain.OpCreated, postID)
	}
}

func TestFindDuplicateSkipsLegacyDuplicates(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	legacy := create(t, s, base, "https://a.example/legacy", 0b1111)
	p := create(t, s, base, "https://a.example/p", 0b1111)

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'duplicate' WHERE id = $1`, legacy.ID); err != nil {
		t.Fatal(err)
	}

	if id, found, err := s.FindDuplicate(ctx, p); err != nil || found {
		t.Errorf("matched an unresolved duplicate: %s, %v, %v", id, found, err)
	}
}

func TestBackfillDuplicates(t *testing.T) {
	db, s, base := rawPostDB(t)
	ctx := context.Background()

	o := create(t, s, base, "https://a.example/o", 0b111)
	d1 := create(t, s, base, "https://a.example/d1", 0b11111)
	// Five bits from o and three from d1, so only d1's new pointer leads to o.
	d2 := create(t, s, base, "https://a.example/d2", 0b1111110)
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
			t.Errorf("%s duplicateOf %v, %v, want %s", d.URL, deref(got.DuplicateOf), err, o.ID)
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
