package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

func (f *entityFixture) graph(p domain.Post, article string, entities []ExtractedEntity, relations ...domain.ExtractedRelation) ([]string, []domain.ValidatedAssertion) {
	f.t.Helper()
	ctx := context.Background()
	var linked []domain.LinkedEntity
	var assertions []domain.ValidatedAssertion
	p.FetchedAt = time.Now()
	if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) (err error) {
		linked, assertions, err = f.s.LinkGraph(ctx, tx, p, p.SourceID != f.untrusted, article, entities, relations)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return linkedKeys(linked), assertions
}

func TestGraphGrounding(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()
	low := 10
	es := []ExtractedEntity{{Key: "Volvo Car Corporation", Term: "Volvo", Kind: "company", Relevance: &low}, {Key: "volvo_cars", Term: "VCC", Kind: "company"}, {Key: "åäö", Term: "ÅÄÖ", Kind: "company", Relevance: &low}}
	const article = "VCC. Volvo\u00a0äger 15 % av ÅÄÖ."
	r := domain.ExtractedRelation{From: "volvo_car_corporation", To: "åäö", Type: "owns", Quote: "volvo äger 15 % av åäö.", Statement: "assert", Props: map[string]any{"percent": float64(5)}}
	for _, change := range []func(*domain.ExtractedRelation){
		func(r *domain.ExtractedRelation) { r.From = "missing" },
		func(r *domain.ExtractedRelation) { r.To = "volvo_cars" },
		func(r *domain.ExtractedRelation) { r.Qualifier = "fabricated" },
		func(r *domain.ExtractedRelation) { r.Quote = "" },
		func(r *domain.ExtractedRelation) { r.Quote = strings.Repeat("ö", 401) },
		func(r *domain.ExtractedRelation) { r.Statement = "deny" },
	} {
		bad := r
		change(&bad)
		keys, got := f.graph(f.post(0, "sv"), article, es, bad)
		if !slices.Equal(keys, []string{"volvo_cars"}) || len(got) != 0 {
			t.Fatal(keys, got)
		}
	}
	keys, got := f.graph(f.post(0, "sv"), article, es, r)
	if !slices.Equal(keys, []string{"volvo_cars", "åäö"}) || len(got) != 1 || got[0].From != "volvo_cars" || got[0].Quote != article[5:] || got[0].Props["percent"] != nil {
		t.Fatal(keys, got)
	}
	if f.count("SELECT count(*) FROM post_entities WHERE entity='åäö' AND relevance=10") != 1 {
		t.Fatal("score changed")
	}
}

func TestGraphPersonStage(t *testing.T) {
	f := entityDB(t)
	const text = "Åsa works at Acme."
	es := []ExtractedEntity{{Key: "asa", Kind: "person", Term: "Åsa", Tags: []string{"batteries"}}, {Key: "acme", Kind: "company", Term: "Acme"}}
	r := domain.ExtractedRelation{From: "asa", To: "acme", Type: "employed_by", Quote: text, Statement: "assert"}
	f.graph(f.post(-1, "en"), text, es, r)
	f.graph(f.post(0, "en"), text, es, append(make([]domain.ExtractedRelation, 8), r)...)
	bad := r
	bad.FromDate = "2024-02-31"
	f.graph(f.post(0, "en"), text, es, bad)
	bad = r
	bad.Statement = "maybe"
	f.graph(f.post(0, "en"), text, es, bad)
	if f.count("SELECT count(*) FROM entities WHERE kind='person'") != 0 || f.count("SELECT count(*) FROM entity_tags") != 0 {
		t.Fatal("orphan role")
	}
	keys, got := f.graph(f.post(0, "en"), text, es, r)
	if !slices.Equal(keys, []string{"acme"}) || len(got) != 1 || got[0].From != "asa" {
		t.Fatal(keys, got)
	}
}

func TestGraphResolution(t *testing.T) {
	f := identifierDB(t)
	f.exec(
		`INSERT INTO entity_identifiers(entity,scheme,value,source) VALUES('a','qid','Q1','registry'),('b','qid','Q2','registry')`,
		`INSERT INTO entity_aliases(alias,key) VALUES('private','p')`,
		`INSERT INTO entity_terms(key,lang,term) VALUES('a','en','Shared'),('b','en','Shared'),('p','en','Pat')`,
	)
	for _, tc := range []struct {
		key, term, want string
		verified        []IdentifierKey
	}{
		{"alternate", "Shared", "a", []IdentifierKey{{"qid", "", "Q1"}}},
		{"b", "Shared", "", []IdentifierKey{{"qid", "", "Q1"}}},
		{"conflict", "Entity", "", []IdentifierKey{{"qid", "", "Q1"}, {"qid", "", "Q2"}}},
		{"ambiguous", "Shared", "", nil},
		{"p", "Agent", "", nil},
		{"private", "Agent", "", nil},
		{"other", "Pat", "", nil},
	} {
		keys := linkedKeys(f.link(f.post(0, "en"), tc.term, ExtractedEntity{Key: tc.key, Term: tc.term, Kind: "company", Verified: tc.verified}))
		if strings.Join(keys, ",") != tc.want {
			t.Errorf("%s: %v", tc.key, keys)
		}
	}
}

