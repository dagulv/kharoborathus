package source

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
)

type historyModel struct {
	port.LLM
	calls int
	kind  string
	err   error
}

func (m *historyModel) Unmarshal(_ context.Context, _ *slog.Logger, _ port.Request, out any) error {
	m.calls++
	if m.err != nil {
		return m.err
	}
	*out.(*historicalEvidence) = historicalEvidence{Kind: m.kind, Quotes: []string{strings.Split(article, ".")[0], "unsupported claim that is absent"}, Relations: []historicalRelation{
		{"Volvo Cars", "acquires", "Northvolt", strings.Split(article, ".")[0]},
		{"Volvo Cars", "owns", "Imaginary", strings.Split(article, ".")[0]},
	}}
	return nil
}

func TestHistoricalCompanyIntake(t *testing.T) {
	for _, tc := range []struct {
		name, kind        string
		parent            bool
		days, calls, docs int
	}{
		{"stale news", "announcement", true, 8, 0, 0},
		{"recent", "announcement", false, 6, 0, 0},
		{"irrelevant", "other", false, 9, 1, 0},
		{"filing", "report", false, 45, 1, 1},
		{"disclosure", "announcement", false, 120, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := discoveredSetup(t)
			ctx := t.Context()
			m := &historyModel{kind: tc.kind}
			f.d.Service.HistoryLLM = m
			srv := pageServer(t)
			url := srv.URL + "/a"
			f.ex.postedAt = time.Now().AddDate(0, 0, -tc.days)
			ds := discovery.NewStore(f.db)
			id, err := ds.QueueResearch(ctx, discovery.Approval{Company: "volvo_cars", Instrument: 1, Lang: "sv", Query: "Volvo Cars"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.parent {
				f.queue(t, url)
			} else {
				if err := ds.SaveResults(ctx, id, []discovery.SearchResult{{URL: url}}); err != nil {
					t.Fatal(err)
				}
				if _, err := ds.SaveKept(ctx, discovery.SearchItem{ID: id}, []int{0}, []string{url}); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := f.next(ctx, slog.Default()); !ok || err != nil {
				t.Fatal(ok, err)
			}
			if m.calls != tc.calls || f.count(t, "select count(*) from research_documents") != tc.docs {
				t.Fatalf("calls=%d docs=%d", m.calls, f.count(t, "select count(*) from research_documents"))
			}
			status := domain.StatusRejected
			if tc.days < 7 {
				status = domain.StatusAccepted
			}
			if f.count(t, "select count(*) from raw_posts where url=$1 and status=$2", url, status) != 1 {
				t.Fatal("unexpected news status")
			}
			if tc.docs == 0 {
				return
			}
			assertArchivedError(t, f, url)
			raw, err := ds.History(ctx, id, 0)
			if err != nil || !strings.Contains(string(raw), "acquires") || strings.Contains(string(raw), "Imaginary") || strings.Contains(string(raw), "unsupported claim") {
				t.Fatal(string(raw), err)
			}
			if f.count(t, "select count(*) from posts where url=$1", url) != 0 || f.count(t, "select count(*) from edges") != 0 {
				t.Fatal("published research")
			}
			for _, instrument := range []int64{1, 2} {
				shared, err := ds.QueueResearch(ctx, discovery.Approval{Company: "volvo_cars", Instrument: instrument, Lang: "sv", Query: "Volvo Cars report"})
				if err != nil {
					t.Fatal(err)
				}
				if err := ds.SaveResults(ctx, shared, []discovery.SearchResult{{URL: url}}); err != nil {
					t.Fatal(err)
				}
				if _, err := ds.SaveKept(ctx, discovery.SearchItem{ID: shared}, []int{0}, []string{url}); err != nil {
					t.Fatal(err)
				}
				if got, err := ds.History(ctx, shared, 0); err != nil || strings.Contains(string(got), "acquires") != (instrument == 1) {
					t.Fatal("shared URL scope", string(got), err)
				}
			}
			if tc.kind == "report" {
				_, err = f.db.Exec(ctx, "update raw_posts set revision=revision+1 where url=$1", url)
			} else {
				_, err = f.db.Exec(ctx, `INSERT INTO sources(domain_id,adapter,url,enabled) SELECT domain_id,'rss',url,false FROM research_documents`)
			}
			if err != nil {
				t.Fatal(err)
			}
			if raw, err = ds.History(ctx, id, 0); err != nil || strings.Contains(string(raw), "acquires") {
				t.Fatal("stale or blocked evidence", string(raw), err)
			}
		})
	}
}

func assertArchivedError(t *testing.T, f discoveredFixture, url string) {
	t.Helper()

	var got string
	if err := f.db.QueryRow(t.Context(), "select coalesce(last_error,'') from raw_posts where url=$1", url).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "archived for research" {
		t.Errorf("last_error %q, want %q", got, "archived for research")
	}
}

// A release list only feeds the private archive, whatever the age of the release.
func TestReleaseListIntake(t *testing.T) {
	down := errors.New("model down")
	for _, tc := range []struct {
		name, kind string
		// Age of the release; 0 means the page has no date.
		days, calls, docs int
		override, noModel bool
		// The company is blocked after the list job is queued.
		blocked bool
		err     error
		status  string
	}{
		{name: "fresh announcement", kind: "announcement", days: 2, calls: 1, docs: 1, status: domain.StatusRejected},
		{name: "old report", kind: "report", days: 45, calls: 1, docs: 1, status: domain.StatusRejected},
		{name: "fresh irrelevant", kind: "other", days: 2, calls: 1, status: domain.StatusRejected},
		{name: "no date", kind: "announcement", status: domain.StatusRejected},
		{name: "model error", kind: "announcement", days: 2, calls: 1, err: down, status: domain.StatusPending},
		{name: "fresh admin override", kind: "announcement", days: 2, calls: 1, docs: 1, override: true, status: domain.StatusRejected},
		{name: "old admin override", kind: "report", days: 45, calls: 1, docs: 1, override: true, status: domain.StatusRejected},
		{name: "no history model", kind: "announcement", days: 2, noModel: true, status: domain.StatusRejected},
		{name: "blocked company", kind: "announcement", days: 2, blocked: true, status: domain.StatusRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := discoveredSetup(t)
			ctx := t.Context()
			l := slog.New(slog.DiscardHandler)
			m := &historyModel{kind: tc.kind, err: tc.err}
			if !tc.noModel {
				f.d.Service.HistoryLLM = m
			}
			url := pageServer(t).URL + "/a"
			f.ex.postedAt = time.Time{}
			if tc.days > 0 {
				f.ex.postedAt = time.Now().AddDate(0, 0, -tc.days)
			}
			ds := discovery.NewStore(f.db)
			id, err := ds.QueueResearch(ctx, discovery.Approval{Company: "volvo_cars", Instrument: 1, Lang: "sv", Query: "https://mfn.se/beq/a/qbim"})
			if err != nil {
				t.Fatal(err)
			}
			if err := ds.SaveResults(ctx, id, []discovery.SearchResult{{URL: url}}); err != nil {
				t.Fatal(err)
			}
			if _, err := ds.SaveKept(ctx, discovery.SearchItem{ID: id}, []int{0}, []string{url}); err != nil {
				t.Fatal(err)
			}
			if tc.blocked {
				if _, err := f.db.Exec(ctx, "insert into entities(key,name,kind,status,enabled) values('volvo_cars','Volvo Cars','company','active',false)"); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := f.d.next(ctx, l); !ok || err != nil {
				t.Fatal(ok, err)
			}
			if tc.override {
				if _, err := f.db.Exec(ctx, "update raw_posts set manual_override=true where url=$1", url); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.process(ctx, l); !errors.Is(err, tc.err) {
				t.Fatalf("err %v, want %v", err, tc.err)
			}

			p, err := f.d.Service.RawPostStore.GetRawPost(ctx, f.rawPostID(t, url))
			if err != nil {
				t.Fatal(err)
			}
			if p.Status != tc.status {
				t.Errorf("raw status %q, want %q", p.Status, tc.status)
			}
			if docs := f.count(t, "select count(*) from research_documents"); m.calls != tc.calls || docs != tc.docs {
				t.Errorf("calls=%d docs=%d, want calls=%d docs=%d", m.calls, docs, tc.calls, tc.docs)
			}
			if n := f.count(t, "select count(*) from posts where url=$1", url); n != 0 {
				t.Errorf("public posts %d", n)
			}
			// Source matching would propose a source for the new domain.
			if n := f.count(t, "select count(*) from sources where status='proposed'"); n != 0 {
				t.Errorf("proposed sources %d", n)
			}
			if n := f.count(t, "select count(*) from edges"); n != 0 {
				t.Errorf("edges %d", n)
			}
			if tc.docs == 0 {
				return
			}
			assertArchivedError(t, f, url)
			if raw, err := ds.History(ctx, id, 0); err != nil || !strings.Contains(string(raw), "acquires") {
				t.Error("not in the list job's history", string(raw), err)
			}
		})
	}
}

func TestHistoricalRoles(t *testing.T) {
	const text = "Qbim announced its quarterly results. Certified Adviser: Bergs Securities AB"
	e := historicalEvidence{Kind: "report", Quotes: []string{text}, Relations: []historicalRelation{
		{"Qbim", "partners_with", "Bergs Securities AB", "Certified Adviser: Bergs Securities AB"},
		{"Qbim", "owns", "Other AB", "Other AB is not mentioned in this article."},
	}}
	if !e.validate("qbim", "", text, 4) || len(e.Relations) != 1 || e.Relations[0].Type != "certified_adviser_for" || e.Relations[0].From != "Bergs Securities AB" {
		t.Fatal(e)
	}
	if e.validate("qbi", "", text, 4) {
		t.Fatal("partial issuer match")
	}
	r := historicalRelation{From: "SpectrumOne", To: "Qbim", Type: "invests_in", Quote: "SpectrumOne har lämnat ett garantiåtagande."}
	if r.supportedRole(r.From) {
		t.Fatal("guarantee treated as investment")
	}
}

const (
	releaseOrigin = "https://mfn.se/beq/a/qbim"
	issuerSite    = "https://qbim.example/press"
	searchQuery   = "QBIM AB nyemission"

	authorisation = "Styrelsen i Qbim har idag, med stöd av bemyndigandet, beslutat om en emission av högst 8 000 000 aktier."
	shareCount    = "Genom emissionen ökar antalet aktier i Qbim från 87 527 382 till högst 95 527 382."
)

// An ordinary feed that finds a release the list could not read must not make it news.
func TestFeedFindsFailedRelease(t *testing.T) {
	const (
		quote   = "Fiktivia AB har idag beslutat om en emission av högst 8 000 000 aktier."
		content = quote + " Likviden ska finansiera bolagets fortsatta utveckling under nästa år."
	)
	for _, tc := range []struct {
		name, path string
		// The list job's page has no text.
		empty  bool
		status string
	}{
		{"list fetch failed", "/missing", false, domain.StatusFailed},
		{"list page had no text", "/a", true, domain.StatusMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := discoveredSetup(t)
			ctx := t.Context()
			l := slog.New(slog.DiscardHandler)
			m := &quoteModel{kind: "announcement", quotes: []string{quote}}
			f.d.Service.HistoryLLM = m
			f.ex.empty = tc.empty
			url := pageServer(t).URL + tc.path

			ds := discovery.NewStore(f.db)
			id, err := ds.QueueResearch(ctx, discovery.Approval{Company: "fiktivia", Instrument: 1, Lang: "sv", Query: "https://lists.example/releases/fiktivia"})
			if err != nil {
				t.Fatal(err)
			}
			if err := ds.SaveResults(ctx, id, []discovery.SearchResult{{URL: url}}); err != nil {
				t.Fatal(err)
			}
			if _, err := ds.SaveKept(ctx, discovery.SearchItem{ID: id}, []int{0}, []string{url}); err != nil {
				t.Fatal(err)
			}
			if ok, err := f.next(ctx, l); !ok || err != nil {
				t.Fatal(ok, err)
			}
			rawID := f.rawPostID(t, url)
			listed, err := f.d.Service.RawPostStore.GetRawPost(ctx, rawID)
			if err != nil || listed.Status != tc.status || m.request.Prompt != "" {
				t.Fatalf("list attempt: status %q, model asked %v, %v", listed.Status, m.request.Prompt != "", err)
			}

			var sourceID string
			if err := f.db.QueryRow(ctx, "select id from sources").Scan(&sourceID); err != nil {
				t.Fatal(err)
			}
			posted := time.Now().AddDate(0, 0, -2)
			if _, err := f.d.Service.claim(ctx, domain.RawPost{
				URL: url, Lang: "sv", SourceID: sourceID, Title: "Fiktivia beslutar om emission", Content: "<p>" + content + "</p>", PostedAt: &posted,
			}); err != nil {
				t.Fatal(err)
			}
			if err := f.process(ctx, l); err != nil {
				t.Fatal(err)
			}

			p, err := f.d.Service.RawPostStore.GetRawPost(ctx, rawID)
			if err != nil {
				t.Fatal(err)
			}
			if p.Status != domain.StatusRejected || p.DiscoveryPostID != listed.DiscoveryPostID || p.SourceID != "" {
				t.Errorf("status %q discovery post %q source %q, want rejected %q and no source", p.Status, p.DiscoveryPostID, p.SourceID, listed.DiscoveryPostID)
			}
			if n := f.count(t, "select count(*) from public_posts where url=$1", url); n != 0 {
				t.Errorf("public posts %d", n)
			}
			// Accepted work is what gets published.
			if _, ok, err := f.d.Service.RawPostStore.ClaimWork(ctx, domain.StatusAccepted); err != nil || ok {
				t.Errorf("waiting for publication %v, %v", ok, err)
			}
			if n := f.count(t, "select count(*) from research_documents where url=$1 and query_id=$2", url, id); n != 1 {
				t.Fatalf("research documents %d, want 1", n)
			}
			if d := storedDocument(t, f, url); d.body != content {
				t.Errorf("archived %q, want the feed's text", d.body)
			}
			assertArchivedError(t, f, url)
		})
	}
}

// quoteModel answers with the given quotes and keeps the request.
type quoteModel struct {
	port.LLM
	kind      string
	quotes    []string
	relations []historicalRelation
	request   port.Request
}

func (m *quoteModel) Unmarshal(_ context.Context, _ *slog.Logger, r port.Request, out any) error {
	m.request = r
	*out.(*historicalEvidence) = historicalEvidence{Kind: m.kind, Quotes: slices.Clone(m.quotes), Relations: slices.Clone(m.relations)}
	return nil
}

// releasePage serves one page for any address, since an origin must be https.
type releasePage string

func (p releasePage) Page(_ context.Context, _ *slog.Logger, url string) ([]byte, string, error) {
	return []byte(p), url, nil
}

type pageExtractor struct{ *discoveredExtractor }

func (pageExtractor) Content(_ context.Context, _ *slog.Logger, _ domain.Domain, _ string, page []byte) (string, error) {
	return string(page), nil
}

// filler is n sentences the capital rule never adds.
func filler(n int) []string {
	out := []string{}
	for i := range n {
		out = append(out, fmt.Sprintf("Qbim lämnar uppgift nummer %02d om verksamheten.", i+1))
	}
	return out
}

func htmlPage(sentences []string) releasePage {
	return releasePage("<html lang=\"sv\"><body><p>" + strings.Join(sentences, "</p><p>") + "</p></body></html>")
}

// releaseIntake runs one kept search result through intake.
func releaseIntake(t *testing.T, m *quoteModel, query, url string, registry bool, pages port.PageFetcher) discoveredFixture {
	t.Helper()
	f := discoveredSetup(t)
	ctx := t.Context()
	l := slog.New(slog.DiscardHandler)
	f.d.Service.HistoryLLM = m
	f.d.Service.Pages = pages
	f.d.Service.Extractor = pageExtractor{f.ex}
	f.ex.postedAt = time.Now().AddDate(0, 0, -45)
	if registry {
		if _, err := f.db.Exec(ctx, `INSERT INTO research_registry(digest,snapshot,expires_at) VALUES('fixture',
 '{"Observed":"2026-12-01T00:00:00Z","MaxAgeDays":30,"Issuers":[
 {"company":"qbim","name":"QBIM AB","ticker":"QBIM","instrument":2592,"Origins":["https://mfn.se/beq/a/qbim","https://qbim.example/press"]}]}',
 now()+interval '1 day')`); err != nil {
			t.Fatal(err)
		}
	}
	ds := discovery.NewStore(f.db)
	id, err := ds.QueueResearch(ctx, discovery.Approval{Company: "qbim", Instrument: 2592, Lang: "sv", Query: query})
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.SaveResults(ctx, id, []discovery.SearchResult{{URL: url}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.SaveKept(ctx, discovery.SearchItem{ID: id}, []int{0}, []string{url}); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.next(ctx, l); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if m.request.Prompt == "" {
		t.Fatal("model not asked")
	}
	return f
}

// archiveRelease returns the saved quotes, or false when nothing was saved.
func archiveRelease(t *testing.T, m *quoteModel, query, url string, registry bool, sentences []string) ([]string, bool) {
	t.Helper()
	f := releaseIntake(t, m, query, url, registry, htmlPage(sentences))
	if f.count(t, "select count(*) from research_documents where url=$1", url) == 0 {
		return nil, false
	}
	return storedDocument(t, f, url).evidence.Quotes, true
}

type document struct {
	body, digest string
	evidence     historicalEvidence
}

func storedDocument(t *testing.T, f discoveredFixture, url string) (d document) {
	t.Helper()
	var raw []byte
	if err := f.db.QueryRow(t.Context(), "select body,digest,evidence from research_documents where url=$1", url).Scan(&d.body, &d.digest, &raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &d.evidence); err != nil {
		t.Fatal(err)
	}
	return d
}

// The model reads the first 40,000 characters; the archive keeps everything.
const readLimit = 40000

// longSentences is n sentences of 306 characters, twice that in bytes.
func longSentences(n int) []string {
	return slices.Repeat([]string{"Qbim " + strings.Repeat("å", 300) + "."}, n)
}

// endingAt places last so that it ends on character end of the joined body.
func endingAt(end int, last string) []string {
	out := append(filler(1), longSentences(90)...)
	pad := end - utf8.RuneCountInString(strings.Join(out, " ")) - utf8.RuneCountInString(last) - 2
	return append(out, "Qbim "+strings.Repeat("ö", pad-6)+".", last)
}

// assertComplete checks that nothing was cut from the stored body or its digest.
func assertComplete(t *testing.T, d document, sentences []string) {
	t.Helper()
	body := strings.Join(sentences, " ")
	if d.body != body {
		t.Errorf("stored %d characters, want %d", utf8.RuneCountInString(d.body), utf8.RuneCountInString(body))
	}
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(body)))); d.digest != want {
		t.Errorf("digest %s, want %s", d.digest, want)
	}
}

func TestHistoryReadLimit(t *testing.T) {
	const (
		last    = "Qbim lämnar en sista uppgift vid gränsen."
		another = "https://news.example/qbim"
	)
	first := filler(1)[0]
	// 150 long sentences put what follows past the limit.
	late := func(sentence string) []string {
		return append(append(filler(1), longSentences(150)...), sentence)
	}

	for _, c := range []struct {
		name, query, url string
		model, body      []string
		want             []string
	}{
		{
			name: "capital sentence past the limit is not added", query: releaseOrigin, url: releaseOrigin + "/release",
			model: []string{first}, body: append(append([]string{authorisation}, late(shareCount)...), filler(2)...),
			want: []string{first, authorisation},
		},
		{
			name: "model quote past the limit", query: releaseOrigin, url: releaseOrigin + "/release",
			model: []string{first, last}, body: late(last), want: []string{first},
		},
		{
			name: "model quote past the limit on another site", query: searchQuery, url: another,
			model: []string{first, last}, body: late(last), want: []string{first},
		},
		{
			name: "quote ending on the limit", query: releaseOrigin, url: releaseOrigin + "/release",
			model: []string{first, last}, body: endingAt(readLimit, last), want: []string{first, last},
		},
		{
			name: "quote ending one past the limit", query: releaseOrigin, url: releaseOrigin + "/release",
			model: []string{first, last}, body: endingAt(readLimit+1, last), want: []string{first},
		},
		{
			// Past 40,000 bytes, but not 40,000 characters.
			name: "limit counts characters", query: releaseOrigin, url: releaseOrigin + "/release",
			model: []string{first}, body: append(append(filler(1), longSentences(100)...), shareCount),
			want: []string{first, shareCount},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &quoteModel{kind: "announcement", quotes: c.model}
			f := releaseIntake(t, m, c.query, c.url, true, htmlPage(c.body))
			d := storedDocument(t, f, c.url)
			sameQuotes(t, d.evidence.Quotes, c.want...)
			assertComplete(t, d, c.body)
		})
	}

	t.Run("relation quote past the limit", func(t *testing.T) {
		const (
			early = "Qbim äger hela bolaget Tidig AB sedan tidigare."
			after = "Qbim äger hela bolaget Sen AB sedan tidigare."
		)
		m := &quoteModel{kind: "announcement", quotes: []string{early}, relations: []historicalRelation{
			{"Qbim", "owns", "Tidig AB", early},
			{"Qbim", "owns", "Sen AB", after},
		}}
		body := append(append([]string{early}, longSentences(150)...), after)
		url := releaseOrigin + "/release"
		d := storedDocument(t, releaseIntake(t, m, releaseOrigin, url, true, htmlPage(body)), url)
		if r := d.evidence.Relations; len(r) != 1 || r[0].To != "Tidig AB" {
			t.Errorf("relations %+v", r)
		}
	})
}

