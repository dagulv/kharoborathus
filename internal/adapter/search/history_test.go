package discovery

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

// pagedJob is a research job for qbim. Its export holds what archiveDocument lists on it.
func pagedJob(t *testing.T, db *database.Database, query string, instrument int64) (id string) {
	t.Helper()
	exec(t, db, `INSERT INTO domains(base_url) VALUES('https://tradevenue.se'),('https://mfn.se'),('https://blocked.example') ON CONFLICT DO NOTHING`)
	if err := db.QueryRow(t.Context(), `INSERT INTO discovery_search_queries(normalized_entity,action,query,research_key,instrument_id,research_lang,result)
 VALUES('qbim','depth',$1::text,$1::text,$2,'sv','{"urls":[]}') RETURNING id`, query, instrument).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type archivedDoc struct {
	URL, Base, Body, Evidence string
	Published                 time.Time
}

// archiveDocument saves a document found by origin and lists its URL on the job.
func archiveDocument(t *testing.T, db *database.Database, job, origin string, d archivedDoc) {
	t.Helper()
	if d.Base == "" {
		d.Base = "https://tradevenue.se"
	}
	if d.Body == "" {
		d.Body = "QBIM"
	}
	if d.Evidence == "" {
		d.Evidence = `{"kind":"announcement","quotes":[],"relations":[]}`
	}
	exec(t, db, `UPDATE discovery_search_queries SET result=jsonb_set(result,'{urls}',result->'urls'||to_jsonb($2::text)) WHERE id=$1`, job, d.URL)
	exec(t, db, `WITH d AS (INSERT INTO discovery_posts(url,discovery_search_query_id) VALUES($1,$2) RETURNING id),
 r AS (INSERT INTO raw_posts(url,domain_id,lang,status,discovery_post_id)
  SELECT $1,o.id,'sv','rejected',d.id FROM domains o, d WHERE o.base_url=$3 RETURNING id,revision,url,domain_id)
 INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT id,revision,$2,domain_id,url,'QBIM',$4,$5,repeat('a',64),$6::jsonb FROM r`,
		d.URL, origin, d.Base, d.Published, d.Body, d.Evidence)
}

type historyPage struct {
	Total     *int
	Documents []struct {
		URL      string
		Evidence struct {
			Quotes    []string
			Relations []map[string]any
		}
	}
}

func readHistory(t *testing.T, s Store, job string, offset int) (json.RawMessage, historyPage) {
	t.Helper()
	raw, err := s.History(t.Context(), job, offset)
	if err != nil {
		t.Fatalf("offset %d: %v", offset, err)
	}
	var p historyPage
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	// An empty page is a list, not null.
	if p.Total == nil || p.Documents == nil {
		t.Fatalf("offset %d: total or documents missing: %.300s", offset, raw)
	}
	return raw, p
}

func pageURLs(p historyPage) (urls []string) {
	for _, d := range p.Documents {
		urls = append(urls, d.URL)
	}
	return urls
}

func TestHistoryPages(t *testing.T) {
	db := testDB(t)
	s := NewStore(db)
	exec(t, db, `INSERT INTO research_registry(digest,snapshot,expires_at) VALUES('fixture',
 '{"Observed":"2026-12-01T00:00:00Z","MaxAgeDays":30,"Issuers":[{"company":"qbim","name":"QBIM AB","ticker":"QBIM","instrument":2592,"Origins":["https://mfn.se/beq/a/qbim"]}]}',
 now()+interval '1 day')`)
	job := pagedJob(t, db, "news", 2592)
	newest := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	const role = `{"kind":"announcement","quotes":[],"relations":[{"from":"Anna Test","to":"QBIM","type":"employed_by","quote":"q"}]}`
	for i := range 23 {
		d := archivedDoc{URL: fmt.Sprintf("https://tradevenue.se/%02d", i), Published: newest.AddDate(0, 0, -i)}
		switch {
		case i == 0:
			d.Evidence = role
		// Same day and length across the first page boundary.
		case i >= 8 && i <= 12:
			d.Published = newest.AddDate(0, 0, -8)
		// Same day, so the longer body comes first.
		case i == 14:
			d.Published, d.Body = newest.AddDate(0, 0, -15), "QBIM in short"
		case i == 15:
			d.Body = "QBIM at much greater length"
		case i == 22:
			d.URL, d.Base, d.Evidence = "https://mfn.se/beq/a/qbim/proof", "https://mfn.se", role
		}
		archiveDocument(t, db, job, job, d)
	}
	var want []string
	if err := db.QueryRow(t.Context(), `SELECT array_agg(url ORDER BY published_at DESC,length(body) DESC,raw_id) FROM research_documents`).Scan(&want); err != nil {
		t.Fatal(err)
	}

	// None of these are exported, so none of them count. All are newer.
	later := newest.AddDate(0, 0, 1)
	archiveDocument(t, db, job, job, archivedDoc{URL: "https://tradevenue.se/revised", Published: later})
	exec(t, db, `UPDATE raw_posts SET revision=revision+1 WHERE url='https://tradevenue.se/revised'`)
	archiveDocument(t, db, job, job, archivedDoc{URL: "https://blocked.example/a", Base: "https://blocked.example", Published: later})
	exec(t, db, `INSERT INTO sources(domain_id,adapter,url,enabled) SELECT id,'rss','https://blocked.example/feed',false FROM domains WHERE base_url='https://blocked.example'`)
	other := pagedJob(t, db, "other instrument", 1)
	archiveDocument(t, db, job, other, archivedDoc{URL: "https://tradevenue.se/other-instrument", Published: later})
	archiveDocument(t, db, other, job, archivedDoc{URL: "https://tradevenue.se/unlisted", Published: later})

	if len(want) < 23 {
		t.Fatalf("seeded %d documents", len(want))
	}

	var all []string
	for _, c := range []struct{ offset, n int }{{0, 10}, {10, 10}, {20, 3}, {23, 0}, {1000, 0}} {
		_, p := readHistory(t, s, job, c.offset)
		if *p.Total != 23 || len(p.Documents) != c.n {
			t.Errorf("offset %d: %d documents, total %d, want %d and 23", c.offset, len(p.Documents), *p.Total, c.n)
		}
		all = append(all, pageURLs(p)...)
	}
	if !slices.Equal(all, want) {
		t.Errorf("pages gave %v, want %v", all, want)
	}
	// An offset counts documents, not pages.
	if _, p := readHistory(t, s, job, 5); !slices.Equal(pageURLs(p), want[5:15]) {
		t.Errorf("offset 5 gave %v, want %v", pageURLs(p), want[5:15])
	}

	_, first := readHistory(t, s, job, 0)
	if len(first.Documents) == 0 || len(first.Documents[0].Evidence.Relations) != 1 {
		t.Fatalf("no role on page one: %v", pageURLs(first))
	}
	if r := first.Documents[0].Evidence.Relations[0]; r["issuerPublished"] != true {
		t.Errorf("issuerPublished = %v, want true from a document on page three", r["issuerPublished"])
	}
}

func TestHistoryNoDocuments(t *testing.T) {
	db := testDB(t)
	s := NewStore(db)
	job := pagedJob(t, db, "news", 2592)
	for _, offset := range []int{0, 10} {
		if _, p := readHistory(t, s, job, offset); *p.Total != 0 || len(p.Documents) != 0 {
			t.Errorf("offset %d: %d documents, total %d, want none", offset, len(p.Documents), *p.Total)
		}
	}
}

// Core's client refuses a response over 128 KB.
func TestHistoryPageSize(t *testing.T) {
	db := testDB(t)
	s := NewStore(db)
	job := pagedJob(t, db, "news", 2592)

	quote := strings.Repeat("Bolaget får in 30 000 000 kronor. ", 12)
	quote = string([]rune(quote)[:400])
	if n := utf8.RuneCountInString(quote); n != 400 {
		t.Fatalf("quote of %d characters", n)
	}
	quotes := slices.Repeat([]string{quote}, 12)
	relations := slices.Repeat([]map[string]string{{"from": "QBIM", "to": "United Spaces", "type": "partners_with", "quote": quote}}, 6)
	evidence, err := json.Marshal(map[string]any{"kind": "announcement", "quotes": quotes, "relations": relations})
	if err != nil {
		t.Fatal(err)
	}
	newest := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	for i := range 44 {
		archiveDocument(t, db, job, job, archivedDoc{URL: fmt.Sprintf("https://tradevenue.se/%02d", i), Published: newest.AddDate(0, 0, -i), Evidence: string(evidence)})
	}

	for offset := 0; offset < 44; offset += 10 {
		raw, p := readHistory(t, s, job, offset)
		if len(raw) > 128<<10 {
			t.Errorf("offset %d: %d bytes, want at most %d", offset, len(raw), 128<<10)
		}
		if n := min(10, 44-offset); len(p.Documents) != n || *p.Total != 44 {
			t.Fatalf("offset %d: %d documents, total %d, want %d and 44", offset, len(p.Documents), *p.Total, n)
		}
		for _, d := range p.Documents {
			if len(d.Evidence.Quotes) != 12 || len(d.Evidence.Relations) != 6 {
				t.Fatalf("offset %d: %d quotes, %d relations, want 12 and 6", offset, len(d.Evidence.Quotes), len(d.Evidence.Relations))
			}
		}
	}
}

const (
	alfa           = "fiktiva_alfa"
	alfaInstrument = 910001
	alfaOrigin     = "https://lists.example/fiktiva-alfa"
	alfaArchive    = "https://lists.example/fiktiva-alfa-arkiv"
	alfaSearch     = "Fiktiva Alfa AB rapport"

	beta           = "fiktiva_beta"
	betaInstrument = 910002
	betaOrigin     = "https://lists.example/fiktiva-beta"

	listed = "https://news.example/release"
	moved  = "https://news.example/moved"
	kept   = "https://kept.example/release"
)

// The postgres package imports this one, so intake and claims are seeded as rows.
type knownFixture struct {
	*testing.T
	db *database.Database
	s  Store
}

func newKnown(t *testing.T) *knownFixture {
	t.Helper()
	db := testDB(t)
	exec(t, db, `WITH d AS (INSERT INTO domains(base_url) VALUES('https://news.example'),('https://kept.example') RETURNING id,base_url)
 INSERT INTO sources(domain_id,adapter,url,enabled) SELECT id,'rss',base_url||'/feed',true FROM d`)
	return &knownFixture{T: t, db: db, s: NewStore(db)}
}

func (f *knownFixture) exec(sql string, args ...any) {
	f.Helper()
	exec(f.T, f.db, sql, args...)
}

func (f *knownFixture) id(sql string, args ...any) (out string) {
	f.Helper()
	if err := f.db.QueryRow(f.Context(), sql, args...).Scan(&out); err != nil {
		f.Fatal(err)
	}
	return out
}

// job is a collected research job. Links to stored posts end as duplicates, as in intake.
func (f *knownFixture) job(company string, instrument int64, query string, urls ...string) string {
	f.Helper()
	id := queueResearch(f.T, f.s, Approval{Company: company, Instrument: instrument, Lang: "sv", Query: query})
	results, keep := make([]SearchResult, len(urls)), make([]int, len(urls))
	for i, u := range urls {
		results[i], keep[i] = SearchResult{URL: u}, i
	}
	if err := f.s.SaveResults(f.Context(), id, results); err != nil {
		f.Fatal(err)
	}
	if _, err := f.s.SaveKept(f.Context(), SearchItem{ID: id}, keep, urls); err != nil {
		f.Fatal(err)
	}
	f.exec(`UPDATE discovery_posts d SET status='duplicate' WHERE status='pending'
 AND EXISTS (SELECT FROM raw_posts WHERE url=d.url) AND NOT EXISTS (SELECT FROM raw_posts WHERE discovery_post_id=d.id)`)
	return id
}

func (f *knownFixture) list(urls ...string) string {
	f.Helper()
	return f.job(alfa, alfaInstrument, alfaOrigin, urls...)
}

func (f *knownFixture) betaList(urls ...string) string {
	f.Helper()
	return f.job(beta, betaInstrument, betaOrigin, urls...)
}

// publish adds the public post alone.
func (f *knownFixture) publish(url string) {
	f.Helper()
	f.exec(`INSERT INTO posts(source_id,url,lang,domain_id,title,short_content,content,raw_revision)
 SELECT s.id,$1,'sv',s.domain_id,'Delårsrapport','summary','text',1 FROM sources s WHERE starts_with($1,rtrim(s.url,'feed'))`, url)
}

// raw is a post from the news feed. A published one also has its public post.
func (f *knownFixture) raw(url, status string) string {
	f.Helper()
	base, err := domain.BaseURL(url)
	if err != nil {
		f.Fatal(err)
	}
	if status == "published" {
		f.publish(url)
	}
	return f.id(`INSERT INTO raw_posts(url,domain_id,source_id,lang,status)
 SELECT $1,d.id,s.id,'sv',$3 FROM domains d JOIN sources s ON s.domain_id=d.id WHERE d.base_url=$2 RETURNING id`, url, base, status)
}

// own is the post that a job's link brought in.
func (f *knownFixture) own(url, status string) string {
	f.Helper()
	id := f.id(`INSERT INTO raw_posts(url,domain_id,lang,discovery_post_id)
 SELECT p.url,d.id,'sv',p.id FROM discovery_posts p, domains d WHERE p.url=$1 AND d.base_url='https://news.example' RETURNING id`, url)
	f.exec(`UPDATE raw_posts SET status=$2 WHERE id=$1`, id, status)
	return id
}

// redirected is a post that a text search found at listed and stored at moved.
func (f *knownFixture) redirected(status string) string {
	f.Helper()
	f.job(alfa, alfaInstrument, alfaSearch, listed)
	id := f.own(listed, status)
	f.exec(`UPDATE raw_posts SET url=$2 WHERE id=$1`, id, moved)
	if status == "published" {
		f.publish(moved)
	}
	return id
}

// document archives the current revision of a post for a job.
func (f *knownFixture) document(raw, job string) {
	f.Helper()
	f.exec(`INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT id,revision,$2,domain_id,url,'Delårsrapport','2026-12-20T08:00:00Z','body text',repeat('a',64),
 '{"kind":"report","quotes":[],"relations":[]}' FROM raw_posts WHERE id=$1`, raw, job)
}

// claimed is a row that ClaimKnown left for the current revision.
func (f *knownFixture) claimed(raw string, instrument int64, attempts int, next, failed string) {
	f.Helper()
	f.exec(`INSERT INTO known_releases(instrument_id,raw_id,revision,attempts,next_attempt_at,failed)
 SELECT $2,id,revision,$3,now()+$4::interval,nullif($5,'') FROM raw_posts WHERE id=$1`, raw, instrument, attempts, next, failed)
}

func (f *knownFixture) revise(raw string) {
	f.Helper()
	f.exec(`UPDATE raw_posts SET revision=revision+1 WHERE id=$1`, raw)
}

type intakeItem struct {
	URL, Status, RawID, RawStatus, PublicPostID string
	Archived                                    bool
	Known                                       *string
}

// known is the item's value, which Core always sends.
func (i intakeItem) known(t *testing.T) string {
	t.Helper()
	if i.Known == nil {
		t.Errorf("%s: no known value", i.URL)
		return "absent"
	}
	return *i.Known
}

// intake is the job's status by address. Each address has one item.
func (f *knownFixture) intake(job string) map[string]intakeItem {
	f.Helper()
	raw, err := f.s.ResearchStatus(f.Context(), job)
	if err != nil {
		f.Fatal(err)
	}
	var status struct{ Intake []intakeItem }
	if err := json.Unmarshal(raw, &status); err != nil {
		f.Fatal(err)
	}
	items := map[string]intakeItem{}
	for _, i := range status.Intake {
		if _, ok := items[i.URL]; ok {
			f.Errorf("%s has two items", i.URL)
		}
		items[i.URL] = i
	}
	return items
}

func (f *knownFixture) history(job string, want ...string) {
	f.Helper()
	_, p := readHistory(f.T, f.s, job, 0)
	got := pageURLs(p)
	slices.Sort(got)
	slices.Sort(want)
	if *p.Total != len(want) || !slices.Equal(got, want) {
		f.Errorf("history of %d documents %v, want %v", *p.Total, got, want)
	}
}

func TestHistoryKnownRelease(t *testing.T) {
	for _, c := range []struct {
		name string
		// The job that asked for the document and the job that reads it.
		setup       func(f *knownFixture) (raw, archiver, reader string)
		url, stored string
	}{
		{"stored address of a public post", func(f *knownFixture) (string, string, string) {
			raw := f.raw(listed, "published")
			list := f.list(listed)
			return raw, list, list
		}, listed, listed},
		{"stored address of a rejected post", func(f *knownFixture) (string, string, string) {
			raw := f.raw(listed, "rejected")
			list := f.list(listed)
			return raw, list, list
		}, listed, listed},
		{"redirected address", func(f *knownFixture) (string, string, string) {
			raw := f.redirected("published")
			list := f.list(listed)
			return raw, list, list
		}, listed, moved},
		{"stored address behind a redirect", func(f *knownFixture) (string, string, string) {
			raw := f.redirected("published")
			list := f.list(moved)
			return raw, list, list
		}, moved, moved},
		{"duplicate link of a second list", func(f *knownFixture) (string, string, string) {
			raw := f.raw(listed, "rejected")
			first := f.list(listed)
			return raw, first, f.job(alfa, alfaInstrument, alfaArchive, listed)
		}, listed, listed},
		{"second list with the final address of the first list's own post", func(f *knownFixture) (string, string, string) {
			first := f.list(listed)
			raw := f.own(listed, "rejected")
			f.exec(`UPDATE raw_posts SET url=$2 WHERE id=$1`, raw, moved)
			return raw, first, f.job(alfa, alfaInstrument, alfaArchive, moved)
		}, moved, moved},
		{"the list's own post", func(f *knownFixture) (string, string, string) {
			list := f.list(listed)
			return f.own(listed, "rejected"), list, list
		}, listed, listed},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newKnown(t)
			raw, archiver, reader := c.setup(f)
			f.history(reader)
			if i := f.intake(reader)[c.url]; i.Archived || i.RawID != raw {
				t.Errorf("before the archive: %+v, want raw post %s", i, raw)
			}

			f.document(raw, archiver)
			f.history(reader, c.stored)
			i := f.intake(reader)[c.url]
			if !i.Archived || i.RawID != raw {
				t.Errorf("after the archive: %+v, want raw post %s archived", i, raw)
			}
			if got := i.known(t); got != "" {
				t.Errorf("known %q for an archived release", got)
			}
		})
	}
}

