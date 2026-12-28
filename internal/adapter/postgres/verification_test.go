package postgres

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

func TestVerifiedResearch(t *testing.T) {
	f := entityDB(t)
	ctx := t.Context()
	v := domain.RegistryIssuer{Company: "qbim", Name: "QBIM AB", Instrument: 2592, Ticker: "QBIM", ISIN: "SE0025667009", OrgNr: "556944-6981", RegistryURL: "https://registry.example/issuer"}
	d := domain.DirectoryIdentity{Instrument: 2592, Ticker: "QBIM", ISIN: v.ISIN, Source: "test"}
	bad := d
	bad.Ticker = "OTHER"
	if !errors.Is(f.s.VerifyIssuer(ctx, v, bad), ErrVerification) {
		t.Fatal("mismatched ticker")
	}
	for range 2 {
		if err := f.s.VerifyIssuer(ctx, v, d); err != nil {
			t.Fatal(err)
		}
	}
	other := v
	other.Name = "Other"
	other.Company = "other"
	if err := f.s.VerifyIssuer(ctx, other, d); err == nil {
		t.Fatal("duplicate ownership")
	}
	if _, err := f.s.GetPublic(ctx, "other"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("orphan issuer", err)
	}
	f.exec(`INSERT INTO discovery_search_queries(normalized_entity,action,query,research_key,instrument_id,research_lang) VALUES('qbim','depth','QBIM','fixture',2592,'sv')`,
		`INSERT INTO raw_posts(url,domain_id,lang,status) SELECT 'https://d1.example/report',id,'sv','rejected' FROM domains WHERE base_url='https://d1.example'`,
		`INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,q.id,r.domain_id,r.url,'QBIM',now()-interval '30 days','QBIM samarbetar med United Spaces',repeat('a',64),
 '{"relations":[{"from":"QBIM","to":"United Spaces","type":"partners_with","quote":"QBIM samarbetar med United Spaces"}]}'
 FROM raw_posts r CROSS JOIN discovery_search_queries q`)
	r := domain.RelationReview{From: "QBIM", To: "United Spaces", Type: "partners_with", CounterpartyKey: "united_spaces", ReviewURL: "https://issuer.example/confirm", Digest: strings.Repeat("a", 64), Quote: "QBIM samarbetar med United Spaces"}
	if err := f.db.QueryRow(ctx, "select raw_id,revision from research_documents").Scan(&r.RawID, &r.Revision); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		x := r
		switch i {
		case 0:
			x.Quote += "!"
		case 1:
			x.Revision++
		case 2:
			x.Type = "invests_in"
		case 3:
			x.Digest = strings.Repeat("b", 64)
		}
		if _, err := f.s.PromoteResearch(ctx, x); !errors.Is(err, ErrVerification) {
			t.Fatal(i, err)
		}
	}
	id, err := f.s.PromoteResearch(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := f.s.PromoteResearch(ctx, r); err != nil || id != again {
		t.Fatal(again, err)
	}
	e, err := f.s.GetPublic(ctx, "qbim")
	if err != nil || len(e.VerifiedIssuers) != 1 || len(e.Edges) != 1 || len(e.Edges[0].Evidence) != 1 || e.Edges[0].Evidence[0].RawID != r.RawID {
		t.Fatal(e, err)
	}
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	families, _, err := (CaseReader{Tx: tx, Known: time.Now().Add(time.Minute)}).Families(ctx, e.ID)
	tx.Rollback(ctx)
	if err != nil || len(families) != 1 || len(families[0].Facts) != 1 {
		t.Fatal(families, err)
	}
	f.exec("UPDATE raw_posts SET revision=revision+1")
	if current, err := f.s.GetPublic(ctx, "qbim"); err != nil || len(current.Edges) != 0 {
		t.Fatal("stale edge", err)
	}
}

