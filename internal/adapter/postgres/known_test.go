package postgres_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

const (
	alfa           = "fiktiva_alfa"
	alfaInstrument = 910001
	alfaOrigin     = "https://lists.example/fiktiva-alfa"

	beta           = "fiktiva_beta"
	betaInstrument = 910002
	betaOrigin     = "https://lists.example/fiktiva-beta"

	release = "https://news.example/release"
	moved   = "https://news.example/moved"
)

type knownFixture struct {
	*testing.T
	db       *database.Database
	s        postgres.RawPostStore
	domainID string
	sourceID string
}

func newKnown(t *testing.T) *knownFixture {
	t.Helper()
	db := dbtest.New(t)
	f := &knownFixture{T: t, db: db, s: postgres.NewRawPostStore(db)}
	f.domainID = f.id(`INSERT INTO domains (base_url) VALUES ('https://news.example') RETURNING id`)
	f.sourceID = f.id(`INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', 'https://news.example/feed', true) RETURNING id`, f.domainID)
	f.exec(`INSERT INTO research_registry(digest,snapshot,expires_at) VALUES('fixture',
 '{"Observed":"2026-12-01T00:00:00Z","MaxAgeDays":30,"Issuers":[
 {"company":"fiktiva_alfa","name":"Fiktiva Alfa AB","ticker":"FALF","instrument":910001,"Origins":["https://lists.example/fiktiva-alfa"]},
 {"company":"fiktiva_beta","name":"Fiktiva Beta AB","ticker":"FBET","instrument":910002,"Origins":["https://lists.example/fiktiva-beta"]}]}',
 now()+interval '1 day')`)
	return f
}

func (f *knownFixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.db.Exec(f.Context(), sql, args...); err != nil {
		f.Fatal(err)
	}
}

func (f *knownFixture) id(sql string, args ...any) (out string) {
	f.Helper()
	if err := f.db.QueryRow(f.Context(), sql, args...).Scan(&out); err != nil {
		f.Fatal(err)
	}
	return out
}

func (f *knownFixture) count(sql string, args ...any) (n int) {
	f.Helper()
	if err := f.db.QueryRow(f.Context(), sql, args...).Scan(&n); err != nil {
		f.Fatal(err)
	}
	return n
}

// A raw post from the news feed. A published one also has its public post.
func (f *knownFixture) raw(url, status string) string {
	f.Helper()
	id := f.id(`INSERT INTO raw_posts (source_id, domain_id, url, lang, status, raw_content, content, fetched_at)
 SELECT $1, $2, $3, 'sv', $4, CASE WHEN has THEN '<html></html>' END,
 CASE WHEN has THEN '{"title":"Delårsrapport","content":"text","authors":[],"posted_at":"2026-12-20T08:00:00Z"}'::jsonb END,
 CASE WHEN has THEN now() END
 FROM (SELECT $4::text <> 'pending' AS has) c RETURNING id`, f.sourceID, f.domainID, url, status)
	if status == "published" {
		f.exec(`INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, raw_revision)
 VALUES ($1, $2, 'sv', $3, 'Delårsrapport', 'summary', 'text', 1)`, f.sourceID, url, f.domainID)
	}
	return id
}

// A collected research job that kept every address, with its links handed to intake.
func (f *knownFixture) job(company string, instrument int64, query string, urls ...string) string {
	f.Helper()
	store := discovery.NewStore(f.db)
	id, err := store.QueueResearch(f.Context(), discovery.Approval{Company: company, Instrument: instrument, Lang: "sv", Query: query})
	if err != nil {
		f.Fatal(err)
	}
	results, kept := make([]discovery.SearchResult, len(urls)), make([]int, len(urls))
	for i, u := range urls {
		results[i], kept[i] = discovery.SearchResult{URL: u}, i
	}
	if err := store.SaveResults(f.Context(), id, results); err != nil {
		f.Fatal(err)
	}
	if _, err := store.SaveKept(f.Context(), discovery.SearchItem{ID: id}, kept, urls); err != nil {
		f.Fatal(err)
	}
	intake := postgres.NewDiscoveredStore(f.db)
	for {
		_, found, err := intake.EnqueuePending(f.Context(), 7)
		if err != nil {
			f.Fatal(err)
		}
		if !found {
			return id
		}
	}
}

func (f *knownFixture) alfaList(urls ...string) string {
	f.Helper()
	return f.job(alfa, alfaInstrument, alfaOrigin, urls...)
}

func (f *knownFixture) betaList(urls ...string) string {
	f.Helper()
	return f.job(beta, betaInstrument, betaOrigin, urls...)
}