// redirectPage serves its page from another address than the requested one.
type redirectPage struct {
	releasePage
	final string
}

func (p redirectPage) Page(context.Context, *slog.Logger, string) ([]byte, string, error) {
	return []byte(p.releasePage), p.final, nil
}

func TestReleaseListRedirect(t *testing.T) {
	const (
		from = releaseOrigin + "/release"
		to   = releaseOrigin + "/release-new"
	)
	m := &quoteModel{kind: "announcement", quotes: []string{authorisation}}
	f := releaseIntake(t, m, releaseOrigin, from, true, redirectPage{htmlPage(append(filler(3), authorisation)), to})

	sameQuotes(t, storedDocument(t, f, to).evidence.Quotes, authorisation)
	p, err := f.d.Service.RawPostStore.GetRawPost(t.Context(), f.rawPostID(t, to))
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != domain.StatusRejected {
		t.Errorf("raw status %q", p.Status)
	}
	if n := f.count(t, "select count(*) from posts where url in ($1,$2)", from, to); n != 0 {
		t.Errorf("public posts %d", n)
	}
}

func TestReleaseListResync(t *testing.T) {
	for name, override := range map[string]bool{"plain": false, "override": true} {
		t.Run(name, func(t *testing.T) {
			const url = releaseOrigin + "/release"
			m := &quoteModel{kind: "announcement", quotes: []string{authorisation}}
			f := releaseIntake(t, m, releaseOrigin, url, true, htmlPage(append(filler(3), authorisation)))
			id := f.rawPostID(t, url)
			m.request = port.Request{}

			p := f.resync(t, id, override)

			if m.request.Prompt == "" {
				t.Fatal("not ingested again")
			}
			if p.Status != domain.StatusRejected {
				t.Errorf("raw status %q", p.Status)
			}
			// One per revision.
			if n := f.count(t, "select count(*) from research_documents where url=$1", url); n != 2 {
				t.Errorf("documents %d", n)
			}
			if n := f.count(t, "select count(*) from posts where url=$1", url); n != 0 {
				t.Errorf("public posts %d", n)
			}
		})
	}
}

