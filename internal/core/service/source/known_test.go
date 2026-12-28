package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/logs"
)

const (
	alfaOrigin  = "https://lists.example/fiktiva-alfa"
	alfaRelease = alfaOrigin + "/release"
	alfaMoved   = alfaOrigin + "/release-new"
	alfaNews    = "https://news.example/fiktiva-alfa"
	betaOrigin  = "https://lists.example/fiktiva-beta"

	alfaInstrument = 910001
	betaInstrument = 910002

	alfaAuthorisation = "Styrelsen i Fiktiva Alfa har idag, med stöd av bemyndigandet, beslutat om en emission av högst 8 000 000 aktier."
	alfaShares        = "Genom emissionen ökar antalet aktier i Fiktiva Alfa från 87 527 382 till högst 95 527 382."
	alfaRole          = "Testa Påhittad är vd för Fiktiva Alfa AB."
	alfaOldText       = "Fiktiva Alfa hade en äldre text i nyhetsflödet."
)

var alfaPosted = time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)

type knownPage struct {
	body releasePage
	// Where the address leads. Empty means no redirect.
	final string
	err   error
}

// knownPages serves pages by address and keeps the requests, since an origin must be https.
type knownPages struct {
	pages   map[string]knownPage
	fetched []string
}

func (p *knownPages) Page(_ context.Context, _ *slog.Logger, url string) ([]byte, string, error) {
	p.fetched = append(p.fetched, url)
	page, ok := p.pages[url]
	if !ok {
		return nil, "", fmt.Errorf("no page at %s", url)
	}
	if page.err != nil {
		return nil, "", page.err
	}
	if page.final != "" {
		url = page.final
	}
	return []byte(page.body), url, nil
}

type knownModel struct {
	quoteModel
	calls int
	err   error
	// Runs while the model works.
	during func()
}

func (m *knownModel) Unmarshal(ctx context.Context, l *slog.Logger, r port.Request, out any) error {
	m.calls++
	if m.during != nil {
		m.during()
	}
	if m.err != nil {
		return m.err
	}
	return m.quoteModel.Unmarshal(ctx, l, r, out)
}

func alfaFacts(n int) []string {
	out := []string{}
	for i := range n {
		out = append(out, fmt.Sprintf("Fiktiva Alfa lämnar uppgift nummer %02d om verksamheten.", i+1))
	}
	return out
}

// alfaRelations is a role and twelve guarantors, one more than an issuer's release keeps.
func alfaRelations() (relations []historicalRelation, sentences []string) {
	relations = []historicalRelation{{"Testa Påhittad", "employed_by", "Fiktiva Alfa AB", alfaRole}}
	sentences = []string{alfaRole}
	for i := range 12 {
		name := fmt.Sprintf("Garant %02d AB", i+1)
		sentence := name + " har lämnat ett garantiåtagande till Fiktiva Alfa AB."
		relations = append(relations, historicalRelation{name, "guarantees_issue", "Fiktiva Alfa AB", sentence})
		sentences = append(sentences, sentence)
	}
	return relations, sentences
}

// alfaText is a release with more to quote than is kept.
func alfaText() []string {
	_, support := alfaRelations()
	return slices.Concat(alfaFacts(14), []string{alfaAuthorisation, alfaShares}, support)
}

// alfaQuotes is what an issuer's release with alfaText keeps.
func alfaQuotes() []string {
	return append(alfaFacts(10), alfaAuthorisation, alfaShares)
}

type knownFixture struct {
	discoveredFixture
	pages *knownPages
	model *knownModel
}

func newKnown(t *testing.T) knownFixture {
	t.Helper()
	f := knownFixture{discoveredFixture: discoveredSetup(t), pages: &knownPages{pages: map[string]knownPage{}}, model: &knownModel{}}
	f.model.kind = "announcement"
	f.model.quotes = append([]string{"unsupported claim that is absent"}, alfaFacts(14)...)
	f.model.relations, _ = alfaRelations()
	f.pages.pages[alfaRelease] = knownPage{body: htmlPage(alfaText())}
	f.ex.postedAt = alfaPosted

	s := f.d.Service
	s.Pages, s.HistoryLLM, s.Extractor = f.pages, f.model, pageExtractor{f.ex}
	s.Calls = slog.New(logs.NewHandler(f.db, slog.New(slog.DiscardHandler)))

	f.exec(t, `INSERT INTO research_registry(digest,snapshot,expires_at) VALUES('fixture',
 '{"Observed":"2026-12-01T00:00:00Z","MaxAgeDays":30,"Issuers":[
 {"company":"fiktiva_alfa","name":"Fiktiva Alfa AB","ticker":"FALF","instrument":910001,"Origins":["https://lists.example/fiktiva-alfa"]},
 {"company":"fiktiva_beta","name":"Fiktiva Beta AB","ticker":"FBET","instrument":910002,"Origins":["https://lists.example/fiktiva-beta"]}]}',
 now()+interval '1 day')`)
	return f
}