// Moves a job to an earlier day, so the same list can be queued again.
func (f *knownFixture) age(job, by string) {
	f.Helper()
	f.exec(`UPDATE discovery_search_queries SET created_at=now()-$2::interval, research_key=research_key||':'||id WHERE id=$1`, job, by)
}

// Lets the wait after a claim pass. It ends now, after every list made so far.
func (f *knownFixture) pass() {
	f.Helper()
	f.exec(`UPDATE known_releases SET next_attempt_at=now()`)
}

// Publishes the post again under its next revision.
func (f *knownFixture) resync(rawID string) {
	f.Helper()
	if _, ok, err := f.s.Reclaim(f.Context(), rawID, false); err != nil || !ok {
		f.Fatalf("resync: ok %v, err %v", ok, err)
	}
	f.exec(`UPDATE raw_posts SET status='published' WHERE id=$1`, rawID)
}

func (f *knownFixture) claim(rawID string) postgres.Known {
	f.Helper()
	k, ok, err := f.s.ClaimKnown(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	if !ok {
		f.Fatal("nothing claimed")
	}
	if k.Post.ID != rawID {
		f.Fatalf("claimed raw post %q, want %q", k.Post.ID, rawID)
	}
	return k
}

func (f *knownFixture) none() {
	f.Helper()
	k, ok, err := f.s.ClaimKnown(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	if ok {
		f.Fatalf("claimed %s revision %d for %s, want nothing", k.Post.URL, k.Post.Revision, k.Target.Company)
	}
}

var published = time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

func (f *knownFixture) archive(k postgres.Known) bool {
	f.Helper()
	k.Post.Title, k.Post.PostedAt = "Delårsrapport", &published
	ok, err := f.s.ArchiveKnown(f.Context(), k, "body text", "digest", map[string]any{"kind": "report"})
	if err != nil {
		f.Fatal(err)
	}
	return ok
}

func (f *knownFixture) documents() int {
	f.Helper()
	return f.count(`SELECT count(*) FROM research_documents`)
}

func (f *knownFixture) news() string {
	f.Helper()
	return f.id(`SELECT jsonb_build_object(
 'raw',(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM raw_posts r),
 'posts',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM posts p))::text`)
}

func (f *knownFixture) delay(k postgres.Known) {
	f.Helper()
	if err := f.s.DelayKnown(f.Context(), k); err != nil {
		f.Fatal(err)
	}
}

// Moves the next attempt closer, as if the time had passed.
func (f *knownFixture) wait(by string) {
	f.Helper()
	f.exec(`UPDATE known_releases SET next_attempt_at=next_attempt_at-$1::interval`, by)
}

func TestDelayKnown(t *testing.T) {
	t.Run("gives the attempt back and waits an hour", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		k := f.claim(raw)
		before := f.news()

		f.delay(k)

		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND attempts=0 AND failed IS NULL`, raw); n != 1 {
			t.Error("the attempt was not given back")
		}
		f.none()
		f.wait("59 minutes")
		f.none()
		f.wait("1 minute")
		f.claim(raw)
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND attempts=1`, raw); n != 1 {
			t.Error("the next claim did not count an attempt")
		}
		if after := f.news(); after != before {
			t.Errorf("news changed\nbefore %s\nafter  %s", before, after)
		}
	})

	t.Run("many delays never fail the release", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		for range 6 {
			f.delay(f.claim(raw))
			f.pass()
		}
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND attempts=0 AND failed IS NULL`, raw); n != 1 {
			t.Error("delays used up attempts")
		}

		// Attempts that are not given back still end it.
		for range 3 {
			f.claim(raw)
			f.pass()
		}
		f.none()
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND attempts=3 AND failed IS NOT NULL`, raw); n != 1 {
			t.Error("three attempts did not end as failed")
		}
	})

	t.Run("delay of the third attempt leaves one more", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		for range 2 {
			f.claim(raw)
			f.pass()
		}
		f.delay(f.claim(raw))
		f.pass()
		f.claim(raw)
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND attempts=3 AND failed IS NULL`, raw); n != 1 {
			t.Error("the delay did not give back exactly one attempt")
		}
	})

	t.Run("only the claimed row changes", func(t *testing.T) {
		f := newKnown(t)
		const other = "https://news.example/other"
		raw := f.raw(release, "published")
		f.raw(other, "published")
		f.alfaList(release, other)

		var claims []postgres.Known
		for range 2 {
			k, ok, err := f.s.ClaimKnown(t.Context())
			if err != nil || !ok {
				t.Fatalf("claim: ok %v, err %v", ok, err)
			}
			claims = append(claims, k)
		}
		f.resync(raw)
		claims = append(claims, f.claim(raw))
		f.betaList(release)
		claims = append(claims, f.claim(raw))
		if k := claims[3]; k.Target.Company != beta || claims[2].Post.Revision != 2 {
			t.Fatalf("claimed revision %d and then for %q", claims[2].Post.Revision, k.Target.Company)
		}

		instruments := map[string]int64{alfa: alfaInstrument, beta: betaInstrument}
		for _, k := range claims {
			key := []any{instruments[k.Target.Company], k.Post.ID, k.Post.Revision}
			others := func() string {
				return f.id(`SELECT jsonb_agg(to_jsonb(k) ORDER BY k.instrument_id,k.raw_id,k.revision)::text FROM known_releases k
 WHERE (k.instrument_id,k.raw_id,k.revision)<>($1::bigint,$2::uuid,$3::bigint)`, key...)
			}
			before := others()

			f.delay(k)

			if after := others(); after != before {
				t.Errorf("delay of %v changed another row\nbefore %s\nafter  %s", key, before, after)
			}
			if n := f.count(`SELECT count(*) FROM known_releases k WHERE (k.instrument_id,k.raw_id,k.revision)=($1::bigint,$2::uuid,$3::bigint)
 AND attempts=0 AND next_attempt_at>now()+interval '59 minutes' AND next_attempt_at<=now()+interval '1 hour'`, key...); n != 1 {
				t.Errorf("%v was not delayed", key)
			}
		}
	})
}

func TestKnownReleases(t *testing.T) {
	t.Run("nothing collected", func(t *testing.T) {
		f := newKnown(t)
		f.raw(release, "published")
		f.none()
	})

	t.Run("empty list", func(t *testing.T) {
		f := newKnown(t)
		f.raw(release, "published")
		f.alfaList()
		f.none()
	})

	for _, status := range []string{"published", "rejected", "duplicate", "failed", "missing", "extracted", "accepted"} {
		t.Run(status+" raw post is claimed", func(t *testing.T) {
			f := newKnown(t)
			raw := f.raw(release, status)
			f.alfaList(release)
			if k := f.claim(raw); k.Post.Status != status {
				t.Errorf("status %q, want %q", k.Post.Status, status)
			}
		})
	}

	t.Run("pending raw post waits for the news flow", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "pending")
		f.alfaList(release)
		f.none()
		f.exec(`UPDATE raw_posts SET status='rejected' WHERE id=$1`, raw)
		f.claim(raw)
	})

	t.Run("claim carries the list, the post and the target", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		list := f.alfaList(release)
		k := f.claim(raw)
		if k.QueryID != list {
			t.Errorf("query %q, want %q", k.QueryID, list)
		}
		if k.Post.URL != release || k.Post.DomainID != f.domainID || k.Post.Revision != 1 {
			t.Errorf("post %+v", k.Post)
		}
		if k.Target.Company != alfa || !k.Target.List || !slices.Equal(k.Target.Origins, []string{alfaOrigin}) {
			t.Errorf("target %+v", k.Target)
		}
	})

	t.Run("found by the address it was redirected from", func(t *testing.T) {
		f := newKnown(t)
		parent := f.raw("https://news.example/parent", "published")
		link := f.id(`INSERT INTO discovery_posts (url, from_post_id, status)
 SELECT $1, p.id, 'accepted' FROM posts p JOIN raw_posts r ON r.url=p.url WHERE r.id=$2 RETURNING id`, release, parent)
		raw := f.raw(moved, "published")
		f.exec(`UPDATE raw_posts SET discovery_post_id=$2 WHERE id=$1`, raw, link)
		f.alfaList(release)
		if k := f.claim(raw); k.Post.URL != moved {
			t.Errorf("url %q, want the stored %q", k.Post.URL, moved)
		}
		f.none()
	})

	t.Run("two addresses of one post give one claim", func(t *testing.T) {
		f := newKnown(t)
		parent := f.raw("https://news.example/parent", "published")
		link := f.id(`INSERT INTO discovery_posts (url, from_post_id, status)
 SELECT $1, p.id, 'accepted' FROM posts p JOIN raw_posts r ON r.url=p.url WHERE r.id=$2 RETURNING id`, release, parent)
		raw := f.raw(moved, "published")
		f.exec(`UPDATE raw_posts SET discovery_post_id=$2 WHERE id=$1`, raw, link)
		f.alfaList(release, moved)
		f.claim(raw)
		f.none()
	})

	t.Run("post ingested by a list of the same instrument is skipped", func(t *testing.T) {
		for _, status := range []string{"rejected", "failed", "missing", "extracted", "accepted", "published"} {
			t.Run(status, func(t *testing.T) {
				f := newKnown(t)
				f.alfaList(release)
				raw := f.id(`SELECT id FROM raw_posts WHERE url=$1`, release)
				f.exec(`UPDATE raw_posts SET status=$2 WHERE id=$1`, raw, status)
				f.none()

				// Another issuer's list has not read it.
				f.betaList(release)
				if k := f.claim(raw); k.Target.Company != beta {
					t.Errorf("claimed for %q, want %q", k.Target.Company, beta)
				}
				f.none()
			})
		}
	})

	t.Run("list's own post that redirects to a stored post is claimed", func(t *testing.T) {
		f := newKnown(t)
		stored := f.raw(moved, "published")
		list := f.alfaList(release)
		own, err := f.s.GetRawPost(t.Context(), f.id(`SELECT id FROM raw_posts WHERE url=$1`, release))
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := f.s.MoveURL(t.Context(), own, moved); err != nil || ok {
			t.Fatalf("move to a stored address: moved %v, err %v", ok, err)
		}
		f.exec(`UPDATE raw_posts SET status='duplicate' WHERE id=$1`, own.ID)
		before := f.news()

		k := f.claim(own.ID)
		if k.QueryID != list || k.Post.URL != release {
			t.Errorf("claimed %q for query %q, want %q for %q", k.Post.URL, k.QueryID, release, list)
		}
		if !f.archive(k) {
			t.Fatal("not archived")
		}
		if n := f.count(`SELECT count(*) FROM research_documents WHERE raw_id=$1`, own.ID); n != 1 {
			t.Errorf("documents on the list's own post = %d, want 1", n)
		}
		if n := f.count(`SELECT count(*) FROM research_documents WHERE raw_id=$1`, stored); n != 0 {
			t.Errorf("documents on the stored post = %d, want 0", n)
		}
		if after := f.news(); after != before {
			t.Errorf("news changed\nbefore %s\nafter  %s", before, after)
		}
		f.pass()
		f.none()
	})

	t.Run("newest list wins", func(t *testing.T) {
		for name, newestLast := range map[string]bool{"queued last": true, "queued first": false} {
			t.Run(name, func(t *testing.T) {
				f := newKnown(t)
				raw := f.raw(release, "published")
				first := f.alfaList(release)
				f.age(first, "1 day")
				second := f.alfaList(release)
				want := second
				if !newestLast {
					f.age(second, "2 days")
					want = first
				}
				if k := f.claim(raw); k.QueryID != want {
					t.Errorf("query %q, want the newest %q", k.QueryID, want)
				}
				f.none()
			})
		}
	})

	t.Run("post ingested by a text search of the same instrument is claimed", func(t *testing.T) {
		f := newKnown(t)
		f.job(alfa, alfaInstrument, "Fiktiva Alfa AB nyemission", release)
		raw := f.id(`SELECT id FROM raw_posts WHERE url=$1`, release)
		f.exec(`UPDATE raw_posts SET status='rejected' WHERE id=$1`, raw)
		f.none()
		list := f.alfaList(release)
		if k := f.claim(raw); k.QueryID != list {
			t.Errorf("query %q, want the list %q", k.QueryID, list)
		}
	})

	t.Run("blocked company is skipped", func(t *testing.T) {
		for name, block := range map[string]string{
			"disabled":            `INSERT INTO entities(key,name,kind,status,enabled) VALUES ('fiktiva_alfa','Fiktiva Alfa','company','active',false)`,
			"not a company":       `INSERT INTO entities(key,name,kind,status) VALUES ('fiktiva_alfa','Fiktiva Alfa','product','active')`,
			"alias of a disabled": `WITH e AS (INSERT INTO entities(key,name,kind,status,enabled) VALUES ('fiktiva_koncern','Fiktiva Koncern','company','active',false) RETURNING key) INSERT INTO entity_aliases(alias,key) SELECT 'fiktiva_alfa',key FROM e`,
		} {
			t.Run(name, func(t *testing.T) {
				f := newKnown(t)
				raw := f.raw(release, "published")
				f.alfaList(release)
				f.exec(block)
				f.none()
				f.exec(`UPDATE entities SET enabled=true, kind='company'`)
				f.claim(raw)
			})
		}
	})

	t.Run("list older than 7 days is skipped", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		list := f.alfaList(release)
		f.exec(`UPDATE discovery_search_queries SET created_at=now()-interval '7 days 1 minute' WHERE id=$1`, list)
		f.none()
		f.exec(`UPDATE discovery_search_queries SET created_at=now()-interval '6 days 23 hours' WHERE id=$1`, list)
		f.claim(raw)
	})

	t.Run("second claim within 10 minutes finds nothing", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		f.claim(raw)
		f.none()
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND instrument_id=$2 AND revision=1 AND attempts=1
 AND next_attempt_at > now()+interval '9 minutes' AND next_attempt_at <= now()+interval '10 minutes'`, raw, int64(alfaInstrument)); n != 1 {
			t.Error("the claim did not count one attempt and wait 10 minutes")
		}
		f.pass()
		f.claim(raw)
		f.none()
	})

	t.Run("fourth claim finds nothing and failed is set", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		for range 3 {
			f.claim(raw)
			// The latest attempt may still be running.
			f.none()
			if n := f.count(`SELECT count(*) FROM known_releases WHERE failed IS NOT NULL`); n != 0 {
				t.Fatal("failed before the third attempt ended")
			}
			f.pass()
		}
		f.none()
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND attempts=3 AND failed IS NOT NULL`, raw); n != 1 {
			t.Error("three attempts did not end as failed")
		}
	})

	t.Run("FailKnown stops further claims at once", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		k := f.claim(raw)
		before := f.news()
		if err := f.s.FailKnown(t.Context(), k, "unusable text"); err != nil {
			t.Fatal(err)
		}
		if reason := f.id(`SELECT failed FROM known_releases WHERE raw_id=$1`, raw); reason != "unusable text" {
			t.Errorf("failed %q", reason)
		}
		f.pass()
		f.none()
		if after := f.news(); after != before {
			t.Errorf("news changed\nbefore %s\nafter  %s", before, after)
		}
	})

	t.Run("FailKnown leaves another issuer's claim", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		k := f.claim(raw)
		f.betaList(release)
		if err := f.s.FailKnown(t.Context(), k, "unusable text"); err != nil {
			t.Fatal(err)
		}
		if k := f.claim(raw); k.Target.Company != beta {
			t.Errorf("claimed for %q, want %q", k.Target.Company, beta)
		}
	})

	t.Run("new revision after a resync is claimed again", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		if err := f.s.FailKnown(t.Context(), f.claim(raw), "unusable text"); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := f.s.Reclaim(t.Context(), raw, false); err != nil || !ok {
			t.Fatalf("resync: ok %v, err %v", ok, err)
		}
		f.none()
		f.exec(`UPDATE raw_posts SET status='published' WHERE id=$1`, raw)
		if k := f.claim(raw); k.Post.Revision != 2 {
			t.Errorf("revision %d, want 2", k.Post.Revision)
		}
	})

	t.Run("new revision of an archived post is claimed again", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		if !f.archive(f.claim(raw)) {
			t.Fatal("not archived")
		}
		// Without the wait, only the document can hold the claim back.
		f.pass()
		f.none()
		f.resync(raw)
		if k := f.claim(raw); k.Post.Revision != 2 {
			t.Errorf("revision %d, want 2", k.Post.Revision)
		}
	})

	t.Run("archived on the third attempt is not failed", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		f.claim(raw)
		f.pass()
		f.claim(raw)
		f.pass()
		if !f.archive(f.claim(raw)) {
			t.Fatal("not archived")
		}
		f.pass()
		f.none()
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND attempts=3 AND failed IS NULL`, raw); n != 1 {
			t.Error("an archived release was failed")
		}
	})

	t.Run("third attempt fails when another issuer has the document", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		f.claim(raw)
		f.pass()
		f.claim(raw)
		f.pass()
		f.claim(raw)
		f.betaList(release)
		k := f.claim(raw)
		if k.Target.Company != beta || !f.archive(k) {
			t.Fatalf("not archived for %q", k.Target.Company)
		}
		f.pass()
		f.none()
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND instrument_id=$2 AND attempts=3 AND failed IS NOT NULL`, raw, int64(alfaInstrument)); n != 1 {
			t.Error("another issuer's document kept the release from failing")
		}
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND instrument_id=$2 AND failed IS NULL`, raw, int64(betaInstrument)); n != 1 {
			t.Error("the issuer with the document was failed")
		}
	})

	t.Run("FailKnown for an old revision leaves the new one", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		slow := f.claim(raw)
		f.resync(raw)
		if k := f.claim(raw); k.Post.Revision != 2 {
			t.Fatalf("revision %d, want 2", k.Post.Revision)
		}
		if err := f.s.FailKnown(t.Context(), slow, "unusable text"); err != nil {
			t.Fatal(err)
		}
		if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND (revision=1)=(failed IS NOT NULL)`, raw); n != 2 {
			t.Error("want only revision 1 failed")
		}
		f.pass()
		if k := f.claim(raw); k.Post.Revision != 2 {
			t.Errorf("revision %d, want 2", k.Post.Revision)
		}
	})

	t.Run("ArchiveKnown writes the document of the list", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		list := f.alfaList(release)
		if !f.archive(f.claim(raw)) {
			t.Fatal("not archived")
		}
		if n := f.count(`SELECT count(*) FROM research_documents WHERE raw_id=$1 AND revision=1 AND query_id=$2 AND domain_id=$3
 AND url=$4 AND title='Delårsrapport' AND published_at=$5 AND body='body text' AND digest='digest' AND evidence='{"kind":"report"}'`,
			raw, list, f.domainID, release, published); n != 1 {
			t.Errorf("document %s", f.id(`SELECT coalesce(jsonb_agg(to_jsonb(d)),'[]')::text FROM research_documents d`))
		}
		f.pass()
		f.none()
	})

	t.Run("raw and public posts are unchanged", func(t *testing.T) {
		for _, status := range []string{"published", "rejected", "accepted"} {
			t.Run(status, func(t *testing.T) {
				f := newKnown(t)
				raw := f.raw(release, status)
				f.alfaList(release)
				before := f.news()
				k := f.claim(raw)
				if after := f.news(); after != before {
					t.Fatalf("claim changed the news\nbefore %s\nafter  %s", before, after)
				}
				if !f.archive(k) {
					t.Fatal("not archived")
				}
				if after := f.news(); after != before {
					t.Errorf("archive changed the news\nbefore %s\nafter  %s", before, after)
				}
			})
		}
	})

	t.Run("ArchiveKnown writes nothing when the revision changed", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		f.alfaList(release)
		k := f.claim(raw)
		if _, ok, err := f.s.Reclaim(t.Context(), raw, false); err != nil || !ok {
			t.Fatalf("resync: ok %v, err %v", ok, err)
		}
		f.exec(`UPDATE raw_posts SET status='published' WHERE id=$1`, raw)
		before := f.news()
		if f.archive(k) {
			t.Error("archived an old revision")
		}
		if n := f.documents(); n != 0 {
			t.Errorf("documents = %d, want 0", n)
		}
		if after := f.news(); after != before {
			t.Errorf("news changed\nbefore %s\nafter  %s", before, after)
		}
	})

	t.Run("ArchiveKnown returns false when another issuer has the document", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "published")
		list := f.alfaList(release)
		first := f.claim(raw)
		f.betaList(release)
		second := f.claim(raw)
		if first.Target.Company != alfa || second.Target.Company != beta {
			t.Fatalf("claimed for %q and %q", first.Target.Company, second.Target.Company)
		}
		if !f.archive(first) {
			t.Fatal("first not archived")
		}
		if f.archive(second) {
			t.Error("second archived the same post")
		}
		if owner := f.id(`SELECT query_id FROM research_documents WHERE raw_id=$1`, raw); owner != list {
			t.Errorf("document owned by %q, want %q", owner, list)
		}
		f.pass()
		f.none()
	})

	t.Run("second list finds the post behind a duplicate link", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "rejected")
		first := f.alfaList(release)
		if status := f.id(`SELECT status FROM discovery_posts WHERE url=$1`, release); status != "duplicate" {
			t.Fatalf("link %q, want duplicate", status)
		}
		f.age(first, "8 days")
		f.none()
		second := f.alfaList(release)
		if k := f.claim(raw); k.QueryID != second {
			t.Errorf("query %q, want the second list %q", k.QueryID, second)
		}
	})

	t.Run("second list does not read an archived document again", func(t *testing.T) {
		f := newKnown(t)
		raw := f.raw(release, "rejected")
		first := f.alfaList(release)
		if !f.archive(f.claim(raw)) {
			t.Fatal("not archived")
		}
		f.age(first, "1 day")
		f.alfaList(release)
		f.pass()
		f.none()
		if n := f.documents(); n != 1 {
			t.Errorf("documents = %d, want 1", n)
		}
	})

	t.Run("concurrent claims never return the same row", func(t *testing.T) {
		f := newKnown(t)
		var urls, want []string
		for i := range 20 {
			url := release + "/" + string(rune('a'+i))
			urls, want = append(urls, url), append(want, f.raw(url, "accepted"))
		}
		slices.Sort(want)
		f.alfaList(urls...)

		// The first round inserts the rows and the second updates them.
		for round := range 2 {
			if got := f.race(len(urls)); !slices.Equal(got, want) {
				t.Fatalf("round %d claimed %d posts, want each of %d once: %v", round, len(got), len(want), got)
			}
			f.pass()
		}
	})
}

// Eight workers claim until nothing is left. The posts they got are sorted.
func (f *knownFixture) race(posts int) (got []string) {
	f.Helper()
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			for range posts + 1 {
				k, ok, err := f.s.ClaimKnown(f.Context())
				if err != nil {
					f.Errorf("err claim: %v", err)
					return
				}
				if !ok {
					return
				}
				mu.Lock()
				got = append(got, k.Post.ID)
				mu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	slices.Sort(got)
	return got
}

// The known value that a worker sees for the list's one address.
func (f *knownFixture) wantStatus(list, known string, archived bool) {
	f.Helper()
	store := discovery.NewStore(f.db)
	raw, err := store.ResearchStatus(f.Context(), list)
	if err != nil {
		f.Fatal(err)
	}
	var status struct {
		Intake []struct {
			Known    string
			Archived bool
		}
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		f.Fatal(err)
	}
	if len(status.Intake) != 1 || status.Intake[0].Known != known || status.Intake[0].Archived != archived {
		f.Errorf("status %+v, want known %q and archived %v", status.Intake, known, archived)
	}
}

func (f *knownFixture) wantAttempts(raw string, attempts int, failed bool) {
	f.Helper()
	if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1 AND instrument_id=$2 AND attempts=$3 AND (failed IS NOT NULL)=$4`,
		raw, int64(alfaInstrument), attempts, failed); n != 1 {
		f.Errorf("row %s, want %d attempts and failed %v", f.id(`SELECT coalesce(jsonb_agg(to_jsonb(k)),'[]')::text FROM known_releases k WHERE raw_id=$1`, raw), attempts, failed)
	}
}