// Both addresses of each release are on the list, and either one finds its post.
func TestHistoryListsKnownReleaseOnce(t *testing.T) {
	const n = 12
	f := newKnown(t)
	var links, all []string
	for i := range n {
		links = append(links, fmt.Sprintf("%s-%02d", listed, i))
		all = append(all, links[i], fmt.Sprintf("%s-%02d", moved, i))
	}
	f.job(alfa, alfaInstrument, alfaSearch, links...)
	raws := make([]string, n)
	for i, link := range links {
		raws[i] = f.own(link, "rejected")
		f.exec(`UPDATE raw_posts SET url=$2 WHERE id=$1`, raws[i], all[2*i+1])
	}
	list := f.list(all...)
	for _, raw := range raws {
		f.document(raw, list)
	}

	t.Run("history", func(t *testing.T) {
		seen := map[string]bool{}
		for _, page := range []struct{ offset, n int }{{0, 10}, {10, 2}, {12, 0}} {
			_, p := readHistory(t, f.s, list, page.offset)
			if *p.Total != n || len(p.Documents) != page.n {
				t.Errorf("offset %d: %d documents, total %d, want %d and %d", page.offset, len(p.Documents), *p.Total, page.n, n)
			}
			for _, u := range pageURLs(p) {
				if seen[u] {
					t.Errorf("%s is listed twice", u)
				}
				seen[u] = true
			}
		}
	})

	t.Run("status", func(t *testing.T) {
		items := f.intake(list)
		if len(items) != len(all) {
			t.Errorf("%d addresses, want %d", len(items), len(all))
		}
		for i, u := range all {
			if item := items[u]; !item.Archived || item.RawID != raws[i/2] {
				t.Errorf("%s: %+v, want raw post %s archived", u, item, raws[i/2])
			}
		}
	})
}