func TestGraphIdentity(t *testing.T) {
	f := entityDB(t)
	f.exec(
		`INSERT INTO entities(key,name,kind) VALUES ('pat','Pat','person'),('pat_2','Pat','person'),('shared','Shared','company'),('other','Other','company')`,
		`INSERT INTO entity_aliases(alias,key) VALUES ('patrick','pat')`,
		`INSERT INTO entity_terms(key,lang,term) VALUES ('pat','en','Pat')`,
		`INSERT INTO edges(from_entity,type,to_entity,relation_key,observed_at) VALUES ('pat','employed_by','shared','1',now()),('pat','employed_by','shared','2',now()),('pat_2','employed_by','shared','3',now()),('pat_2','employed_by','other','4',now())`,
	)
	for _, tc := range []struct {
		key, company, want string
		role               bool
		site               int
	}{
		{"pat", "Shared", "", true, 0},
		{"pat", "Other", "pat_2", true, 0},
		{"patrick", "Other", "pat_2", false, -1},
		{"pat_2", "Other", "pat_2", false, 0},
		{"else", "Other", "", false, 0},
		{"pat", "Newco", "pat_3", true, 0},
	} {
		p := f.post(tc.site, "en")
		es := []ExtractedEntity{{Key: tc.key, Kind: "person", Term: "Pat"}, {Key: tc.company, Kind: "company", Term: tc.company}}
		article := "Pat joined " + tc.company
		var rs []domain.ExtractedRelation
		if tc.role {
			rs = append(rs, domain.ExtractedRelation{From: tc.key, To: tc.company, Type: "employed_by", Quote: article, Statement: "assert"})
		}
		keys, _ := f.graph(p, article, es, rs...)
		var got string
		if err := f.db.QueryRow(context.Background(), `SELECT coalesce(string_agg(e.key,','),'') FROM post_entities pe JOIN entities e ON e.key=pe.entity WHERE e.kind='person' AND pe.post_id=$1`, p.ID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tc.want || len(keys) != 1 {
			t.Errorf("%+v: person %q, linked %v", tc, got, keys)
		}
	}
}

func TestGraphCaps(t *testing.T) {
	var es []ExtractedEntity
	for _, k := range strings.Fields("A B C D E F") {
		es = append(es, ExtractedEntity{Key: k, Kind: "company", Term: k}, ExtractedEntity{Key: "p" + k, Kind: "person", Term: k})
	}
	companies, people := prepareEntities("A B C D E F", es)
	if len(companies) != 5 || companies[4].Key != "e" || len(people) != 3 || people[2].Key != "pc" {
		t.Fatal(companies, people)
	}
}

func TestGraphQuote(t *testing.T) {
	if quoteSpan("Å"+strings.Repeat(" ", 399)+"Ö", "Å Ö") != "" {
		t.Fatal("overlong span")
	}
	if quoteSpan("A. B. C.", "A. B. C.") != "" {
		t.Fatal("three sentences")
	}
	if wholeTerm("volvokoncernen", "volvo") {
		t.Fatal("partial term")
	}
}

func TestGraphConcurrentPeople(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	posts := []domain.Post{f.post(0, "en"), f.post(1, "en")}
	names := []string{"Acme", "Volvo"}
	publish := func(i int, rev int64) error {
		p := posts[i]
		p.FetchedAt = time.Now()
		company := names[i]
		p.Content = "Sam works at " + company
		es := []ExtractedEntity{{Key: "sam", Term: "Sam", Kind: "person"}, {Key: company, Term: company, Kind: "company"}}
		rs := []domain.ExtractedRelation{{From: "sam", To: company, Statement: "assert", Type: "employed_by", Quote: p.Content}}
		for range 3 {
			err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
				_, claims, err := f.s.LinkGraph(ctx, tx, p, true, p.Content, es, rs)
				if err != nil {
					return err
				}
				return WriteEdges(ctx, tx, p, rev, true, claims)
			})
			if !errors.Is(err, ErrGraphRetry) {
				return err
			}
		}
		return ErrGraphRetry
	}
	errorsCh := make(chan error, 2)
	for i := range posts {
		go func() { errorsCh <- publish(i, 1) }()
	}
	for range posts {
		if err := <-errorsCh; err != nil {
			t.Fatal(err)
		}
	}
	for i := range posts {
		if err := publish(i, 2); err != nil {
			t.Fatal(err)
		}
	}
	if f.count("SELECT count(DISTINCT from_entity) FROM edges WHERE from_entity IN ('sam','sam_2')") != 2 || f.count("SELECT count(*) FROM entities WHERE kind='person'") != 2 || f.count("SELECT count(*) FROM edge_assertions") != 2 {
		t.Fatal("unstable same-name people")
	}
}

func TestGraphStoredKindAndLanguage(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()
	f.exec(`INSERT INTO entities(key,name,kind) VALUES ('target','Target','concept')`)
	es := []ExtractedEntity{{Key: "volvo_cars", Kind: "company", Term: "VCC"}, {Key: "target", Term: "Target", Kind: "company"}}
	r := domain.ExtractedRelation{From: "volvo_cars", To: "target", Type: "owns", Quote: "Volvo Cars owns Target.", Statement: "assert"}
	check := func(lang string, want int) {
		_, facts := f.graph(f.post(0, lang), "VCC. "+r.Quote, es, r)
		if len(facts) != want {
			t.Fatalf("%s: %v", lang, facts)
		}
	}
	check("en", 0)
	f.exec("UPDATE entities SET kind='company' WHERE key='target'")
	check("sv", 0)
	check("en", 1)
	f.exec("UPDATE entities SET enabled=false WHERE key='target'")
	check("en", 0)
}

func TestGraphForecast(t *testing.T) {
	for _, q := range []string{"2027-Q2", "Q2 2027", "second quarter of 2027", "andra kvartalet 2027"} {
		if !statedPeriod(folded(q), "2027-Q2") || statedPeriod(folded(q), "2027-Q3") {
			t.Fatal(q)
		}
	}
}