func sameQuotes(t *testing.T, got []string, want ...string) {
	t.Helper()
	got, want = slices.Clone(got), slices.Clone(want)
	for _, s := range [][]string{got, want} {
		for i := range s {
			s[i] = strings.TrimSuffix(s[i], ".")
		}
		slices.Sort(s)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %d quotes %q, want %d %q", len(got), got, len(want), want)
	}
}

func TestIssuerQuoteLimit(t *testing.T) {
	model := filler(14)
	body := append(filler(14), authorisation, shareCount)
	for _, c := range []struct {
		name, query, url string
		registry, issuer bool
	}{
		{"list release", releaseOrigin, releaseOrigin + "/release", true, true},
		{"searched release", searchQuery, releaseOrigin + "/release", true, true},
		{"second origin", searchQuery, issuerSite + "/release", true, true},
		{"another site", searchQuery, "https://news.example/qbim", true, false},
		{"list release off the origins", releaseOrigin, "https://news.example/qbim", true, false},
		{"path like an origin", searchQuery, releaseOrigin + "-other/release", true, false},
		{"no registry", releaseOrigin, releaseOrigin + "/release", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &quoteModel{kind: "announcement", quotes: append([]string{"unsupported claim that is absent"}, model...)}
			got, saved := archiveRelease(t, m, c.query, c.url, c.registry, body)
			if !saved {
				t.Fatal("not saved")
			}
			const figures = "Also quote customer, licence, user and order figures."
			if strings.Contains(m.request.System, figures) != c.issuer {
				t.Errorf("prompt asks for customer figures: %v, want %v", !c.issuer, c.issuer)
			}
			asked := strings.ToLower(m.request.System)
			twelve := regexp.MustCompile(`\b(12|twelve)\b`).MatchString(asked)
			if !c.issuer {
				if !slices.Equal(got, model[:4]) {
					t.Errorf("got %q, want the first four", got)
				}
				if twelve || !regexp.MustCompile(`\b(4|four)\b`).MatchString(asked) {
					t.Errorf("prompt does not ask for four: %s", asked)
				}
				return
			}
			sameQuotes(t, got, append(slices.Clone(model[:10]), authorisation, shareCount)...)
			if !twelve || !strings.Contains(asked, "issue price") || !strings.Contains(asked, "authori") {
				t.Errorf("prompt for an issuer release: %s", asked)
			}
		})
	}
}