func TestAutoIssuer(t *testing.T) {
	f := entityDB(t)
	ctx := t.Context()
	in := domain.Evaluation{Company: "qbim", DirectoryIdentity: domain.DirectoryIdentity{Instrument: 2592, Ticker: "QBIM", ISIN: "SE0025667009", Source: "fixture"}}
	run := func(out string) domain.Decision {
		t.Helper()
		ds, e := f.s.Evaluate(ctx, in, domain.RegistryIssuer{}, false)
		if e != nil || len(ds) != 1 || ds[0].Outcome != out {
			t.Fatal(ds, e)
		}
		return ds[0]
	}
	run("insufficient")
	data := []byte(`{"observed":"` + time.Now().UTC().Format(time.RFC3339) + `","maxAgeDays":7,"issuers":[{"company":"qbim","name":"QBIM AB","ticker":"QBIM","instrument":2592,"isin":"SE0025667009","orgnr":"556944-6981","registryUrl":"https://registry.example/q","origins":["https://d1.example"],"parties":[{"key":"united_spaces","name":"United Spaces","kind":"company","url":"https://registry.example/u"}]}]}`)
	if e := f.s.ImportRegistry(ctx, data); e != nil {
		t.Fatal(e)
	}
	if run("verified").ID != run("verified").ID {
		t.Fatal("unstable decision")
	}
	f.exec(`INSERT INTO discovery_search_queries(normalized_entity,action,query,research_key,instrument_id,research_lang) VALUES('qbim','depth','QBIM','fixture',2592,'sv')`,
		`INSERT INTO raw_posts(url,domain_id,lang,status) SELECT 'https://d1.example/report',id,'sv','rejected' FROM domains WHERE base_url='https://d1.example'`,
		`INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,q.id,r.domain_id,r.url,'QBIM',now()-interval '30 days','QBIM samarbetar med United Spaces',encode(sha256(convert_to('qbim samarbetar med united spaces','UTF8')),'hex'),
 '{"relations":[{"from":"QBIM","to":"United Spaces","type":"partners_with","quote":"QBIM samarbetar med United Spaces"}]}'
 FROM raw_posts r CROSS JOIN discovery_search_queries q`)
	for range 2 {
		ds, e := f.s.Evaluate(ctx, in, domain.RegistryIssuer{}, true)
		if e != nil || len(ds) != 1 || ds[0].Edge == "" {
			t.Fatal(ds, e)
		}
	}
	if ent, e := f.s.GetPublic(ctx, "qbim"); e != nil || len(ent.Edges) != 1 {
		t.Fatal(ent, e)
	}
	// A credible same-date denial withdraws the relationship pending review.
	f.exec(`INSERT INTO raw_posts(url,domain_id,lang,status) SELECT 'https://d1.example/denial',id,'sv','rejected' FROM domains WHERE base_url='https://d1.example'`,
		`INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,h.query_id,r.domain_id,r.url,'QBIM',h.published_at,'QBIM samarbetar inte med United Spaces',encode(sha256(convert_to('qbim samarbetar inte med united spaces','UTF8')),'hex'),
 '{"relations":[{"from":"QBIM","to":"United Spaces","type":"partners_with","quote":"QBIM samarbetar inte med United Spaces"}]}'
 FROM raw_posts r CROSS JOIN research_documents h WHERE r.url LIKE '%/denial'`)
	ds, e := f.s.Evaluate(ctx, in, domain.RegistryIssuer{}, true)
	if e != nil || len(ds) != 2 {
		t.Fatal(ds, e)
	}
	var item domain.Decision
	for _, d := range ds {
		if d.Outcome == "conflicting" {
			item = d
		}
	}
	if item.ID == "" {
		t.Fatal(ds)
	}
	if ent, e := f.s.GetPublic(ctx, "qbim"); e != nil || len(ent.Edges) != 0 {
		t.Fatal("conflict leaked", e)
	}
	f.exec(`INSERT INTO users(email,password_hash) VALUES('fixture@example.test','fixture')`,
		`INSERT INTO sessions(token_hash,user_id,expires_at) SELECT 'review',id,now()+interval '1 hour' FROM users WHERE email='fixture@example.test'`)
	var actor string
	if e = f.db.QueryRow(ctx, "SELECT user_id FROM sessions WHERE token_hash='review'").Scan(&actor); e != nil {
		t.Fatal(e)
	}
	r := domain.Resolution{ID: item.ID, Version: "stale", Action: "accept", Reason: "reviewed source and counterclaim"}
	if f.s.Resolve(ctx, r, []byte("review"), []string{actor}) == nil {
		t.Fatal("stale version")
	}
	r.Version = item.Fingerprint
	if f.s.Resolve(ctx, r, []byte("review"), nil) == nil {
		t.Fatal("worker accepted review")
	}
	if e = f.s.Resolve(ctx, r, []byte("review"), []string{actor}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.Evaluate(ctx, in, domain.RegistryIssuer{}, true); e != nil {
		t.Fatal(e)
	}
	if ent, e := f.s.GetPublic(ctx, "qbim"); e != nil || len(ent.Edges) != 1 {
		t.Fatal("resolution lost", e)
	}
	if reviews, e := f.s.Reviews(ctx, ""); e != nil || string(reviews) != "[]" {
		t.Fatal(string(reviews), e)
	}
	in.Ticker = "OTHER"
	run("conflicting")
	if ent, e := f.s.GetPublic(ctx, "qbim"); e != nil || len(ent.Edges) != 0 {
		t.Fatal(ent, e)
	}
}

// Core starts despite a failed import, so the stored registry must survive one.
func TestImportRegistryKeepsNewer(t *testing.T) {
	f := entityDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	snapshot := func(observed time.Time) []byte {
		return []byte(`{"observed":"` + observed.Format(time.RFC3339) + `","maxAgeDays":7,"issuers":[{"company":"qbim","name":"QBIM AB","ticker":"QBIM","instrument":2592,"isin":"SE0025667009","orgnr":"556944-6981","registryUrl":"https://registry.example/q","origins":["https://d1.example"]}]}`)
	}
	older := snapshot(now.Add(-time.Hour))
	for _, data := range [][]byte{older, snapshot(now)} {
		if err := f.s.ImportRegistry(ctx, data); err != nil {
			t.Fatal(err)
		}
	}
	for _, data := range [][]byte{older, nil, []byte("{")} {
		if err := f.s.ImportRegistry(ctx, data); !errors.Is(err, ErrVerification) {
			t.Fatal(string(data), err)
		}
		var active time.Time
		if err := f.db.QueryRow(ctx, "SELECT (snapshot->>'Observed')::timestamptz FROM research_registry WHERE active").Scan(&active); err != nil || !active.Equal(now) {
			t.Fatal(string(data), active, err)
		}
	}
}

func TestLabelRelations(t *testing.T) {
	f := entityDB(t)
	ctx := t.Context()
	in := domain.Evaluation{Company: "qbim", DirectoryIdentity: domain.DirectoryIdentity{Instrument: 2592, Ticker: "QBIM", ISIN: "SE0025667009", Source: "fixture"}}
	data := []byte(`{"observed":"` + time.Now().UTC().Format(time.RFC3339) + `","maxAgeDays":7,"issuers":[{"company":"qbim","name":"QBIM AB","ticker":"QBIM","instrument":2592,"isin":"SE0025667009","orgnr":"556944-6981","registryUrl":"https://registry.example/q","origins":["https://d1.example/qbim"],"parties":[
 {"key":"bergs_securities","name":"Bergs Securities AB","kind":"company","url":"https://registry.example/b"},
 {"key":"niklas_forsberg","name":"Niklas Forsberg","kind":"person","url":"https://registry.example/n"},
 {"key":"united_spaces","name":"United Spaces","kind":"company","url":"https://registry.example/u"}]}]}`)
	if e := f.s.ImportRegistry(ctx, data); e != nil {
		t.Fatal(e)
	}
	if ds, e := f.s.Evaluate(ctx, in, domain.RegistryIssuer{}, false); e != nil || len(ds) != 1 || ds[0].Outcome != "verified" {
		t.Fatal(ds, e)
	}
	f.exec(`INSERT INTO discovery_search_queries(normalized_entity,action,query,research_key,instrument_id,research_lang) VALUES('qbim','depth','QBIM','fixture',2592,'sv')`)
	document := func(url, body, evidence string) {
		t.Helper()
		f.exec(`INSERT INTO raw_posts(url,domain_id,lang,status) SELECT '` + url + `',id,'sv','rejected' FROM domains WHERE base_url='https://d1.example'`)
		if _, e := f.db.Exec(ctx, `INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,q.id,r.domain_id,r.url,'QBIM',now()-interval '30 days',$2::text,encode(sha256(convert_to(lower($2::text),'UTF8')),'hex'),$3::jsonb
 FROM raw_posts r CROSS JOIN discovery_search_queries q WHERE r.url=$1`, url, body, evidence); e != nil {
			t.Fatal(e)
		}
	}
	document("https://d1.example/qbim/r",
		"Certified Adviser: Bergs Securities AB (559071-6675) Telefon 08. Rådgivare Bergs Securities AB agerar emissionsinstitut i samband med Företrädesemissionen. För mer information, kontakta: Niklas Forsberg, VD, Qbim Aktiebolag Telefon: 070",
		`{"relations":[
 {"from":"Bergs Securities AB","to":"Qbim Aktiebolag","type":"certified_adviser_for","quote":"Certified Adviser: Bergs Securities AB (559071-6675)"},
 {"from":"Bergs Securities AB","to":"Qbim Aktiebolag","type":"issuing_agent_for","quote":"Bergs Securities AB agerar emissionsinstitut i samband med Företrädesemissionen"},
 {"from":"Niklas Forsberg","to":"Qbim Aktiebolag","type":"employed_by","quote":"Niklas Forsberg, VD, Qbim Aktiebolag"}]}`)
	document("https://d1.example/news",
		"samarbetet med United Spaces är ett viktigt första steg",
		`{"relations":[{"from":"Qbim Aktiebolag","to":"United Spaces","type":"partners_with","quote":"samarbetet med United Spaces är ett viktigt första steg"}]}`)

	ds, e := f.s.Evaluate(ctx, in, domain.RegistryIssuer{}, true)
	if e != nil {
		t.Fatal(e)
	}
	got := map[string]int{}
	for _, d := range ds {
		got[d.Outcome]++
	}
	if len(ds) != 4 || got["verified"] != 3 || got["insufficient"] != 1 {
		t.Fatal(ds)
	}
	ent, e := f.s.GetPublic(ctx, "qbim")
	if e != nil || len(ent.Edges) != 2 {
		t.Fatal(ent, e)
	}
	for _, edge := range ent.Edges {
		if edge.Type == "employed_by" {
			t.Fatal("CEO edge leaked", edge)
		}
	}
	// Decisions of an older policy must not be reused.
	var policies string
	if e = f.db.QueryRow(ctx, "SELECT string_agg(DISTINCT policy,',') FROM research_decisions WHERE superseded_at IS NULL").Scan(&policies); e != nil || policies != "issuer-v3" {
		t.Fatal(policies, e)
	}
}

type claimed struct{ other, quote string }

func partner(b Binding, i int) string { return fmt.Sprintf("%s Partner %02d", b.Ticker, i) }

func partnership(b Binding, other string) claimed {
	return claimed{other, b.Ticker + " samarbetar med " + other}
}

func partnerships(b Binding) (out []claimed) {
	for i := range 12 {
		out = append(out, partnership(b, partner(b, i)))
	}
	return out
}

func testIssuers() (lykt, vass Binding) {
	lykt.RegistryIssuer = domain.RegistryIssuer{Company: "lyktexempel", Name: "Lyktexempel AB", Ticker: "LYKT", Instrument: 910001, ISIN: "SE0000001018", OrgNr: "559900-0014", RegistryURL: "https://registry.example/lykt"}
	vass.RegistryIssuer = domain.RegistryIssuer{Company: "vassexempel", Name: "Vassexempel AB", Ticker: "VASS", Instrument: 910002, ISIN: "SE0000002024", OrgNr: "559900-0022", RegistryURL: "https://registry.example/vass"}
	for _, b := range []*Binding{&lykt, &vass} {
		b.Origins = []string{"https://d1.example/" + b.Company}
		for i := range 12 {
			b.Parties = append(b.Parties, struct{ Key, Name, Kind, URL string }{fmt.Sprintf("%s_partner_%02d", b.Company, i), partner(*b, i), "company", "https://registry.example/partner"})
		}
	}
	return lykt, vass
}

func evaluation(b Binding) domain.Evaluation {
	return domain.Evaluation{Company: b.Company, DirectoryIdentity: domain.DirectoryIdentity{Instrument: b.Instrument, Ticker: b.Ticker, ISIN: b.ISIN, Source: "fixture"}}
}

func (f *entityFixture) register(observed time.Time, issuers ...Binding) {
	f.t.Helper()
	data, err := json.Marshal(Registry{Observed: observed, MaxAgeDays: 7, Issuers: issuers})
	if err != nil {
		f.t.Fatal(err)
	}
	if err = f.s.ImportRegistry(f.t.Context(), data); err != nil {
		f.t.Fatal(err)
	}
	for _, b := range issuers {
		ds, err := f.s.Evaluate(f.t.Context(), evaluation(b), domain.RegistryIssuer{}, false)
		if err != nil || len(ds) != 1 || ds[0].Outcome != "verified" {
			f.t.Fatal(ds, err)
		}
		if _, err = f.db.Exec(f.t.Context(), `INSERT INTO discovery_search_queries(normalized_entity,action,query,research_key,instrument_id,research_lang)
 SELECT $1,'depth',$1,$1,$2,'sv' WHERE NOT EXISTS(SELECT FROM discovery_search_queries WHERE instrument_id=$2)`, b.Company, b.Instrument); err != nil {
			f.t.Fatal(err)
		}
	}
}

// A second call for the same n stores the next revision.
func (f *entityFixture) release(b Binding, n int, claims []claimed) {
	f.t.Helper()
	relations, quotes := []map[string]string{}, []string{}
	for _, c := range claims {
		relations = append(relations, map[string]string{"from": b.Ticker, "to": c.other, "type": "partners_with", "quote": c.quote})
		quotes = append(quotes, c.quote)
	}
	if _, err := f.db.Exec(f.t.Context(), `WITH r AS (
 INSERT INTO raw_posts(url,domain_id,lang,status) SELECT $1,id,'sv','rejected' FROM domains WHERE base_url='https://d1.example'
 ON CONFLICT(url) DO UPDATE SET revision=raw_posts.revision+1 RETURNING id,revision,domain_id,url)
 INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,q.id,r.domain_id,r.url,'Release',now()-$2::int*interval '1 day',$3::text,encode(sha256(convert_to(lower($3::text),'UTF8')),'hex'),$4::jsonb
 FROM r CROSS JOIN discovery_search_queries q WHERE q.instrument_id=$5`,
		fmt.Sprintf("https://d1.example/%s/%d", b.Company, n), n+1, strings.Join(quotes, ". "), map[string]any{"relations": relations}, b.Instrument); err != nil {
		f.t.Fatal(err)
	}
}

func (f *entityFixture) relations(b Binding) []domain.Decision {
	f.t.Helper()
	ds, err := f.s.Evaluate(f.t.Context(), evaluation(b), domain.RegistryIssuer{}, true)
	if err != nil {
		f.t.Fatal(err)
	}
	return ds
}

// decisions reads every page and returns the size of each.
func (f *entityFixture) decisions(instrument int64) (all []domain.Decision, sizes []int) {
	f.t.Helper()
	after := ""
	for {
		page, err := f.s.Decisions(f.t.Context(), instrument, after)
		if err != nil {
			f.t.Fatal(err)
		}
		raw, err := json.Marshal(page)
		if err != nil || len(raw) >= 128<<10 {
			f.t.Fatal("page size", len(raw), err)
		}
		for _, d := range page {
			if d.ID <= after {
				f.t.Fatal("repeated or unordered", after, d.ID)
			}
			after = d.ID
		}
		all, sizes = append(all, page...), append(sizes, len(page))
		if len(page) < 300 {
			return all, sizes
		}
	}
}

func (f *entityFixture) evaluated(b Binding, total, reused int) {
	f.t.Helper()
	got, err := f.s.EvaluateRelations(f.t.Context(), evaluation(b), domain.RegistryIssuer{})
	if err != nil || got != (domain.Evaluated{Total: total, Reused: reused}) {
		f.t.Fatal(got, err)
	}
}

func byID(a, b domain.Decision) int { return strings.Compare(a.ID, b.ID) }

func sameDecisions(t *testing.T, got, evaluated []domain.Decision) {
	t.Helper()
	want := slices.Clone(evaluated)
	for i := range want {
		want[i].Reused = false
	}
	slices.SortFunc(want, byID)
	if !slices.Equal(got, want) {
		t.Fatalf("got %d decisions %v\nwant %d %v", len(got), got, len(want), want)
	}
}

func (f *entityFixture) reviewer() string {
	f.t.Helper()
	f.exec(`INSERT INTO users(email,password_hash) VALUES('fixture@example.test','fixture')`,
		`INSERT INTO sessions(token_hash,user_id,expires_at) SELECT 'review',id,now()+interval '1 hour' FROM users WHERE email='fixture@example.test'`)
	var id string
	if err := f.db.QueryRow(f.t.Context(), "SELECT user_id FROM sessions WHERE token_hash='review'").Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func TestDecisionPages(t *testing.T) {
	f := entityDB(t)
	lykt, vass := testIssuers()
	f.register(time.Now().UTC(), lykt, vass)
	for n := range 60 {
		f.release(lykt, n, partnerships(lykt))
	}
	for n := range 25 {
		f.release(vass, n, partnerships(vass))
	}

	start := time.Now()
	f.evaluated(lykt, 720, 0)
	// The client stops waiting then.
	if took := time.Since(start); took > 20*time.Second {
		t.Fatal("evaluation took", took)
	}
	f.evaluated(lykt, 720, 720)
	f.evaluated(vass, 300, 0)

	all, sizes := f.decisions(lykt.Instrument)
	if !slices.Equal(sizes, []int{300, 300, 120}) {
		t.Fatal(sizes)
	}
	sameDecisions(t, all, f.relations(lykt))

	all, sizes = f.decisions(vass.Instrument)
	if !slices.Equal(sizes, []int{300, 0}) {
		t.Fatal(sizes)
	}
	sameDecisions(t, all, f.relations(vass))
}

func TestDecisionPagesRepeatedClaim(t *testing.T) {
	lykt, _ := testIssuers()
	for _, x := range []struct{ name, from string }{
		{"exact duplicate", lykt.Ticker},
		{"two issuer names", lykt.Name},
	} {
		t.Run(x.name, func(t *testing.T) {
			f := entityDB(t)
			f.register(time.Now().UTC(), lykt)
			f.release(lykt, 0, partnerships(lykt)[:1])
			if _, err := f.db.Exec(t.Context(), `UPDATE research_documents SET evidence=jsonb_set(evidence,'{relations,1}',jsonb_set(evidence->'relations'->0,'{from}',to_jsonb($1::text)),true)`, x.from); err != nil {
				t.Fatal(err)
			}
			f.evaluated(lykt, 1, 0)
			if page, _ := f.decisions(lykt.Instrument); len(page) != 1 {
				t.Fatal(page)
			}
			if x.from == lykt.Ticker {
				f.evaluated(lykt, 1, 1)
			}
		})
	}
}

func TestEvaluateRelationsUnverified(t *testing.T) {
	f := entityDB(t)
	lykt, _ := testIssuers()
	if got, err := f.s.EvaluateRelations(t.Context(), evaluation(lykt), domain.RegistryIssuer{}); !errors.Is(err, ErrVerification) || got != (domain.Evaluated{}) {
		t.Fatal(got, err)
	}
}

func TestDecisionPagesCurrent(t *testing.T) {
	f := entityDB(t)
	lykt, _ := testIssuers()
	now := time.Now().UTC().Truncate(time.Second)
	f.register(now.Add(-time.Hour), lykt)
	f.release(lykt, 0, partnerships(lykt))
	f.release(lykt, 1, partnerships(lykt))
	old := map[string]bool{}
	check := func(step string, want, reused int) {
		t.Helper()
		f.evaluated(lykt, want, reused)
		got, _ := f.decisions(lykt.Instrument)
		if len(got) != want {
			t.Fatal(step, len(got))
		}
		sameDecisions(t, got, f.relations(lykt))
		for _, d := range got {
			old[d.ID] = true
		}
	}
	check("first", 24, 0)

	f.register(now, lykt)
	check("newer registry", 24, 0)
	if len(old) != 48 {
		t.Fatal("decisions of the older registry", len(old))
	}

	f.release(lykt, 1, partnerships(lykt)[:5])
	check("newer revision", 17, 12)
	if len(old) != 53 {
		t.Fatal("decisions of the older revision", len(old))
	}

	f.exec("UPDATE raw_posts SET revision=revision+1")
	check("withdrawn", 0, 0)
}

func TestDecisionPagesOutcome(t *testing.T) {
	f := entityDB(t)
	ctx := t.Context()
	lykt, _ := testIssuers()
	twin := lykt.Parties[3]
	twin.Key += "_twin"
	lykt.Parties = append(lykt.Parties, twin)
	f.register(time.Now().UTC(), lykt)
	f.release(lykt, 0, []claimed{
		partnership(lykt, partner(lykt, 0)),
		partnership(lykt, partner(lykt, 1)),
		{partner(lykt, 1), "LYKT samarbetar inte med " + partner(lykt, 1)},
		partnership(lykt, partner(lykt, 3)),
		partnership(lykt, "Okänd Exempelpart"),
	})

	evaluated := f.relations(lykt)
	got, _ := f.decisions(lykt.Instrument)
	sameDecisions(t, got, evaluated)
	found := map[string]domain.Decision{}
	for _, d := range got {
		found[d.Outcome] = d
	}
	for _, outcome := range []string{"verified", "conflicting", "rejected", "ambiguous", "insufficient"} {
		if found[outcome].ID == "" {
			t.Fatal(outcome, got)
		}
	}

	reviewers := []string{f.reviewer()}
	accepted, rejected := found["ambiguous"], found["conflicting"]
	for _, r := range []domain.Resolution{
		{ID: accepted.ID, Version: accepted.Fingerprint, Action: "accept", Candidate: lykt.Parties[3].Key, Reason: "read the release"},
		{ID: rejected.ID, Version: rejected.Fingerprint, Action: "reject", Reason: "read the release"},
	} {
		if err := f.s.Resolve(ctx, r, []byte("review"), reviewers); err != nil {
			t.Fatal(r.Action, err)
		}
	}
	got, _ = f.decisions(lykt.Instrument)
	outcomes := map[string]domain.Decision{}
	for _, d := range got {
		outcomes[d.ID] = d
	}
	if d := outcomes[accepted.ID]; d.Outcome != "verified" || !d.Human || d.Edge == "" {
		t.Fatal("accepted", d)
	}
	if d := outcomes[rejected.ID]; d.Outcome != "rejected" || !d.Human || d.Edge != "" {
		t.Fatal("rejected", d)
	}
	sameDecisions(t, got, f.relations(lykt))
}

func TestDecisionPagesEmpty(t *testing.T) {
	f := entityDB(t)
	lykt, vass := testIssuers()
	f.register(time.Now().UTC(), lykt, vass)
	f.release(lykt, 0, partnerships(lykt))
	if ds := f.relations(lykt); len(ds) != 12 {
		t.Fatal(ds)
	}
	for _, x := range []struct {
		name       string
		instrument int64
		after      string
	}{
		{"unknown instrument", 999999, ""},
		{"only an issuer decision", vass.Instrument, ""},
		{"past the end", lykt.Instrument, "ffffffff-ffff-ffff-ffff-ffffffffffff"},
	} {
		if page, err := f.s.Decisions(t.Context(), x.instrument, x.after); err != nil || page == nil || len(page) != 0 {
			t.Fatal(x.name, page, err)
		}
	}
}

func TestResolveManyDecisions(t *testing.T) {
	f := entityDB(t)
	lykt, _ := testIssuers()
	for _, p := range slices.Clone(lykt.Parties) {
		p.Key += "_twin"
		lykt.Parties = append(lykt.Parties, p)
	}
	f.register(time.Now().UTC(), lykt)
	for n := range 26 {
		f.release(lykt, n, partnerships(lykt))
	}
	evaluated := f.relations(lykt)
	if len(evaluated) != 312 || evaluated[311].Outcome != "ambiguous" {
		t.Fatal(len(evaluated), evaluated[len(evaluated)-1])
	}

	// Past the first 300 in either order.
	targets := slices.Compact([]domain.Decision{evaluated[311], slices.MaxFunc(evaluated, byID)})
	reviewers := []string{f.reviewer()}
	for _, d := range targets {
		r := domain.Resolution{ID: d.ID, Version: d.Fingerprint, Action: "reject", Reason: "read the release"}
		if err := f.s.Resolve(t.Context(), r, []byte("review"), reviewers); err != nil {
			t.Fatal(err)
		}
	}
	after := map[string]domain.Decision{}
	for _, d := range f.relations(lykt) {
		after[d.ID] = d
	}
	if len(after) != 312 {
		t.Fatal(len(after))
	}
	for _, d := range targets {
		if x := after[d.ID]; !x.Human || x.Outcome != "rejected" {
			t.Fatal(x)
		}
	}
}
