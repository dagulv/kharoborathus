package postgres

import (
	"errors"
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

func TestRegistryOrigin(t *testing.T) {
	const origin = "https://issuer.example/releases"
	if !registryOrigin(origin+"/issue", origin) {
		t.Fatal("canonical origin rejected")
	}
	for _, raw := range []string{origin + "/../fake", origin + "/%2e%2e/fake", origin + "/%252e%252e/fake", "https://issuer.example.evil/releases/fake", origin + "-other/fake"} {
		if registryOrigin(raw, origin) {
			t.Fatal(raw)
		}
	}
}