func TestIssuerCapitalQuotes(t *testing.T) {
	capital := []string{authorisation, shareCount}
	six := []string{}
	for i := range 6 {
		six = append(six, fmt.Sprintf("Bemyndigande nummer %d i Qbim avser %d0 000 000 aktier.", i+1, i+1))
	}
	spaced := strings.ReplaceAll(authorisation, " med stöd", "  \n med\tstöd")
	for _, c := range []struct {
		name, kind  string
		model, body []string
		// nil means nothing is saved.
		want []string
	}{
		{
			name: "added to the model's quotes", kind: "report", model: filler(3), body: append(filler(3), capital...),
			want: append(filler(3), capital...),
		},
		{name: "no capital sentences", kind: "announcement", model: filler(14), body: filler(14), want: filler(12)},
		{
			name: "no model quotes", kind: "announcement", body: append(filler(3), capital...),
			want: capital,
		},
		{
			name: "no valid model quote", kind: "announcement", model: []string{"unsupported claim that is absent", "Qbim"},
			body: append(filler(3), capital...), want: capital,
		},
		{
			name: "other kind on an issuer release", kind: "other", model: filler(3), body: append(filler(3), capital...),
			want: append(filler(3), capital...),
		},
		{name: "nothing to quote", kind: "announcement", body: filler(3)},
		{
			name: "already quoted", kind: "announcement",
			model: []string{spaced, filler(1)[0]}, body: append(filler(1), capital...),
			want: append(filler(1), capital...),
		},
		{
			name: "quoted past the limit", kind: "announcement",
			model: append(filler(13), authorisation), body: append(filler(13), capital...),
			want: append(filler(10), capital...),
		},
		{
			// Making room for the other sentence must not drop this one.
			name: "quoted last within the limit", kind: "announcement",
			model: append(filler(11), authorisation), body: append(filler(11), capital...),
			want: append(filler(10), capital...),
		},
		{
			name: "four added at most", kind: "announcement", model: filler(14), body: append(filler(14), six...),
			want: append(filler(8), six[:4]...),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &quoteModel{kind: c.kind, quotes: c.model}
			got, saved := archiveRelease(t, m, releaseOrigin, releaseOrigin+"/release", true, c.body)
			if saved != (c.want != nil) {
				t.Fatalf("saved %v %q", saved, got)
			}
			if saved {
				sameQuotes(t, got, c.want...)
			}
		})
	}

	t.Run("another site with only capital sentences", func(t *testing.T) {
		m := &quoteModel{kind: "announcement"}
		if got, saved := archiveRelease(t, m, searchQuery, "https://news.example/qbim", true, append(filler(3), capital...)); saved {
			t.Error("saved", got)
		}
	})
}