func (f knownFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f knownFixture) text(t *testing.T, sql string, args ...any) (out string) {
	t.Helper()
	if err := f.db.QueryRow(t.Context(), sql, args...).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f knownFixture) domainID(t *testing.T, url string) string {
	t.Helper()
	d, err := f.d.Service.DomainStore.GetOrCreateDomain(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	return d.ID
}

func (f knownFixture) block(t *testing.T, url string) {
	t.Helper()
	f.exec(t, `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', $2, false)`, f.domainID(t, url), url+"/feed")
}

// published is a release that the news flow has made public, with its stored text.
func (f knownFixture) published(t *testing.T, url, text string, posted *time.Time) string {
	t.Helper()
	domainID := f.domainID(t, url)
	id := f.text(t, `INSERT INTO raw_posts (source_id, domain_id, url, lang, status, raw_content, content, simhash, fetched_at)
 SELECT s.id, $1, $2, 'sv', 'published', '<html><body>' || $3::text || '</body></html>',
 jsonb_build_object('title','extracted title','content',$3::text,'authors',jsonb_build_array('Redaktionen'),'posted_at',$4::timestamptz), 42, now()
 FROM sources s ORDER BY s.created_at LIMIT 1 RETURNING id`, domainID, url, text, posted)
	f.exec(t, `INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, posted_at, raw_revision)
 SELECT source_id, url, lang, domain_id, 'extracted title', 'summary', $2, $3, revision FROM raw_posts WHERE id=$1`, id, text, posted)
	return id
}

// oldText is longer than any page here, and extraction keeps the longest text.
func oldText() string { return strings.Repeat(alfaOldText+" ", 200) }

func (f knownFixture) job(t *testing.T, company string, instrument int64, query string, urls ...string) string {
	t.Helper()
	ds := discovery.NewStore(f.db)
	id, err := ds.QueueResearch(t.Context(), discovery.Approval{Company: company, Instrument: instrument, Lang: "sv", Query: query})
	if err != nil {
		t.Fatal(err)
	}
	results, kept := make([]discovery.SearchResult, len(urls)), make([]int, len(urls))
	for i, u := range urls {
		results[i], kept[i] = discovery.SearchResult{URL: u}, i
	}
	if err := ds.SaveResults(t.Context(), id, results); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.SaveKept(t.Context(), discovery.SearchItem{ID: id}, kept, urls); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f knownFixture) list(t *testing.T, urls ...string) string {
	t.Helper()
	return f.job(t, "fiktiva_alfa", alfaInstrument, alfaOrigin, urls...)
}

// read runs nextKnown once, which must not fail.
func (f knownFixture) read(t *testing.T) bool {
	t.Helper()
	worked, err := f.d.Service.nextKnown(t.Context(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("err next known: %v", err)
	}
	return worked
}

// readFailing runs nextKnown once. An error it returns must name the cause.
func (f knownFixture) readFailing(t *testing.T, cause error) {
	t.Helper()
	_, err := f.d.Service.nextKnown(t.Context(), slog.New(slog.DiscardHandler))
	if err != nil && !strings.Contains(err.Error(), cause.Error()) {
		t.Errorf("err %v, want none or %v", err, cause)
	}
}

// pass ends the wait after an attempt. It ends now, after every list made so far.
func (f knownFixture) pass(t *testing.T) {
	t.Helper()
	f.exec(t, `UPDATE known_releases SET next_attempt_at=now()`)
}

func (f knownFixture) wantUse(t *testing.T, fetches, calls int) {
	t.Helper()
	if len(f.pages.fetched) != fetches || f.model.calls != calls {
		t.Errorf("fetched %q and asked the model %d times, want %d fetches and %d calls", f.pages.fetched, f.model.calls, fetches, calls)
	}
}

func (f knownFixture) wantDocuments(t *testing.T, want int) {
	t.Helper()
	if n := f.count(t, `SELECT count(*) FROM research_documents`); n != want {
		t.Errorf("documents %d, want %d", n, want)
	}
}

// wantAttempts checks the one row that counts the issuer's attempts to read a revision.
func (f knownFixture) wantAttempts(t *testing.T, instrument, revision int64, attempts int, failed bool) {
	t.Helper()
	var n int
	var reason string
	if err := f.db.QueryRow(t.Context(), `SELECT attempts,coalesce(failed,'') FROM known_releases WHERE instrument_id=$1 AND revision=$2`,
		instrument, revision).Scan(&n, &reason); err != nil {
		t.Errorf("attempts for revision %d: %v", revision, err)
		return
	}
	if n != attempts || (reason != "") != failed {
		t.Errorf("attempts %d failed %q, want %d and failed %v", n, reason, attempts, failed)
	}
}

// wantDone checks that nothing is read again, even after the wait.
func (f knownFixture) wantDone(t *testing.T) {
	t.Helper()
	fetches, calls := len(f.pages.fetched), f.model.calls
	f.pass(t)
	if f.read(t) {
		t.Error("read again")
	}
	f.wantUse(t, fetches, calls)
}

// news is every row a reader of the public posts can depend on.
func (f knownFixture) news(t *testing.T) string {
	t.Helper()
	return f.text(t, `SELECT jsonb_build_object(
 'raw',(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM raw_posts r),
 'posts',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM posts p),
 'public',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM public_posts p),
 'links',(SELECT jsonb_agg(to_jsonb(d) ORDER BY d.id) FROM discovery_posts d),
 'sources',(SELECT jsonb_agg(to_jsonb(s) ORDER BY s.id) FROM sources s),
 'edges',(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM edges e))::text`)
}

func (f knownFixture) wantNews(t *testing.T, before string) {
	t.Helper()
	if after := f.news(t); after != before {
		t.Errorf("news changed\nbefore %s\nafter  %s", before, after)
	}
}

func TestNextKnown(t *testing.T) {
	t.Run("published post", func(t *testing.T) {
		f := newKnown(t)
		raw := f.published(t, alfaRelease, oldText(), &alfaPosted)
		list := f.list(t, alfaRelease)
		before := f.news(t)

		if !f.read(t) {
			t.Error("no work reported")
		}

		f.wantUse(t, 1, 1)
		f.wantNews(t, before)
		f.wantAttempts(t, alfaInstrument, 1, 1, false)
		if n := f.count(t, `SELECT count(*) FROM research_documents WHERE raw_id=$1 AND revision=1 AND query_id=$2 AND published_at=$3`, raw, list, alfaPosted); n != 1 {
			t.Fatalf("documents of the list's job %d, want 1", n)
		}
		d := storedDocument(t, f.discoveredFixture, alfaRelease)
		assertComplete(t, d, alfaText())
		sameQuotes(t, d.evidence.Quotes, alfaQuotes()...)
		if want, _ := alfaRelations(); !slices.Equal(d.evidence.Relations, want[:12]) {
			t.Errorf("relations %+v, want the first 12", d.evidence.Relations)
		}
		f.wantDone(t)
	})

	t.Run("rejected post without stored text", func(t *testing.T) {
		f := newKnown(t)
		raw := f.published(t, alfaRelease, oldText(), &alfaPosted)
		f.exec(t, `DELETE FROM posts WHERE url=$1`, alfaRelease)
		f.exec(t, `UPDATE raw_posts SET status='rejected',content=NULL,raw_content=NULL,last_error='low quality' WHERE id=$1`, raw)
		f.list(t, alfaRelease)
		if _, found, err := f.d.Store.EnqueuePending(t.Context(), discoveredWindow); err != nil || !found {
			t.Fatal("list link", found, err)
		}
		before := f.news(t)

		if !f.read(t) {
			t.Error("no work reported")
		}

		f.wantUse(t, 1, 1)
		f.wantNews(t, before)
		sameQuotes(t, storedDocument(t, f.discoveredFixture, alfaRelease).evidence.Quotes, alfaQuotes()...)
		f.wantDone(t)
	})

	t.Run("nothing known", func(t *testing.T) {
		f := newKnown(t)
		f.published(t, alfaRelease, oldText(), &alfaPosted)
		if f.read(t) {
			t.Error("work reported without a list")
		}
		f.list(t)
		if f.read(t) {
			t.Error("work reported for an empty list")
		}
		f.wantUse(t, 0, 0)
	})
}

// The stored text must neither win over the page nor stand in for it.
func TestKnownIsFetchedAgain(t *testing.T) {
	for name, stored := range map[string]string{
		"stored text is longer":  oldText(),
		"stored text is shorter": alfaOldText,
	} {
		t.Run(name, func(t *testing.T) {
			f := newKnown(t)
			f.model.quotes = []string{alfaOldText, alfaFacts(1)[0]}
			f.published(t, alfaRelease, stored, &alfaPosted)
			f.list(t, alfaRelease)

			f.read(t)

			if !slices.Equal(f.pages.fetched, []string{alfaRelease}) {
				t.Errorf("fetched %q, want the release once", f.pages.fetched)
			}
			if strings.Contains(f.model.request.Prompt, alfaOldText) {
				t.Error("the model got the stored text")
			}
			d := storedDocument(t, f.discoveredFixture, alfaRelease)
			assertComplete(t, d, alfaText())
			sameQuotes(t, d.evidence.Quotes, alfaFacts(1)[0], alfaAuthorisation, alfaShares)
		})
	}
}

// A release gives the same document whether the news flow or the list had it first.
func TestKnownMatchesListPath(t *testing.T) {
	for _, c := range []struct {
		name, url, final string
		quotes, rels     int
	}{
		{"issuer's own release", alfaRelease, "", 12, 12},
		{"another site", alfaNews, "", 4, 6},
		{"redirect to another site", alfaRelease, alfaNews, 4, 6},
		{"redirect to the issuer's address", alfaNews, alfaRelease, 12, 12},
	} {
		t.Run(c.name, func(t *testing.T) {
			archived := func(known bool) (string, port.Request) {
				f := newKnown(t)
				f.pages.pages = map[string]knownPage{c.url: {body: htmlPage(alfaText()), final: c.final}}
				if known {
					f.published(t, c.url, oldText(), &alfaPosted)
				}
				f.list(t, c.url)
				if known {
					f.read(t)
				} else if ok, err := f.next(t.Context(), slog.New(slog.DiscardHandler)); !ok || err != nil {
					t.Fatal(ok, err)
				}
				f.wantUse(t, 1, 1)
				return f.text(t, `SELECT coalesce(jsonb_agg(jsonb_build_object('url',h.url,'site',d.base_url,'title',h.title,
 'published',h.published_at,'body',h.body,'digest',h.digest,'evidence',h.evidence)),'[]')::text
 FROM research_documents h JOIN domains d ON d.id=h.domain_id`), f.model.request
			}

			want, asked := archived(false)
			var documents []struct{ Evidence historicalEvidence }
			if err := json.Unmarshal([]byte(want), &documents); err != nil {
				t.Fatal(err)
			}
			if len(documents) != 1 || len(documents[0].Evidence.Quotes) != c.quotes || len(documents[0].Evidence.Relations) != c.rels {
				t.Fatalf("list path gave %s, want %d quotes and %d relations", want, c.quotes, c.rels)
			}

			got, request := archived(true)
			if got != want {
				t.Errorf("document %s\nwant the list path's %s", got, want)
			}
			if request.System != asked.System || request.Prompt != asked.Prompt {
				t.Errorf("asked %q %q\nwant %q %q", request.System, request.Prompt, asked.System, asked.Prompt)
			}
		})
	}
}

// A role in an article counts as published by the issuer once its own release confirms it.
func TestKnownConfirmsRoles(t *testing.T) {
	for name, known := range map[string]bool{"list path": false, "known release": true} {
		t.Run(name, func(t *testing.T) {
			f := newKnown(t)
			l := slog.New(slog.DiscardHandler)
			f.pages.pages[alfaNews] = knownPage{body: htmlPage(alfaText())}
			search := f.job(t, "fiktiva_alfa", alfaInstrument, "Fiktiva Alfa vd", alfaNews)
			if ok, err := f.next(t.Context(), l); !ok || err != nil {
				t.Fatal(ok, err)
			}
			ds := discovery.NewStore(f.db)
			confirmed := func() bool {
				raw, err := ds.History(t.Context(), search, 0)
				if err != nil || !strings.Contains(string(raw), alfaRole) {
					t.Fatalf("history %s, %v", raw, err)
				}
				return strings.Contains(string(raw), `"issuerPublished":true`)
			}
			if confirmed() {
				t.Fatal("confirmed before the release was read")
			}

			if known {
				f.published(t, alfaRelease, oldText(), &alfaPosted)
			}
			f.list(t, alfaRelease)
			if known {
				f.read(t)
			} else if ok, err := f.next(t.Context(), l); !ok || err != nil {
				t.Fatal(ok, err)
			}

			if !confirmed() {
				t.Error("the issuer's release did not confirm the role")
			}
		})
	}
}

// The list's own post became a duplicate, since its address led to a stored post.
func TestKnownThroughRedirect(t *testing.T) {
	f := newKnown(t)
	f.pages.pages = map[string]knownPage{alfaRelease: {body: htmlPage(alfaText()), final: alfaMoved}}
	stored := f.published(t, alfaMoved, oldText(), &alfaPosted)
	f.list(t, alfaRelease)
	if ok, err := f.next(t.Context(), slog.New(slog.DiscardHandler)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	own := f.rawPostID(t, alfaRelease)
	if status := f.text(t, `SELECT status FROM raw_posts WHERE id=$1`, own); status != domain.StatusDuplicate {
		t.Fatalf("list's own post %q, want duplicate", status)
	}
	f.wantUse(t, 1, 0)
	before := f.news(t)

	if !f.read(t) {
		t.Error("no work reported")
	}

	if want := []string{alfaRelease, alfaRelease}; !slices.Equal(f.pages.fetched, want) || f.model.calls != 1 {
		t.Errorf("fetched %q with %d model calls, want %q and one", f.pages.fetched, f.model.calls, want)
	}
	f.wantNews(t, before)
	if n := f.count(t, `SELECT count(*) FROM research_documents WHERE raw_id=$1`, stored); n != 0 {
		t.Errorf("documents on the stored post %d, want 0", n)
	}
	if n := f.count(t, `SELECT count(*) FROM research_documents WHERE raw_id=$1`, own); n != 1 {
		t.Fatalf("documents on the list's own post %d, want 1", n)
	}
	d := storedDocument(t, f.discoveredFixture, alfaMoved)
	assertComplete(t, d, alfaText())
	sameQuotes(t, d.evidence.Quotes, alfaQuotes()...)
	f.wantDone(t)
}

func TestKnownUnusable(t *testing.T) {
	for _, c := range []struct {
		name           string
		setup          func(t *testing.T, f knownFixture)
		undated        bool
		fetches, calls int
	}{
		{
			name:    "no text",
			setup:   func(_ *testing.T, f knownFixture) { f.pages.pages[alfaRelease] = knownPage{body: htmlPage(nil)} },
			fetches: 1,
		},
		{
			name: "too little text",
			setup: func(_ *testing.T, f knownFixture) {
				f.pages.pages[alfaRelease] = knownPage{body: htmlPage(alfaFacts(1))}
			},
			fetches: 1,
		},
		{
			name: "nothing to quote",
			setup: func(_ *testing.T, f knownFixture) {
				f.pages.pages[alfaRelease] = knownPage{body: htmlPage(alfaFacts(3))}
				f.model.quotes = []string{"unsupported claim that is absent"}
			},
			fetches: 1, calls: 1,
		},
		{
			name:    "unknown kind",
			setup:   func(_ *testing.T, f knownFixture) { f.model.kind = "news" },
			fetches: 1, calls: 1,
		},
		{
			name: "another company",
			setup: func(_ *testing.T, f knownFixture) {
				text := strings.ReplaceAll(strings.Join(alfaFacts(5), " "), "Fiktiva Alfa", "Fiktiva Gamma")
				f.pages.pages[alfaRelease] = knownPage{body: htmlPage([]string{text})}
				f.model.quotes = []string{"Fiktiva Gamma lämnar uppgift nummer 01 om verksamheten."}
			},
			fetches: 1, calls: 1,
		},
		{
			name:    "no date",
			setup:   func(_ *testing.T, f knownFixture) { f.ex.postedAt = time.Time{} },
			undated: true, fetches: 1,
		},
		{
			name:  "blocked domain",
			setup: func(t *testing.T, f knownFixture) { f.block(t, alfaRelease) },
		},
		{
			name: "redirect to a blocked domain",
			setup: func(t *testing.T, f knownFixture) {
				f.pages.pages[alfaRelease] = knownPage{body: htmlPage(alfaText()), final: alfaNews}
				f.block(t, alfaNews)
			},
			fetches: 1,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newKnown(t)
			posted := &alfaPosted
			if c.undated {
				posted = nil
			}
			f.published(t, alfaRelease, oldText(), posted)
			c.setup(t, f)
			f.list(t, alfaRelease)
			before := f.news(t)

			if !f.read(t) {
				t.Error("no work reported")
			}

			f.wantUse(t, c.fetches, c.calls)
			f.wantAttempts(t, alfaInstrument, 1, 1, true)
			f.wantDocuments(t, 0)
			f.wantNews(t, before)
			f.wantDone(t)
		})
	}
}

// News grows old after a week, evidence does not.
func TestKnownIgnoresNewsWindow(t *testing.T) {
	for name, age := range map[string]time.Duration{
		"an hour old":   time.Hour,
		"in the window": (discoveredWindow - 1) * 24 * time.Hour,
		"past it":       (discoveredWindow + 1) * 24 * time.Hour,
		"a year old":    365 * 24 * time.Hour,
	} {
		t.Run(name, func(t *testing.T) {
			f := newKnown(t)
			posted := time.Now().Add(-age).UTC().Truncate(time.Second)
			f.published(t, alfaRelease, oldText(), &posted)
			f.list(t, alfaRelease)
			before := f.news(t)

			f.read(t)

			f.wantUse(t, 1, 1)
			f.wantNews(t, before)
			if n := f.count(t, `SELECT count(*) FROM research_documents WHERE published_at=$1`, posted); n != 1 {
				t.Fatalf("documents with the release's date %d, want 1", n)
			}
			sameQuotes(t, storedDocument(t, f.discoveredFixture, alfaRelease).evidence.Quotes, alfaQuotes()...)
		})
	}
}

func TestKnownRetriesErrors(t *testing.T) {
	down := errors.New("connection refused")
	failing := func(f knownFixture, page, model bool) {
		f.pages.pages[alfaRelease] = knownPage{body: htmlPage(alfaText())}
		f.model.err = nil
		if page {
			f.pages.pages[alfaRelease] = knownPage{err: down}
		}
		if model {
			f.model.err = down
		}
	}
	for _, c := range []struct {
		name                string
		page, model, noText bool
		calls               int
	}{
		{name: "network error", page: true},
		{name: "network error without stored text", page: true, noText: true},
		{name: "model error", model: true, calls: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newKnown(t)
			f.published(t, alfaRelease, oldText(), &alfaPosted)
			if c.noText {
				f.exec(t, `UPDATE raw_posts SET content=content-'content'`)
			}
			f.list(t, alfaRelease)
			before := f.news(t)
			failing(f, c.page, c.model)

			f.readFailing(t, down)
			f.wantUse(t, 1, c.calls)
			f.wantAttempts(t, alfaInstrument, 1, 1, false)
			f.wantDocuments(t, 0)
			f.wantNews(t, before)
			if f.read(t) {
				t.Error("read again before the wait ended")
			}

			failing(f, false, false)
			f.pass(t)
			if !f.read(t) {
				t.Error("no second attempt")
			}
			f.wantUse(t, 2, c.calls+1)
			f.wantAttempts(t, alfaInstrument, 1, 2, false)
			f.wantDocuments(t, 1)
			f.wantNews(t, before)
			f.wantDone(t)
		})

		t.Run(c.name+" three times", func(t *testing.T) {
			f := newKnown(t)
			f.published(t, alfaRelease, oldText(), &alfaPosted)
			if c.noText {
				f.exec(t, `UPDATE raw_posts SET content=content-'content'`)
			}
			f.list(t, alfaRelease)
			failing(f, c.page, c.model)
			for range 3 {
				f.pass(t)
				f.readFailing(t, down)
			}
			f.wantDone(t)
			f.wantUse(t, 3, 3*c.calls)
			f.wantAttempts(t, alfaInstrument, 1, 3, true)
		})
	}
}

// Planned downtime lasts longer than three attempts, so it must not count as one.
func TestKnownWaitsForModel(t *testing.T) {
	l := slog.New(slog.DiscardHandler)
	// The model must be asked, and the outage returned so that polling slows down.
	outage := func(t *testing.T, f knownFixture, down error) {
		t.Helper()
		calls := f.model.calls
		f.model.err = down
		worked, err := f.d.next(t.Context(), l)
		if !worked || !errors.Is(err, down) {
			t.Errorf("worked %v err %v, want work and %v", worked, err, down)
		}
		if f.model.calls != calls+1 {
			t.Errorf("model calls %d, want %d", f.model.calls, calls+1)
		}
	}

	for name, down := range map[string]error{
		"unavailable":         port.ErrUnavailable,
		"peak hours":          port.ErrPeakHours,
		"wrapped unavailable": fmt.Errorf("err ask model: %w", port.ErrUnavailable),
		"wrapped peak hours":  fmt.Errorf("err ask model: %w", port.ErrPeakHours),
		"both":                fmt.Errorf("%w: %w: until later", port.ErrUnavailable, port.ErrPeakHours),
	} {
		t.Run(name, func(t *testing.T) {
			f := newKnown(t)
			f.published(t, alfaRelease, oldText(), &alfaPosted)
			f.list(t, alfaRelease)
			before := f.news(t)

			for range 4 {
				outage(t, f, down)
				f.wantAttempts(t, alfaInstrument, 1, 0, false)
				f.wantDocuments(t, 0)
				f.wantNews(t, before)
				f.exec(t, `UPDATE known_releases SET next_attempt_at=next_attempt_at-interval '59 minutes'`)
				if f.read(t) {
					t.Error("read again within the hour")
				}
				f.pass(t)
			}

			f.model.err = nil
			if !f.read(t) {
				t.Error("not read after the outage")
			}
			f.wantUse(t, 5, 5)
			f.wantAttempts(t, alfaInstrument, 1, 1, false)
			f.wantDocuments(t, 1)
			f.wantNews(t, before)
			f.wantDone(t)
		})
	}

	t.Run("ordinary errors around an outage still count", func(t *testing.T) {
		f := newKnown(t)
		f.published(t, alfaRelease, oldText(), &alfaPosted)
		f.list(t, alfaRelease)
		broken := func(attempts int) {
			t.Helper()
			f.model.err = errors.New("bad answer")
			if !f.read(t) {
				t.Error("no attempt")
			}
			f.wantAttempts(t, alfaInstrument, 1, attempts, false)
			f.pass(t)
		}

		broken(1)
		broken(2)
		outage(t, f, port.ErrUnavailable)
		f.wantAttempts(t, alfaInstrument, 1, 2, false)
		f.pass(t)
		broken(3)

		f.wantDone(t)
		f.wantAttempts(t, alfaInstrument, 1, 3, true)
		f.wantDocuments(t, 0)
	})
}

// The post can change or get another issuer's document while the model reads.
func TestKnownNotArchived(t *testing.T) {
	t.Run("another issuer was first", func(t *testing.T) {
		f := newKnown(t)
		f.published(t, alfaRelease, oldText(), &alfaPosted)
		f.list(t, alfaRelease)
		before := f.news(t)
		var other string
		f.model.during = func() {
			other = f.job(t, "fiktiva_beta", betaInstrument, betaOrigin, alfaRelease)
			k, ok, err := f.d.Service.RawPostStore.ClaimKnown(t.Context())
			if err != nil || !ok {
				t.Fatal("claim for the other issuer", ok, err)
			}
			if ok, err := f.d.Service.RawPostStore.ArchiveKnown(t.Context(), k, "body", "digest", map[string]any{"kind": "report"}); err != nil || !ok {
				t.Fatal("archive for the other issuer", ok, err)
			}
		}

		if !f.read(t) {
			t.Error("no work reported")
		}

		f.wantAttempts(t, alfaInstrument, 1, 1, true)
		f.wantAttempts(t, betaInstrument, 1, 1, false)
		f.wantDocuments(t, 1)
		if owner := f.text(t, `SELECT query_id FROM research_documents`); owner != other {
			t.Errorf("document of job %s, want the other issuer's %s", owner, other)
		}
		f.wantNews(t, before)
		f.wantDone(t)
	})

	t.Run("newer revision", func(t *testing.T) {
		f := newKnown(t)
		f.published(t, alfaRelease, oldText(), &alfaPosted)
		f.list(t, alfaRelease)
		f.model.during = func() { f.exec(t, `UPDATE raw_posts SET revision=revision+1`) }

		if !f.read(t) {
			t.Error("no work reported")
		}

		f.wantAttempts(t, alfaInstrument, 1, 1, true)
		f.wantDocuments(t, 0)

		f.model.during = nil
		if !f.read(t) {
			t.Error("the new revision was not read")
		}
		f.wantAttempts(t, alfaInstrument, 2, 1, false)
		f.wantDocuments(t, 1)
	})
}

func TestDiscoveredReadsKnown(t *testing.T) {
	const fresh = alfaOrigin + "/fresh"
	l := slog.New(slog.DiscardHandler)
	next := func(t *testing.T, f knownFixture, want bool, fetches int) {
		t.Helper()
		worked, err := f.d.next(t.Context(), l)
		if err != nil {
			t.Fatal(err)
		}
		if worked != want {
			t.Errorf("worked %v, want %v", worked, want)
		}
		if len(f.pages.fetched) != fetches {
			t.Errorf("fetched %q, want %d", f.pages.fetched, fetches)
		}
	}

	t.Run("after the pending links", func(t *testing.T) {
		f := newKnown(t)
		f.published(t, alfaRelease, oldText(), &alfaPosted)
		f.list(t, alfaRelease, fresh)

		next(t, f, true, 0)
		if n := f.count(t, `SELECT count(*) FROM raw_posts WHERE url=$1`, fresh); n != 1 {
			t.Fatal("the pending link was not taken first")
		}
		if n := f.count(t, `SELECT count(*) FROM known_releases`); n != 0 {
			t.Error("claimed a known release while a link was pending")
		}
		next(t, f, true, 1)
		f.wantDocuments(t, 1)
		next(t, f, false, 1)
	})

	t.Run("unusable page", func(t *testing.T) {
		f := newKnown(t)
		f.pages.pages[alfaRelease] = knownPage{body: htmlPage(nil)}
		f.published(t, alfaRelease, oldText(), &alfaPosted)
		f.list(t, alfaRelease)

		next(t, f, true, 1)
		f.wantAttempts(t, alfaInstrument, 1, 1, true)
		next(t, f, false, 1)
	})

	t.Run("nothing to do", func(t *testing.T) {
		f := newKnown(t)
		f.published(t, alfaRelease, oldText(), &alfaPosted)
		next(t, f, false, 0)
	})
}

// A release that only the list knows is archived by the list path, and only once.
func TestListPathStaysTheSame(t *testing.T) {
	f := newKnown(t)
	l := slog.New(slog.DiscardHandler)
	list := f.list(t, alfaRelease)
	if ok, err := f.next(t.Context(), l); !ok || err != nil {
		t.Fatal(ok, err)
	}

	check := func() {
		t.Helper()
		f.wantUse(t, 1, 1)
		f.wantDocuments(t, 1)
		if n := f.count(t, `SELECT count(*) FROM raw_posts r JOIN research_documents h ON h.raw_id=r.id AND h.revision=r.revision
 WHERE r.url=$1 AND r.status='rejected' AND r.content IS NULL AND h.query_id=$2`, alfaRelease, list); n != 1 {
			t.Error("the list's post is not a rejected post with a document")
		}
		assertArchivedError(t, f.discoveredFixture, alfaRelease)
		sameQuotes(t, storedDocument(t, f.discoveredFixture, alfaRelease).evidence.Quotes, alfaQuotes()...)
		if n := f.count(t, `SELECT count(*) FROM public_posts WHERE url=$1`, alfaRelease); n != 0 {
			t.Errorf("public posts %d", n)
		}
	}
	check()

	if ok, err := f.d.next(t.Context(), l); ok || err != nil {
		t.Errorf("worked %v again, %v", ok, err)
	}
	check()
	if n := f.count(t, `SELECT count(*) FROM known_releases`); n != 0 {
		t.Errorf("known releases %d, want 0", n)
	}
}