// A post moved away from the listed address, and a feed later stored that address.
func TestHistorySharedAddress(t *testing.T) {
	fail := func(f *knownFixture, raw string) {
		f.claimed(raw, alfaInstrument, 3, "0 seconds", "unusable text")
	}
	news := func(f *knownFixture, raw string) {
		f.exec(`UPDATE raw_posts SET status='pending' WHERE id=$1`, raw)
	}
	for _, c := range []struct {
		name  string
		apply func(f *knownFixture, away, stored, list string)
		// Whether the moved post answers for the listed address.
		away      bool
		documents []string
	}{
		{"both wait to be read", func(*knownFixture, string, string, string) {}, false, nil},
		{"both failed", func(f *knownFixture, away, stored, _ string) {
			fail(f, away)
			fail(f, stored)
		}, false, nil},
		{"moved post waits to be read and stored post failed", func(f *knownFixture, _, stored, _ string) {
			fail(f, stored)
		}, true, nil},
		{"moved post is pending news and stored post failed", func(f *knownFixture, away, stored, _ string) {
			news(f, away)
			fail(f, stored)
		}, true, nil},
		{"moved post archived and stored post is pending news", func(f *knownFixture, away, stored, list string) {
			f.document(away, list)
			news(f, stored)
		}, true, []string{moved}},
		{"stored post archived and moved post is pending news", func(f *knownFixture, away, stored, list string) {
			f.document(stored, list)
			news(f, away)
		}, false, []string{listed}},
		{"both archived", func(f *knownFixture, away, stored, list string) {
			f.document(away, list)
			f.document(stored, list)
		}, false, []string{listed, moved}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newKnown(t)
			// The lowest id would win if nothing else decided.
			away := f.id(`UPDATE raw_posts SET id='00000000-0000-0000-0000-000000000001' WHERE id=$1 RETURNING id`, f.redirected("published"))
			stored := f.raw(listed, "published")
			// The moved post is behind both addresses.
			list := f.list(listed, moved)
			c.apply(f, away, stored, list)

			want := stored
			if c.away {
				want = away
			}
			items := f.intake(list)
			if len(items) != 2 || items[listed].RawID != want || items[moved].RawID != away {
				t.Errorf("items %+v, want raw post %s for the listed address and %s for the moved one", items, want, away)
			}
			f.history(list, c.documents...)
		})
	}
}