// guarantors is n valid relations, each with the sentence that supports it.
func guarantors(n int) (relations []historicalRelation, sentences []string) {
	for i := range n {
		name := fmt.Sprintf("Garant %02d AB", i+1)
		sentence := name + " har lämnat ett garantiåtagande till Qbim."
		relations = append(relations, historicalRelation{name, "guarantees_issue", "Qbim", sentence})
		sentences = append(sentences, sentence)
	}
	return relations, sentences
}

func TestRelationLimit(t *testing.T) {
	const (
		issuerPrompt = "Return at most 12 relations, private persons first."
		news         = "https://news.example/qbim"
		release      = releaseOrigin + "/release"
	)
	for _, c := range []struct {
		name, query, url string
		registry, issuer bool
		given, want      int
	}{
		{"six", releaseOrigin, release, true, true, 6, 6},
		{"eight named guarantors", releaseOrigin, release, true, true, 8, 8},
		{"nine", releaseOrigin, release, true, true, 9, 9},
		{"twelve", releaseOrigin, release, true, true, 12, 12},
		{"thirteen", releaseOrigin, release, true, true, 13, 12},
		{"searched release", searchQuery, release, true, true, 13, 12},
		{"second origin", searchQuery, issuerSite + "/release", true, true, 13, 12},
		{"another site", searchQuery, news, true, false, 13, 6},
		{"list release off the origins", releaseOrigin, news, true, false, 13, 6},
		{"no registry", releaseOrigin, release, false, false, 13, 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			relations, sentences := guarantors(c.given)
			m := &quoteModel{kind: "announcement", quotes: []string{authorisation}, relations: relations}
			f := releaseIntake(t, m, c.query, c.url, c.registry, htmlPage(append([]string{authorisation}, sentences...)))

			if got := storedDocument(t, f, c.url).evidence.Relations; !slices.Equal(got, relations[:c.want]) {
				t.Errorf("saved %d relations %+v, want the first %d", len(got), got, c.want)
			}
			if asked := strings.Contains(m.request.System, issuerPrompt); asked != c.issuer {
				t.Errorf("prompt asks for 12 relations: %v, want %v", asked, c.issuer)
			}
		})
	}

	t.Run("invalid relations take no room", func(t *testing.T) {
		valid, sentences := guarantors(12)
		invalid := []historicalRelation{
			{"Garant 90 AB", "guarantees_issue", "Qbim", "Garant 90 AB har lämnat ett garantiåtagande till Qbim."},
			{"Qbim", "owns", "Qbim", sentences[0]},
		}
		m := &quoteModel{kind: "announcement", quotes: []string{authorisation}, relations: append(invalid, valid...)}
		f := releaseIntake(t, m, releaseOrigin, release, true, htmlPage(append([]string{authorisation}, sentences...)))

		if got := storedDocument(t, f, release).evidence.Relations; !slices.Equal(got, valid) {
			t.Errorf("saved %d relations %+v, want %d", len(got), got, len(valid))
		}
	})
}