// firstList is a published release on a list from yesterday.
func firstList(t *testing.T) (f *knownFixture, raw, first string) {
	t.Helper()
	f = newKnown(t)
	raw = f.raw(release, "published")
	first = f.alfaList(release)
	f.age(first, "1 day")
	return f, raw, first
}

func TestKnownLaterList(t *testing.T) {
	type failure struct {
		name string
		end  func(f *knownFixture, raw string)
	}
	failures := []failure{
		{"three attempts", func(f *knownFixture, raw string) {
			f.Helper()
			for range 3 {
				f.claim(raw)
				f.pass()
			}
			f.none()
		}},
		{"unusable at once", func(f *knownFixture, raw string) {
			f.Helper()
			if err := f.s.FailKnown(f.Context(), f.claim(raw), "unusable text"); err != nil {
				f.Fatal(err)
			}
			f.pass()
		}},
	}

	for _, c := range failures {
		t.Run("starts over after "+c.name, func(t *testing.T) {
			f, raw, _ := firstList(t)
			c.end(f, raw)

			later := f.alfaList(release)
			f.wantStatus(later, "pending", false)
			for n := range 3 {
				if k := f.claim(raw); k.QueryID != later {
					t.Errorf("claimed for %q, want the later list %q", k.QueryID, later)
				}
				f.wantAttempts(raw, n+1, false)
				if n := f.count(`SELECT count(*) FROM known_releases WHERE raw_id=$1
 AND next_attempt_at>now()+interval '9 minutes' AND next_attempt_at<=now()+interval '10 minutes'`, raw); n != 1 {
					t.Error("the next attempt is not ten minutes ahead")
				}
				f.wantStatus(later, "pending", false)
				f.none()
				f.pass()
				if n < 2 {
					f.wantStatus(later, "pending", false)
				}
			}
		})

		for _, again := range failures {
			t.Run("failed for both lists after "+c.name+" and then "+again.name, func(t *testing.T) {
				f, raw, first := firstList(t)
				c.end(f, raw)
				later := f.alfaList(release)
				again.end(f, raw)

				for range 3 {
					f.wantStatus(first, "failed", false)
					f.wantStatus(later, "failed", false)
					f.none()
					f.pass()
				}
			})
		}

		t.Run("list from before the failure stays failed after "+c.name, func(t *testing.T) {
			f, raw, first := firstList(t)
			c.end(f, raw)
			for range 2 {
				f.wantStatus(first, "failed", false)
				f.none()
				f.pass()
			}
		})
	}

	t.Run("list made during the wait does not start over", func(t *testing.T) {
		f, raw, _ := firstList(t)
		if err := f.s.FailKnown(t.Context(), f.claim(raw), "unusable text"); err != nil {
			t.Fatal(err)
		}
		during := f.alfaList(release)
		for range 2 {
			f.wantStatus(during, "failed", false)
			f.none()
			f.pass()
		}
	})

	for n := 1; n <= 2; n++ {
		t.Run(fmt.Sprintf("older list keeps the count after %d attempts", n), func(t *testing.T) {
			f, raw, first := firstList(t)
			for range n {
				f.claim(raw)
				f.pass()
			}
			f.wantStatus(first, "pending", false)
			if k := f.claim(raw); k.QueryID != first {
				t.Errorf("claimed for %q, want %q", k.QueryID, first)
			}
			f.wantAttempts(raw, n+1, false)
		})
	}

	for n := 1; n <= 3; n++ {
		t.Run(fmt.Sprintf("starts over when the first list expired after %d attempts", n), func(t *testing.T) {
			f, raw, first := firstList(t)
			for range n {
				f.claim(raw)
				f.pass()
			}
			f.age(first, "8 days")
			// Nothing has marked the row, even after the third attempt.
			f.wantAttempts(raw, n, false)

			later := f.alfaList(release)
			f.wantStatus(later, "pending", false)
			for n := range 3 {
				f.claim(raw)
				f.wantAttempts(raw, n+1, false)
				f.pass()
			}
			f.none()
			f.wantStatus(later, "failed", false)
		})
	}

	for _, c := range failures {
		t.Run("delay after starting over from "+c.name, func(t *testing.T) {
			f, raw, _ := firstList(t)
			c.end(f, raw)
			later := f.alfaList(release)

			f.delay(f.claim(raw))
			f.wantAttempts(raw, 0, false)
			f.wantStatus(later, "pending", false)
			f.none()
			f.wait("59 minutes")
			f.none()
			f.wait("1 minute")
			f.wantStatus(later, "pending", false)
			f.claim(raw)
			f.wantAttempts(raw, 1, false)
		})
	}

	for _, c := range []struct {
		name  string
		apply func(f *knownFixture, raw string)
		// Another issuer's document ends it too, but is no evidence here.
		known    string
		archived bool
	}{
		{"archived by the first list", func(f *knownFixture, raw string) {
			if !f.archive(f.claim(raw)) {
				f.Fatal("not archived")
			}
		}, "", true},
		{"archived although failed", func(f *knownFixture, raw string) {
			k := f.claim(raw)
			if err := f.s.FailKnown(f.Context(), k, "unusable text"); err != nil {
				f.Fatal(err)
			}
			if !f.archive(k) {
				f.Fatal("not archived")
			}
		}, "", true},
		{"archived after starting over", func(f *knownFixture, raw string) {
			failures[0].end(f, raw)
			second := f.alfaList(release)
			if !f.archive(f.claim(raw)) {
				f.Fatal("not archived")
			}
			f.age(second, "1 hour")
		}, "", true},
		{"failed here and archived for another issuer", func(f *knownFixture, raw string) {
			failures[0].end(f, raw)
			f.betaList(release)
			if k := f.claim(raw); k.Target.Company != beta || !f.archive(k) {
				f.Fatalf("not archived for %q", k.Target.Company)
			}
		}, "failed", false},
	} {
		t.Run("never read again when "+c.name, func(t *testing.T) {
			f, raw, _ := firstList(t)
			c.apply(f, raw)
			f.pass()
			later := f.alfaList(release)
			for range 2 {
				f.wantStatus(later, c.known, c.archived)
				f.none()
				f.pass()
			}
			if n := f.documents(); n != 1 {
				t.Errorf("documents = %d, want 1", n)
			}
		})
	}

	t.Run("concurrent workers start each release over once", func(t *testing.T) {
		f := newKnown(t)
		var urls, want []string
		for i := range 20 {
			url := release + "/" + string(rune('a'+i))
			urls, want = append(urls, url), append(want, f.raw(url, "accepted"))
		}
		slices.Sort(want)
		f.age(f.alfaList(urls...), "1 day")
		f.exec(`INSERT INTO known_releases(instrument_id,raw_id,revision,attempts,next_attempt_at,failed)
 SELECT $1,id,revision,3,now(),'three attempts without a document' FROM raw_posts`, int64(alfaInstrument))
		f.alfaList(urls...)

		for round := 1; round <= 2; round++ {
			if got := f.race(len(urls)); !slices.Equal(got, want) {
				t.Fatalf("round %d claimed %d posts, want each of %d once: %v", round, len(got), len(want), got)
			}
			if n := f.count(`SELECT count(*) FROM known_releases WHERE attempts=$1 AND failed IS NULL`, round); n != len(want) {
				t.Errorf("round %d: %d rows with %d attempts, want %d", round, n, round, len(want))
			}
			f.pass()
		}
	})
}