func TestHistoryKnownReleaseExcluded(t *testing.T) {
	for _, c := range []struct {
		name  string
		apply func(f *knownFixture, raw string)
		none  bool
	}{
		{"document of another issuer", func(f *knownFixture, raw string) {
			f.exec(`UPDATE research_documents SET query_id=$2 WHERE raw_id=$1`, raw, f.betaList(listed))
		}, false},
		{"document of another company on the same instrument", func(f *knownFixture, raw string) {
			f.exec(`UPDATE research_documents SET query_id=$2 WHERE raw_id=$1`, raw, f.job(beta, alfaInstrument, betaOrigin, listed))
		}, false},
		{"older revision", func(f *knownFixture, raw string) { f.revise(raw) }, false},
		{"disabled source", func(f *knownFixture, _ string) {
			f.exec(`UPDATE sources SET enabled=false WHERE url='https://news.example/feed'`)
		}, false},
		{"deleted source", func(f *knownFixture, _ string) {
			f.exec(`UPDATE sources SET enabled=false,deleted_at=now() WHERE url='https://news.example/feed'`)
		}, false},
		{"blocked company", func(f *knownFixture, _ string) {
			f.exec(`INSERT INTO entities(key,name,kind,status,enabled) VALUES('fiktiva_alfa','Fiktiva Alfa','company','active',false)`)
		}, true},
		{"not a company", func(f *knownFixture, _ string) {
			f.exec(`INSERT INTO entities(key,name,kind,status) VALUES('fiktiva_alfa','Fiktiva Alfa','product','active')`)
		}, true},
		{"alias of a blocked company", func(f *knownFixture, _ string) {
			f.exec(`WITH e AS (INSERT INTO entities(key,name,kind,status,enabled) VALUES('fiktiva_koncern','Fiktiva Koncern','company','active',false) RETURNING key)
 INSERT INTO entity_aliases(alias,key) SELECT 'fiktiva_alfa',key FROM e`)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newKnown(t)
			raw, other := f.raw(listed, "published"), f.raw(kept, "published")
			list := f.list(listed, kept)
			f.document(raw, list)
			f.document(other, list)
			f.history(list, listed, kept)

			c.apply(f, raw)
			if !c.none {
				f.history(list, kept)
				return
			}
			if got, err := f.s.History(t.Context(), list, 0); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("history %s, %v, want no rows", got, err)
			}
		})
	}
}