// A company's own release is kept even when the model calls it "other".
func TestIssuerReleaseKind(t *testing.T) {
	const (
		licences = `Qbim Aktiebolag ("Qbim") rapporterar 235 betalande Q-Sales-licenser per den 6 december, jämfört med 215 föregående månad.`
		shortest = "Qbim har 5 kunder nu"
		tooShort = "Qbim har 5 kunder i"
		release  = releaseOrigin + "/release"
		news     = "https://news.example/qbim"
	)
	relations, support := guarantors(2)
	body := slices.Concat([]string{licences}, support, filler(3))
	quoted := []string{licences}
	invalid := []string{"unsupported claim that is absent", "Qbim", tooShort}

	for _, c := range []struct {
		name, kind, query, url string
		registry               bool
		model, body            []string
		// Empty means nothing is saved.
		want string
	}{
		{"other on a list release", "other", releaseOrigin, release, true, quoted, body, "announcement"},
		{"other on a searched release", "other", searchQuery, release, true, quoted, body, "announcement"},
		{"other on the second origin", "other", searchQuery, issuerSite + "/release", true, quoted, body, "announcement"},
		{
			"other with the shortest quote", "other", releaseOrigin, release, true,
			[]string{shortest}, slices.Concat([]string{shortest + "."}, support, filler(3)), "announcement",
		},
		{"report", "report", releaseOrigin, release, true, quoted, body, "report"},
		{"announcement", "announcement", releaseOrigin, release, true, quoted, body, "announcement"},
		{"empty kind", "", releaseOrigin, release, true, quoted, body, ""},
		{"unknown kind", "news", releaseOrigin, release, true, quoted, body, ""},
		{"unknown kind on a searched release", "unknown", searchQuery, release, true, quoted, body, ""},
		{"other without quotes", "other", releaseOrigin, release, true, nil, body, ""},
		{
			"other with only invalid quotes", "other", releaseOrigin, release, true,
			invalid, slices.Concat([]string{tooShort + "."}, support, filler(3)), "",
		},
		{"other on another site", "other", searchQuery, news, true, quoted, body, ""},
		{"other from a list off the origins", "other", releaseOrigin, news, true, quoted, body, ""},
		{"other on a path like an origin", "other", searchQuery, releaseOrigin + "-other/release", true, quoted, body, ""},
		{"other without registry", "other", releaseOrigin, release, false, quoted, body, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &quoteModel{kind: c.kind, quotes: c.model, relations: relations}
			f := releaseIntake(t, m, c.query, c.url, c.registry, htmlPage(c.body))

			docs := f.count(t, "select count(*) from research_documents where url=$1", c.url)
			if c.want == "" {
				if docs != 0 {
					t.Errorf("saved %+v", storedDocument(t, f, c.url).evidence)
				}
				return
			}
			if docs != 1 {
				t.Fatalf("documents %d, want 1", docs)
			}
			got := storedDocument(t, f, c.url).evidence
			if got.Kind != c.want {
				t.Errorf("kind %q, want %q", got.Kind, c.want)
			}
			sameQuotes(t, got.Quotes, c.model...)
			if !slices.Equal(got.Relations, relations) {
				t.Errorf("relations %+v, want %+v", got.Relations, relations)
			}
		})
	}
}