func TestResearchStatusKnown(t *testing.T) {
	type setup = func(f *knownFixture) (job string)
	type status struct {
		name     string
		setup    setup
		archived bool
	}
	// A stored post on the list, changed by apply.
	stored := func(apply func(f *knownFixture, raw, list string)) setup {
		return func(f *knownFixture) string {
			raw := f.raw(listed, "published")
			list := f.list(listed)
			apply(f, raw, list)
			return list
		}
	}
	claimed := func(attempts int, next, failed string) setup {
		return stored(func(f *knownFixture, raw, _ string) { f.claimed(raw, alfaInstrument, attempts, next, failed) })
	}
	// The wait ended an hour before the list was made.
	before := func(attempts int, failed string) setup {
		return func(f *knownFixture) string {
			f.claimed(f.raw(listed, "published"), alfaInstrument, attempts, "-1 hour", failed)
			return f.list(listed)
		}
	}
	archived := func(attempts int, next, failed string) setup {
		return stored(func(f *knownFixture, raw, list string) {
			f.claimed(raw, alfaInstrument, attempts, next, failed)
			f.document(raw, list)
		})
	}
	aged := func(age string) setup {
		return stored(func(f *knownFixture, _, list string) {
			f.exec(`UPDATE discovery_search_queries SET created_at=now()-$2::interval WHERE id=$1`, list, age)
		})
	}
	block := func(sql string) setup {
		return stored(func(f *knownFixture, _, _ string) { f.exec(sql) })
	}

	pending := []status{
		{"first attempt running", claimed(1, "10 minutes", ""), false},
		{"wait after the first attempt over", claimed(1, "-1 second", ""), false},
		{"wait after the second attempt over", claimed(2, "-1 second", ""), false},
		{"third attempt may still run", claimed(3, "10 minutes", ""), false},
		{"attempt given back", claimed(0, "1 hour", ""), false},
		{"failed after three attempts before the list was made", before(3, "three attempts without a document"), false},
		{"failed at once before the list was made", before(1, "unusable text"), false},
		{"three attempts over before the list was made, row not marked", before(3, ""), false},
		{"list almost 7 days old", aged("6 days 23 hours"), false},
		{"redirected address", func(f *knownFixture) string {
			f.redirected("published")
			return f.list(listed)
		}, false},
		{"stored address behind a redirect", func(f *knownFixture) string {
			f.redirected("published")
			return f.list(moved)
		}, false},
		{"duplicate link of a second list", func(f *knownFixture) string {
			f.raw(listed, "rejected")
			f.list(listed)
			return f.job(alfa, alfaInstrument, alfaArchive, listed)
		}, false},
		{"older revision failed", stored(func(f *knownFixture, raw, _ string) {
			f.claimed(raw, alfaInstrument, 3, "-1 second", "unusable text")
			f.revise(raw)
		}), false},
		{"older revision archived", stored(func(f *knownFixture, raw, list string) {
			f.document(raw, list)
			f.revise(raw)
		}), false},
		{"older revision archived for another issuer", stored(func(f *knownFixture, raw, _ string) {
			f.document(raw, f.betaList(listed))
			f.revise(raw)
		}), false},
		{"another issuer's attempts failed", stored(func(f *knownFixture, raw, _ string) {
			f.claimed(raw, betaInstrument, 3, "-1 second", "unusable text")
		}), false},
		{"another issuer's list brought the post in", func(f *knownFixture) string {
			f.betaList(listed)
			f.own(listed, "rejected")
			return f.list(listed)
		}, false},
		{"text search of the issuer brought the post in", func(f *knownFixture) string {
			f.job(alfa, alfaInstrument, alfaSearch, listed)
			f.own(listed, "rejected")
			return f.list(listed)
		}, false},
		{"the list's own post led to a stored post", func(f *knownFixture) string {
			f.raw(moved, "published")
			list := f.list(listed)
			f.own(listed, "duplicate")
			return list
		}, false},
	}
	for _, s := range []string{"published", "rejected", "duplicate", "failed", "missing", "extracted", "accepted"} {
		pending = append(pending, status{s + " post not claimed yet", func(f *knownFixture) string {
			f.raw(listed, s)
			return f.list(listed)
		}, false})
	}

	for _, group := range []struct {
		want  string
		cases []status
	}{
		{"pending", pending},
		{"failed", []status{
			{"failed at once", claimed(1, "10 minutes", "unusable text"), false},
			{"failed after three attempts", claimed(3, "0 seconds", "three attempts without a document"), false},
			// Core marks the row only when it looks for more work.
			{"three attempts over, row not marked", claimed(3, "0 seconds", ""), false},
			{"another issuer's document, failed before the list was made", func(f *knownFixture) string {
				raw := f.raw(listed, "published")
				f.claimed(raw, alfaInstrument, 3, "-1 hour", "unusable text")
				f.document(raw, f.betaList(listed))
				return f.list(listed)
			}, false},
			{"failed behind a redirect", func(f *knownFixture) string {
				f.claimed(f.redirected("published"), alfaInstrument, 1, "10 minutes", "unusable text")
				return f.list(listed)
			}, false},
			{"another issuer's document, never claimed", stored(func(f *knownFixture, raw, _ string) {
				f.document(raw, f.betaList(listed))
			}), false},
			{"another issuer's document during the wait", stored(func(f *knownFixture, raw, _ string) {
				f.claimed(raw, alfaInstrument, 1, "10 minutes", "")
				f.document(raw, f.betaList(listed))
			}), false},
			{"document of another company on the same instrument", stored(func(f *knownFixture, raw, _ string) {
				f.document(raw, f.job(beta, alfaInstrument, betaOrigin, listed))
			}), false},
		}},
		{"", []status{
			{"archived", archived(1, "10 minutes", ""), true},
			{"archived although failed", archived(1, "10 minutes", "unusable text"), true},
			{"archived on the third attempt", archived(3, "-1 second", ""), true},
			{"archived although three attempts failed", archived(3, "-1 second", "three attempts without a document"), true},
			{"link not fetched yet", func(f *knownFixture) string { return f.list(listed) }, false},
			{"public post without a raw post", func(f *knownFixture) string {
				f.publish(listed)
				return f.list(listed)
			}, false},
			// The list has read it already.
			{"the list's own rejected post", func(f *knownFixture) string {
				list := f.list(listed)
				f.own(listed, "rejected")
				return list
			}, false},
			{"text search with a public post", func(f *knownFixture) string {
				f.raw(listed, "published")
				return f.job(alfa, alfaInstrument, alfaSearch, listed)
			}, false},
		}},
	} {
		for _, c := range group.cases {
			t.Run(fmt.Sprintf("%q/%s", group.want, c.name), func(t *testing.T) {
				f := newKnown(t)
				items := f.intake(c.setup(f))
				if len(items) != 1 {
					t.Fatalf("%d addresses, want 1", len(items))
				}
				for _, i := range items {
					if got := i.known(t); got != group.want {
						t.Errorf("known %q, want %q", got, group.want)
					}
					if i.Archived != c.archived {
						t.Errorf("archived %v, want %v", i.Archived, c.archived)
					}
				}
			})
		}
	}

	// Core never claims for these, so a worker must not wait for them.
	for _, c := range []status{
		{"list older than 7 days", aged("7 days 1 minute"), false},
		{"list expired during the attempts", stored(func(f *knownFixture, raw, list string) {
			f.claimed(raw, alfaInstrument, 1, "-1 second", "")
			f.exec(`UPDATE discovery_search_queries SET created_at=now()-interval '8 days' WHERE id=$1`, list)
		}), false},
		{"blocked company", block(`INSERT INTO entities(key,name,kind,status,enabled) VALUES('fiktiva_alfa','Fiktiva Alfa','company','active',false)`), false},
		{"not a company", block(`INSERT INTO entities(key,name,kind,status) VALUES('fiktiva_alfa','Fiktiva Alfa','product','active')`), false},
	} {
		t.Run("not pending/"+c.name, func(t *testing.T) {
			f := newKnown(t)
			i := f.intake(c.setup(f))[listed]
			if got := i.known(t); got == "pending" || i.Archived {
				t.Errorf("known %q, archived %v, want neither pending nor archived", got, i.Archived)
			}
		})
	}
}

// The news flow owns a pending post, so its status has to reach the worker.
func TestResearchStatusPendingNews(t *testing.T) {
	for name, setup := range map[string]func(f *knownFixture) (raw, job string){
		"first fetch": func(f *knownFixture) (string, string) {
			raw := f.raw(listed, "pending")
			return raw, f.list(listed)
		},
		"public post fetched again": func(f *knownFixture) (string, string) {
			raw := f.raw(listed, "published")
			list := f.list(listed)
			f.document(raw, list)
			f.revise(raw)
			f.exec(`UPDATE raw_posts SET status='pending' WHERE id=$1`, raw)
			return raw, list
		},
		"failed before the new revision": func(f *knownFixture) (string, string) {
			raw := f.raw(listed, "published")
			list := f.list(listed)
			f.claimed(raw, alfaInstrument, 3, "-1 second", "unusable text")
			f.revise(raw)
			f.exec(`UPDATE raw_posts SET status='pending' WHERE id=$1`, raw)
			return raw, list
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKnown(t)
			raw, job := setup(f)
			i := f.intake(job)[listed]
			if i.RawID != raw || i.RawStatus != "pending" || i.Archived {
				t.Errorf("%+v, want raw post %s pending and not archived", i, raw)
			}
			if got := i.known(t); got == "failed" {
				t.Error("known failed while the news flow has the post")
			}
		})
	}
}
