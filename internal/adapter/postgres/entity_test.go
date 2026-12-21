package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/lib/query"
	"github.com/jackc/pgx/v5"
)

type entityFixture struct {
	t         *testing.T
	db        *database.Database
	s         EntityStore
	trusted   []string // source id per domain
	untrusted string
	n         int
}

func entityDB(t *testing.T) *entityFixture {
	db := dbtest.New(t)
	ctx := context.Background()

	for _, q := range []string{
		`INSERT INTO domains (base_url) VALUES ('https://d0.example'), ('https://d1.example'), ('https://d2.example')`,
		`INSERT INTO sources (domain_id, adapter, url, enabled) SELECT id, 'rss', base_url || '/feed', true FROM domains`,
		`INSERT INTO sources (domain_id, adapter, url, enabled) SELECT id, 'rss', base_url || '/off', false FROM domains WHERE base_url = 'https://d0.example'`,
		`INSERT INTO tags (key) VALUES ('batteries')`,
		`INSERT INTO tags (key, status) VALUES ('new_tech', 'proposed')`,
		`INSERT INTO tags (key, enabled) VALUES ('old_tech', false)`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	f := &entityFixture{t: t, db: db, s: NewEntityStore(db)}

	for i := range 3 {
		var id string

		if err := db.QueryRow(ctx, `SELECT s.id FROM sources s JOIN domains d ON d.id = s.domain_id WHERE s.enabled AND d.base_url = $1`, fmt.Sprintf("https://d%d.example", i)).Scan(&id); err != nil {
			t.Fatal(err)
		}

		f.trusted = append(f.trusted, id)
	}

	if err := db.QueryRow(ctx, `SELECT id FROM sources WHERE NOT enabled`).Scan(&f.untrusted); err != nil {
		t.Fatal(err)
	}

	return f
}

func (f *entityFixture) exec(qs ...string) {
	f.t.Helper()

	for _, q := range qs {
		if _, err := f.db.Exec(context.Background(), q); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *entityFixture) count(q string, args ...any) (n int) {
	f.t.Helper()

	if err := f.db.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}

	return n
}

// Site picks the trusted source of that domain, or the untrusted one when negative.
func (f *entityFixture) post(site int, lang string) domain.Post {
	f.t.Helper()

	f.n++

	source := f.untrusted
	if site >= 0 {
		source = f.trusted[site]
	}

	p := domain.Post{SourceID: source, Lang: lang}

	if err := f.db.QueryRow(context.Background(), `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content)
		SELECT id, $2, $3, domain_id, 't', 's', 'c' FROM sources WHERE id = $1
		RETURNING id, domain_id
		`, source, fmt.Sprintf("https://post.example/%d", f.n), lang).Scan(&p.ID, &p.DomainID); err != nil {
		f.t.Fatal(err)
	}

	return p
}

func (f *entityFixture) link(p domain.Post, article string, extracted ...ExtractedEntity) []domain.LinkedEntity {
	f.t.Helper()

	ctx := context.Background()
	trusted := p.SourceID != f.untrusted

	var linked []domain.LinkedEntity

	if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) (err error) {
		linked, err = f.s.LinkEntities(ctx, tx, p, trusted, article, extracted)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}

	return linked
}

func linkedKeys(linked []domain.LinkedEntity) []string {
	keys := make([]string, 0, len(linked))

	for _, e := range linked {
		keys = append(keys, e.Key)
	}

	return keys
}

func (f *entityFixture) seedVolvo() {
	f.t.Helper()

	f.exec(
		`INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active')`,
		`INSERT INTO entity_aliases (alias, key) VALUES ('volvo_car_corporation', 'volvo_cars')`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('volvo_cars', 'en', 'Volvo Cars')`,
	)
}

func TestLinkEntitiesCreates(t *testing.T) {
	f := entityDB(t)

	p := f.post(0, "sv")
	linked := f.link(p, "Nya solid state-batterier från Northvolt.", ExtractedEntity{
		Key:  "Solid State Battery",
		Name: "Solid-state battery",
		Term: "solid state-batteri",
		Kind: "technology",
		Tags: []string{"batteries", "nope", "new_tech", "old_tech"},
	})

	want := domain.LinkedEntity{
		Key:    "solid_state_battery",
		Status: domain.StatusProposed,
		Names:  []string{"solid-state battery", "solid state-batteri"},
		Term:   "solid state-batteri",
	}

	if len(linked) != 1 || linked[0].Key != want.Key || linked[0].Status != want.Status || linked[0].Focus || linked[0].Term != want.Term || !slices.Equal(linked[0].Names, want.Names) || len(linked[0].Aliases) != 0 {
		t.Fatalf("linked %+v", linked)
	}

	if n := f.count(`SELECT count(*) FROM entities WHERE key = 'solid_state_battery' AND name = 'Solid-state battery' AND kind = 'technology' AND status = 'proposed' AND enabled`); n != 1 {
		t.Errorf("entity rows %d", n)
	}

	if n := f.count(`SELECT count(*) FROM entity_terms WHERE (key, lang, term) = ('solid_state_battery', 'sv', 'solid state-batteri')`); n != 1 || f.count(`SELECT count(*) FROM entity_terms`) != 1 {
		t.Errorf("terms %d", n)
	}

	if n := f.count(`SELECT count(*) FROM entity_tags WHERE entity = 'solid_state_battery' AND tag = 'batteries'`); n != 1 || f.count(`SELECT count(*) FROM entity_tags`) != 1 {
		t.Errorf("entity tags %d", n)
	}

	if n := f.count(`SELECT count(*) FROM post_entities WHERE post_id = $1 AND entity = 'solid_state_battery'`, p.ID); n != 1 {
		t.Errorf("links %d", n)
	}
}

func TestLinkEntitiesResolves(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()

	cases := []struct {
		name string
		e    ExtractedEntity
	}{
		{"key", ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo", Kind: "company"}},
		{"alias", ExtractedEntity{Key: "Volvo Car Corporation", Name: "Volvo Car Corporation", Term: "Volvo Car Corporation", Kind: "company"}},
		{"term", ExtractedEntity{Key: "volvo_personvagnar", Name: "Volvo Personvagnar", Term: "VOLVO CARS", Kind: "company"}},
	}

	for _, c := range cases {
		p := f.post(0, "sv")

		linked := f.link(p, "Volvo Car Corporation, alltså Volvo Cars, ökar försäljningen.", c.e)
		if len(linked) != 1 || linked[0].Key != "volvo_cars" || linked[0].Status != domain.StatusActive || !slices.Equal(linked[0].Aliases, []string{"volvo_car_corporation"}) {
			t.Errorf("%s: linked %+v", c.name, linked)
		}

		if n := f.count(`SELECT count(*) FROM post_entities WHERE post_id = $1 AND entity = 'volvo_cars'`, p.ID); n != 1 {
			t.Errorf("%s: links %d", c.name, n)
		}
	}

	if n := f.count(`SELECT count(*) FROM entities`); n != 1 {
		t.Errorf("entities %d", n)
	}

	if n := f.count(`SELECT count(*) FROM entity_terms WHERE key = 'volvo_cars' AND lang = 'sv' AND lower(term) = 'volvo cars'`); n != 1 {
		t.Errorf("sv term from the term match %d", n)
	}
}

func TestLinkEntitiesUntrusted(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()

	p := f.post(-1, "sv")
	linked := f.link(p, "Volvo Cars och solid state-batterier.",
		ExtractedEntity{Key: "solid_state_battery", Name: "Solid-state battery", Term: "solid state-batteri", Kind: "technology"},
		ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company"},
	)

	if keys := linkedKeys(linked); !slices.Equal(keys, []string{"volvo_cars"}) {
		t.Errorf("linked %v", keys)
	}

	if n := f.count(`SELECT count(*) FROM entities`); n != 1 {
		t.Errorf("entities %d", n)
	}

	if n := f.count(`SELECT count(*) FROM post_entities WHERE post_id = $1`, p.ID); n != 1 {
		t.Errorf("links %d", n)
	}
}

func TestLinkEntitiesDisabled(t *testing.T) {
	f := entityDB(t)
	f.exec(`INSERT INTO entities (key, name, kind, enabled) VALUES ('old_brand', 'Old Brand', 'company', false)`)

	p := f.post(0, "sv")
	if linked := f.link(p, "Old Brand lanserar.", ExtractedEntity{Key: "old_brand", Name: "Old Brand", Term: "Old Brand", Kind: "company"}); len(linked) != 0 {
		t.Errorf("linked %+v", linked)
	}

	if n := f.count(`SELECT count(*) FROM entities WHERE key = 'old_brand' AND NOT enabled`); n != 1 || f.count(`SELECT count(*) FROM entities`) != 1 {
		t.Errorf("entities %d", n)
	}

	if n := f.count(`SELECT count(*) FROM post_entities`) + f.count(`SELECT count(*) FROM entity_terms`); n != 0 {
		t.Errorf("links and terms %d", n)
	}
}

func TestLinkEntitiesGrounding(t *testing.T) {
	f := entityDB(t)

	p := f.post(0, "sv")
	if linked := f.link(p, "Northvolt bygger fabrik.", ExtractedEntity{Key: "solid_state_battery", Name: "Solid-state battery", Term: "solid state-batteri", Kind: "technology"}); len(linked) != 0 {
		t.Errorf("linked %+v", linked)
	}

	if n := f.count(`SELECT count(*) FROM entities`) + f.count(`SELECT count(*) FROM post_entities`); n != 0 {
		t.Errorf("rows %d", n)
	}
}

func TestLinkEntitiesGroundingWhitespace(t *testing.T) {
	f := entityDB(t)

	linked := f.link(f.post(0, "sv"), "Solid  state\u00a0batteri\n\tbyggs ut.", ExtractedEntity{Key: "solid_state_battery", Name: "Solid-state battery", Term: "solid state batteri", Kind: "technology"})
	if !slices.Equal(linkedKeys(linked), []string{"solid_state_battery"}) {
		t.Errorf("linked %+v", linked)
	}
}

func TestLinkEntitiesTermPrefersEnabled(t *testing.T) {
	f := entityDB(t)

	f.exec(
		`INSERT INTO entities (key, name, kind, status, enabled) VALUES ('a_old', 'Old', 'company', 'active', false), ('b_new', 'New', 'company', 'active', true)`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('a_old', 'sv', 'Volvo'), ('b_new', 'sv', 'Volvo')`,
	)

	linked := f.link(f.post(0, "sv"), "Volvo ökar.", ExtractedEntity{Key: "volvo_group", Name: "Volvo", Term: "Volvo", Kind: "company"})
	if !slices.Equal(linkedKeys(linked), []string{"b_new"}) {
		t.Errorf("linked %+v", linked)
	}
}

func TestLinkEntitiesShortTerm(t *testing.T) {
	f := entityDB(t)
	ai := ExtractedEntity{Key: "artificial_intelligence", Name: "Artificial intelligence", Term: "AI", Kind: "technology"}

	if linked := f.link(f.post(0, "sv"), "A fair price.", ai); len(linked) != 0 {
		t.Errorf("inside a word: %+v", linked)
	}

	if linked := f.link(f.post(0, "sv"), "Bolaget satsar på AI.", ai); !slices.Equal(linkedKeys(linked), []string{"artificial_intelligence"}) {
		t.Errorf("whole word: %+v", linked)
	}
}

func TestLinkEntitiesKind(t *testing.T) {
	f := entityDB(t)

	linked := f.link(f.post(0, "sv"), "Solid state-batterier enligt Anna Svensson.",
		ExtractedEntity{Key: "anna_svensson", Name: "Anna Svensson", Term: "Anna Svensson", Kind: "person"},
		ExtractedEntity{Key: "solid_state_battery", Name: "Solid-state battery", Term: "solid state-batteri", Kind: "Technology"},
	)

	if keys := linkedKeys(linked); !slices.Equal(keys, []string{"solid_state_battery"}) {
		t.Errorf("linked %v", keys)
	}

	if n := f.count(`SELECT count(*) FROM entities WHERE key = 'solid_state_battery' AND kind = 'technology'`); n != 1 || f.count(`SELECT count(*) FROM entities`) != 1 {
		t.Errorf("entities %d", n)
	}
}

func TestLinkEntitiesSameEntityTwice(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()

	p := f.post(0, "sv")
	linked := f.link(p, "Volvo Cars, alltså Volvo Car Corporation.",
		ExtractedEntity{Key: "volvo_car_corporation", Name: "Volvo Car Corporation", Term: "Volvo Car Corporation", Kind: "company"},
		ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company"},
	)

	if len(linked) != 1 || linked[0].Key != "volvo_cars" || linked[0].Term != "Volvo Car Corporation" {
		t.Errorf("linked %+v", linked)
	}

	if n := f.count(`SELECT count(*) FROM post_entities WHERE post_id = $1`, p.ID); n != 1 {
		t.Errorf("links %d", n)
	}
}

type linkScore struct {
	relevance *int16
	sentiment *float32
}

// Reads the link's stored scores in the column types, so REAL rounding does not hide behind float64.
func (f *entityFixture) score(p domain.Post, key string) linkScore {
	f.t.Helper()

	var s linkScore

	if err := f.db.QueryRow(context.Background(), `SELECT relevance, sentiment FROM post_entities WHERE post_id = $1 AND entity = $2`, p.ID, key).Scan(&s.relevance, &s.sentiment); err != nil {
		f.t.Fatalf("err read scores of %s: %v", key, err)
	}

	return s
}

func (f *entityFixture) wantScore(p domain.Post, key string, relevance int16, sentiment float32) {
	f.t.Helper()

	s := f.score(p, key)

	if s.relevance == nil || *s.relevance != relevance || s.sentiment == nil || *s.sentiment != sentiment {
		f.t.Errorf("%s scores = %v, %v, want %d, %v", key, deref(s.relevance), deref(s.sentiment), relevance, sentiment)
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}

	return *p
}

func TestLinkScores(t *testing.T) {
	f := entityDB(t)
	p := f.post(0, "en")

	linked := f.link(p, "Northvolt bygger fabrik.", ExtractedEntity{Key: "northvolt", Name: "Northvolt", Term: "Northvolt", Kind: "company", Relevance: new(80), Sentiment: new(-0.4)})

	f.wantScore(p, "northvolt", 80, -0.4)

	if len(linked) != 1 || linked[0].Relevance == nil || *linked[0].Relevance != 80 {
		t.Errorf("linked %+v, want relevance 80", linked)
	}
}

func TestLinkScoresClamped(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()
	p := f.post(0, "en")

	linked := f.link(p, "Northvolt and Volvo Cars.",
		ExtractedEntity{Key: "northvolt", Name: "Northvolt", Term: "Northvolt", Kind: "company", Relevance: new(140), Sentiment: new(-3.0)},
		ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company", Relevance: new(-20), Sentiment: new(2.5)},
	)

	f.wantScore(p, "northvolt", 100, -1)
	f.wantScore(p, "volvo_cars", 0, 1)

	if len(linked) != 2 || linked[0].Relevance == nil || *linked[0].Relevance != 100 || linked[1].Relevance == nil || *linked[1].Relevance != 0 {
		t.Errorf("linked %+v, want relevance 100 and 0", linked)
	}
}

func TestLinkScoresMissing(t *testing.T) {
	f := entityDB(t)
	p := f.post(0, "en")

	linked := f.link(p, "Northvolt bygger fabrik.", ExtractedEntity{Key: "northvolt", Name: "Northvolt", Term: "Northvolt", Kind: "company"})

	if s := f.score(p, "northvolt"); s.relevance != nil || s.sentiment != nil {
		t.Errorf("scores = %v, %v, want NULL", deref(s.relevance), deref(s.sentiment))
	}

	if len(linked) != 1 || linked[0].Relevance != nil {
		t.Errorf("linked %+v, want one link with nil relevance", linked)
	}
}

func TestLinkScoresHighestCandidateWins(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()
	p := f.post(0, "en")

	linked := f.link(p, "Volvo Cars, alltså Volvo Car Corporation.",
		ExtractedEntity{Key: "volvo_car_corporation", Name: "Volvo Car Corporation", Term: "Volvo Car Corporation", Kind: "company", Relevance: new(30), Sentiment: new(0.7)},
		ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company", Relevance: new(80), Sentiment: new(-0.5)},
	)

	f.wantScore(p, "volvo_cars", 80, -0.5)

	if len(linked) != 1 || linked[0].Relevance == nil || *linked[0].Relevance != 80 {
		t.Errorf("linked %+v, want one link at relevance 80", linked)
	}

	// Order must not matter.
	q := f.post(0, "en")
	f.link(q, "Volvo Cars, alltså Volvo Car Corporation.",
		ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company", Relevance: new(80), Sentiment: new(-0.5)},
		ExtractedEntity{Key: "volvo_car_corporation", Name: "Volvo Car Corporation", Term: "Volvo Car Corporation", Kind: "company", Relevance: new(30), Sentiment: new(0.7)},
	)

	f.wantScore(q, "volvo_cars", 80, -0.5)
}

func TestLinkCreatesOnlyRelevant(t *testing.T) {
	f := entityDB(t)
	article := "Northvolt bygger fabrik."

	low := f.link(f.post(0, "en"), article, ExtractedEntity{Key: "northvolt", Name: "Northvolt", Term: "Northvolt", Kind: "company", Relevance: new(40)})

	if len(low) != 0 || f.count(`SELECT count(*) FROM entities WHERE key = 'northvolt'`) != 0 || f.count(`SELECT count(*) FROM post_entities`) != 0 {
		t.Errorf("relevance 40 linked %+v, entities %d, links %d, want nothing created", low, f.count(`SELECT count(*) FROM entities`), f.count(`SELECT count(*) FROM post_entities`))
	}

	below := f.link(f.post(0, "en"), article, ExtractedEntity{Key: "northvolt", Name: "Northvolt", Term: "Northvolt", Kind: "company", Relevance: new(domain.RelevantThreshold - 1)})
	if len(below) != 0 {
		t.Errorf("relevance %d linked %+v, want nothing", domain.RelevantThreshold-1, below)
	}

	// The winning candidate decides, and its name and kind are used.
	p := f.post(0, "en")
	f.link(p, article,
		ExtractedEntity{Key: "northvolt", Name: "Low Name", Term: "Northvolt", Kind: "concept", Relevance: new(40)},
		ExtractedEntity{Key: "northvolt", Name: "Northvolt AB", Term: "Northvolt", Kind: "company", Relevance: new(60)},
	)

	var name, kind string

	if err := f.db.QueryRow(context.Background(), `SELECT name, kind FROM entities WHERE key = 'northvolt'`).Scan(&name, &kind); err != nil {
		t.Fatalf("err read created entity: %v", err)
	}

	if name != "Northvolt AB" || kind != "company" {
		t.Errorf("created %q, %q, want the 60 candidate's Northvolt AB, company", name, kind)
	}

	if s := f.score(p, "northvolt"); s.relevance == nil || *s.relevance != 60 {
		t.Errorf("link relevance = %v, want 60", deref(s.relevance))
	}
}

func TestLinkCreatesAtThreshold(t *testing.T) {
	f := entityDB(t)

	linked := f.link(f.post(0, "en"), "Northvolt bygger fabrik.", ExtractedEntity{Key: "northvolt", Name: "Northvolt", Term: "Northvolt", Kind: "company", Relevance: new(domain.RelevantThreshold)})

	if len(linked) != 1 {
		t.Errorf("relevance %d linked %+v, want created", domain.RelevantThreshold, linked)
	}
}

func TestLinkCreatesWithoutRelevance(t *testing.T) {
	f := entityDB(t)

	linked := f.link(f.post(0, "en"), "Northvolt bygger fabrik.", ExtractedEntity{Key: "northvolt", Name: "Northvolt", Term: "Northvolt", Kind: "company"})

	if len(linked) != 1 {
		t.Errorf("nil relevance linked %+v, want created", linked)
	}
}

func TestLinkLowRelevanceStillLinksExisting(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()
	p := f.post(0, "en")

	linked := f.link(p, "Volvo Cars nämns.", ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company", Relevance: new(10), Sentiment: new(0.1)})

	f.wantScore(p, "volvo_cars", 10, 0.1)

	if len(linked) != 1 || linked[0].Relevance == nil || *linked[0].Relevance != 10 {
		t.Errorf("linked %+v, want the existing entity at relevance 10", linked)
	}
}

func TestLinkScoresNeverRewritten(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()
	p := f.post(0, "en")

	f.link(p, "Volvo Cars ökar.", ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company", Relevance: new(80), Sentiment: new(-0.4)})
	again := f.link(p, "Volvo Cars ökar.", ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company", Relevance: new(20), Sentiment: new(0.9)})

	f.wantScore(p, "volvo_cars", 80, -0.4)

	if len(again) != 1 || again[0].Relevance == nil || *again[0].Relevance != 80 {
		t.Errorf("second link returned %+v, want the stored relevance 80", again)
	}
}

func TestLinkScoresNilOutranks(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()
	p := f.post(0, "en")

	linked := f.link(p, "Volvo Cars, alltså Volvo Car Corporation.",
		ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company", Relevance: new(80), Sentiment: new(-0.5)},
		ExtractedEntity{Key: "volvo_car_corporation", Name: "Volvo Car Corporation", Term: "Volvo Car Corporation", Kind: "company", Sentiment: new(0.25)},
	)

	if s := f.score(p, "volvo_cars"); s.relevance != nil || s.sentiment == nil || *s.sentiment != 0.25 {
		t.Errorf("scores = %v, %v, want NULL, 0.25", deref(s.relevance), deref(s.sentiment))
	}

	if len(linked) != 1 || linked[0].Relevance != nil {
		t.Errorf("linked %+v, want one link with nil relevance", linked)
	}
}

func TestLinkSavesLosingTerms(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()
	p := f.post(0, "en")

	linked := f.link(p, "Volvo Cars, alltså Volvo, ökar försäljningen.",
		ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company", Relevance: new(80), Sentiment: new(0.5)},
		ExtractedEntity{Key: "volvo_car_corporation", Name: "Volvo Car Corporation", Term: "Volvo", Kind: "company", Relevance: new(30), Sentiment: new(-0.5)},
	)

	f.wantScore(p, "volvo_cars", 80, 0.5)

	for _, term := range []string{"volvo cars", "volvo"} {
		if n := f.count(`SELECT count(*) FROM entity_terms WHERE key = 'volvo_cars' AND lang = 'en' AND lower(term) = $1`, term); n != 1 {
			t.Errorf("en term %q saved %d times, want once", term, n)
		}
	}

	if len(linked) != 1 || !slices.Contains(linked[0].Names, "volvo") || !slices.Contains(linked[0].Names, "volvo cars") {
		t.Errorf("linked %+v, want names with both terms", linked)
	}
}

func TestLinkCapFive(t *testing.T) {
	f := entityDB(t)
	names := []string{"Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot"}
	extracted := make([]ExtractedEntity, 0, len(names))

	for _, n := range names {
		extracted = append(extracted, ExtractedEntity{Key: strings.ToLower(n), Name: n, Term: n, Kind: "company", Relevance: new(90)})
	}

	p := f.post(0, "en")
	linked := f.link(p, strings.Join(names, " "), extracted...)

	if want := []string{"alpha", "bravo", "charlie", "delta", "echo"}; !slices.Equal(linkedKeys(linked), want) {
		t.Errorf("linked %v, want the first five %v", linkedKeys(linked), want)
	}

	if n := f.count(`SELECT count(*) FROM post_entities WHERE post_id = $1`, p.ID); n != 5 {
		t.Errorf("links %d, want 5", n)
	}

	if n := f.count(`SELECT count(*) FROM entities WHERE key = 'foxtrot'`); n != 0 {
		t.Errorf("sixth entity was created")
	}
}

func TestMergeCarriesScores(t *testing.T) {
	f := entityDB(t)

	f.exec(
		`INSERT INTO entities (key, name, kind, status) VALUES ('volvo_car_corp', 'Volvo Car Corp', 'company', 'active'), ('volvo_cars', 'Volvo Cars', 'company', 'active')`,
	)

	moved, both := f.post(0, "en"), f.post(1, "en")

	f.exec(
		fmt.Sprintf(`INSERT INTO post_entities (post_id, entity, relevance, sentiment) VALUES ('%s', 'volvo_car_corp', 70, 0.25)`, moved.ID),
		fmt.Sprintf(`INSERT INTO post_entities (post_id, entity, relevance, sentiment) VALUES ('%s', 'volvo_car_corp', 20, -0.75), ('%s', 'volvo_cars', 90, 0.5)`, both.ID, both.ID),
	)

	if err := f.s.MergeEntities(context.Background(), "volvo_car_corp", "volvo_cars"); err != nil {
		t.Fatal(err)
	}

	f.wantScore(moved, "volvo_cars", 70, 0.25)
	f.wantScore(both, "volvo_cars", 90, 0.5)
}

func TestLinkEntitiesPromotes(t *testing.T) {
	f := entityDB(t)
	f.exec(
		`INSERT INTO entities (key, name, kind) VALUES ('sodium_ion', 'Sodium-ion battery', 'technology')`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('sodium_ion', 'en', 'sodium-ion')`,
	)

	e := ExtractedEntity{Key: "sodium_ion", Name: "Sodium-ion battery", Term: "sodium-ion", Kind: "technology"}
	article := "Sodium-ion is coming."

	status := func(linked []domain.LinkedEntity) string {
		t.Helper()

		if len(linked) != 1 || linked[0].Key != "sodium_ion" {
			t.Fatalf("linked %+v", linked)
		}

		return linked[0].Status
	}

	for site := range 2 {
		if s := status(f.link(f.post(site, "en"), article, e)); s != domain.StatusProposed {
			t.Fatalf("post %d: %s", site, s)
		}
	}

	old := f.post(2, "en")
	if _, err := f.db.Exec(context.Background(), `INSERT INTO post_entities (post_id, entity, created_at) VALUES ($1, 'sodium_ion', now() - interval '31 days')`, old.ID); err != nil {
		t.Fatal(err)
	}

	untrusted := f.post(-1, "en")
	if s := status(f.link(untrusted, article, e)); s != domain.StatusProposed {
		t.Fatalf("old and untrusted posts counted: %s", s)
	}

	if s := status(f.link(f.post(2, "en"), article, e)); s != domain.StatusActive {
		t.Fatalf("third trusted post: %s", s)
	}

	if n := f.count(`SELECT count(*) FROM entities WHERE key = 'sodium_ion' AND status = 'active'`); n != 1 {
		t.Errorf("stored status not active")
	}
}

func TestLinkEntitiesPromotionRules(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()

	f.exec(
		`INSERT INTO entities (key, name, kind) VALUES ('one_domain', 'One domain', 'concept'), ('flagged_source', 'Flagged source', 'concept')`,
		`INSERT INTO sources (domain_id, adapter, url, enabled, status) SELECT id, 'rss', base_url || '/flagged', true, 'flagged' FROM domains WHERE base_url = 'https://d2.example'`,
	)

	support := func(p domain.Post, key string) {
		t.Helper()

		if _, err := f.db.Exec(ctx, `INSERT INTO post_entities (post_id, entity) VALUES ($1, $2)`, p.ID, key); err != nil {
			t.Fatal(err)
		}
	}

	status := func(key string) string {
		t.Helper()

		linked := f.link(f.post(1, "en"), "One domain and flagged source.", ExtractedEntity{Key: key, Name: key, Term: strings.ReplaceAll(key, "_", " "), Kind: "concept"})
		if len(linked) != 1 || linked[0].Key != key {
			t.Fatalf("linked %+v", linked)
		}

		return linked[0].Status
	}

	support(f.post(1, "en"), "one_domain")
	support(f.post(1, "en"), "one_domain")

	if s := status("one_domain"); s != domain.StatusProposed {
		t.Errorf("3 trusted posts on one domain: %s", s)
	}

	flagged := f.post(2, "en")
	if _, err := f.db.Exec(ctx, `UPDATE posts SET source_id = (SELECT id FROM sources WHERE status = 'flagged') WHERE id = $1`, flagged.ID); err != nil {
		t.Fatal(err)
	}

	support(f.post(0, "en"), "flagged_source")
	support(flagged, "flagged_source")

	if s := status("flagged_source"); s != domain.StatusProposed {
		t.Errorf("post from an enabled, flagged source counted: %s", s)
	}
}

func (f *entityFixture) idOf(key string) string {
	f.t.Helper()

	var id string
	if err := f.db.QueryRow(context.Background(), `SELECT id FROM entities WHERE key = $1`, key).Scan(&id); err != nil {
		f.t.Fatalf("err get entity id of %s: %v", key, err)
	}

	return id
}

func (f *entityFixture) committedChanges() int {
	f.t.Helper()

	return f.count(`SELECT count(*) FROM changes WHERE pos IS NOT NULL`)
}

func TestLinkRecords(t *testing.T) {
	article := "Nya solid state-batterier från Northvolt."
	battery := ExtractedEntity{Key: "solid_state_battery", Name: "Solid-state battery", Term: "solid state-batteri", Kind: "technology"}

	t.Run("new entity", func(t *testing.T) {
		f := entityDB(t)
		p := f.post(0, "sv")

		f.link(p, article, battery)

		id := f.idOf("solid_state_battery")
		entity := one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity")
		link := one(t, changesOf(t, f.db, domain.ChangePostEntity, p.ID+":"+id), "post_entity")

		if entity.Op != domain.OpCreated || link.Op != domain.OpCreated {
			t.Errorf("ops = %s, %s, want created, created", entity.Op, link.Op)
		}

		if data := dataOf(t, entity); data["key"] != "solid_state_battery" || data["status"] != "proposed" {
			t.Errorf("entity key, status = %v, %v", data["key"], data["status"])
		}

		if data := dataOf(t, link); data["postId"] != p.ID || data["entityId"] != id {
			t.Errorf("link postId, entityId = %v, %v", data["postId"], data["entityId"])
		}

		if posOf(t, entity) >= posOf(t, link) {
			t.Errorf("entity pos %s not before link pos %s", entity.ID, link.ID)
		}

		if n := f.committedChanges(); n != 2 {
			t.Errorf("committed changes = %d, want 2", n)
		}
	})

	t.Run("same pair again", func(t *testing.T) {
		f := entityDB(t)
		p := f.post(0, "sv")

		f.link(p, article, battery)

		before := f.committedChanges()
		f.link(p, article, battery)

		if n := f.committedChanges(); n != before {
			t.Errorf("committed changes = %d, want %d unchanged", n, before)
		}

		id := f.idOf("solid_state_battery")
		one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity")
		one(t, changesOf(t, f.db, domain.ChangePostEntity, p.ID+":"+id), "post_entity")
	})

	t.Run("untrusted post, existing entity", func(t *testing.T) {
		f := entityDB(t)
		f.seedVolvo()

		p := f.post(-1, "sv")
		f.link(p, "Volvo Cars ökar.", ExtractedEntity{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company"})

		id := f.idOf("volvo_cars")

		if got := changesOf(t, f.db, domain.ChangeEntity, id); len(got) != 0 {
			t.Errorf("entity changes = %+v, want none", got)
		}

		link := one(t, changesOf(t, f.db, domain.ChangePostEntity, p.ID+":"+id), "post_entity")
		if link.Op != domain.OpCreated {
			t.Errorf("link op = %s, want created", link.Op)
		}

		if n := f.committedChanges(); n != 1 {
			t.Errorf("committed changes = %d, want 1", n)
		}
	})
}

func TestPromoteRecords(t *testing.T) {
	article := "Sodium-ion is coming."
	sodium := ExtractedEntity{Key: "sodium_ion", Name: "Sodium-ion battery", Term: "sodium-ion", Kind: "technology"}

	t.Run("tipping post updates the entity", func(t *testing.T) {
		f := entityDB(t)
		f.exec(
			`INSERT INTO entities (key, name, kind) VALUES ('sodium_ion', 'Sodium-ion battery', 'technology')`,
			`INSERT INTO entity_terms (key, lang, term) VALUES ('sodium_ion', 'en', 'sodium-ion')`,
		)

		id := f.idOf("sodium_ion")

		for site := range 2 {
			f.link(f.post(site, "en"), article, sodium)

			if got := changesOf(t, f.db, domain.ChangeEntity, id); len(got) != 0 {
				t.Fatalf("post %d: entity changes = %+v, want none before promotion", site, got)
			}
		}

		f.link(f.post(2, "en"), article, sodium)

		updated := one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity")
		if updated.Op != domain.OpUpdated {
			t.Errorf("entity op = %s, want updated", updated.Op)
		}

		if data := dataOf(t, updated); data["status"] != "active" {
			t.Errorf("entity status = %v, want active", data["status"])
		}

		f.link(f.post(0, "en"), article, sodium)

		one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity after a post to an active entity")
	})

	t.Run("created and promoted in one transaction", func(t *testing.T) {
		f := entityDB(t)
		ctx := context.Background()

		posts := []domain.Post{f.post(0, "en"), f.post(1, "en"), f.post(2, "en")}

		if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
			for _, p := range posts {
				if _, err := f.s.LinkEntities(ctx, tx, p, true, article, []ExtractedEntity{sodium}); err != nil {
					return err
				}
			}

			return nil
		}); err != nil {
			t.Fatal(err)
		}

		id := f.idOf("sodium_ion")

		created := one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity")
		if created.Op != domain.OpCreated {
			t.Errorf("entity op = %s, want created", created.Op)
		}

		if data := dataOf(t, created); data["status"] != "active" {
			t.Errorf("entity status = %v, want active", data["status"])
		}

		for _, p := range posts {
			one(t, changesOf(t, f.db, domain.ChangePostEntity, p.ID+":"+id), "post_entity")
		}
	})

	t.Run("created, then promoted by a later transaction", func(t *testing.T) {
		f := entityDB(t)

		for site := range 3 {
			f.link(f.post(site, "en"), article, sodium)
		}

		changes := changesOf(t, f.db, domain.ChangeEntity, f.idOf("sodium_ion"))
		if len(changes) != 2 || changes[0].Op != domain.OpCreated || changes[1].Op != domain.OpUpdated {
			t.Fatalf("entity changes = %+v, want created then updated", changes)
		}

		if got := dataOf(t, changes[0])["status"]; got != "proposed" {
			t.Errorf("created status = %v, want proposed", got)
		}

		if got := dataOf(t, changes[1])["status"]; got != "active" {
			t.Errorf("updated status = %v, want active", got)
		}
	})
}

func TestPublicEntityID(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	name := "Volvo Car Group"

	f.seedVolvo()

	id := f.idOf("volvo_cars")

	check := func(when string) {
		t.Helper()

		es, err := f.s.ListPublic(ctx, domain.EntityFilter{})
		if err != nil || len(es) != 1 || es[0].ID != id {
			t.Errorf("%s: ListPublic = %+v, %v, want id %s", when, es, err, id)
		}

		for _, key := range []string{"volvo_cars", "volvo_car_corporation"} {
			e, err := f.s.GetPublic(ctx, key)
			if err != nil || e.ID != id {
				t.Errorf("%s: GetPublic(%s) = %+v, %v, want id %s", when, key, e, err, id)
			}
		}
	}

	check("before rename")

	if _, err := f.s.PatchEntity(ctx, "volvo_cars", domain.EntityPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}

	e, err := f.s.GetPublic(ctx, "volvo_cars")
	if err != nil || e.Name != name {
		t.Fatalf("rename not saved: %+v, %v", e, err)
	}

	check("after rename")
}

func TestPromptKeys(t *testing.T) {
	f := entityDB(t)
	f.exec(
		`INSERT INTO entities (key, name, kind, status, focus) VALUES ('z_focus', 'Z', 'concept', 'proposed', true)`,
		`INSERT INTO entities (key, name, kind, status, focus, enabled) VALUES ('a_disabled', 'A', 'concept', 'active', true, false)`,
		`INSERT INTO entities (key, name, kind, status) VALUES ('active_weak', 'A', 'concept', 'active'), ('active_strong', 'A', 'concept', 'active')`,
		`INSERT INTO entities (key, name, kind) VALUES ('proposed_strong', 'P', 'concept'), ('proposed_weak', 'P', 'concept')`,
	)

	for i, l := range []struct {
		key string
		age int
	}{
		{"active_strong", 0}, {"active_strong", 0},
		{"active_weak", 31}, {"active_weak", 31}, {"active_weak", 31},
		{"proposed_strong", 0}, {"proposed_strong", 0}, {"proposed_strong", 0},
	} {
		p := f.post(i%3, "sv")
		if _, err := f.db.Exec(context.Background(), `INSERT INTO post_entities (post_id, entity, created_at) VALUES ($1, $2, now() - make_interval(days => $3))`, p.ID, l.key, l.age); err != nil {
			t.Fatal(err)
		}
	}

	keys, err := f.s.PromptKeys(context.Background())
	if want := []string{"z_focus", "active_strong", "active_weak", "proposed_strong", "proposed_weak"}; err != nil || !slices.Equal(keys, want) {
		t.Fatalf("got %v, %v", keys, err)
	}

	f.exec(`INSERT INTO entities (key, name, kind) SELECT 'filler_' || i, 'F', 'concept' FROM generate_series(1, 300) i`)

	keys, err = f.s.PromptKeys(context.Background())
	if err != nil || len(keys) != 300 || !slices.Equal(keys[:5], []string{"z_focus", "active_strong", "active_weak", "proposed_strong", "filler_1"}) {
		t.Errorf("capped: %d %v, %v", len(keys), keys[:min(len(keys), 5)], err)
	}
}

func (f *entityFixture) linkKeys(p domain.Post, keys ...string) {
	f.t.Helper()

	for _, k := range keys {
		f.exec(fmt.Sprintf(`INSERT INTO post_entities (post_id, entity) VALUES ('%s', '%s')`, p.ID, k))
	}
}

func publicKeys(es []domain.PublicEntity) []string {
	keys := make([]string, 0, len(es))

	for _, e := range es {
		keys = append(keys, e.Key)
	}

	return keys
}

func TestListPublicEntities(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()

	f.exec(
		`INSERT INTO entities (key, name, kind, status, focus) VALUES
			('a_weak', 'A', 'company', 'active', true), ('b_strong', 'B', 'technology', 'active', false),
			('c_tie', 'C', 'company', 'active', false), ('d_tie', 'D', 'company', 'active', false)`,
		`INSERT INTO entities (key, name, kind) VALUES ('e_proposed', 'E', 'company')`,
		`INSERT INTO entities (key, name, kind, status, enabled) VALUES ('f_disabled', 'F', 'company', 'active', false)`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('a_weak', 'sv', 'ett'), ('a_weak', 'sv', 'en'), ('a_weak', 'en', 'one')`,
		`INSERT INTO tags (key) VALUES ('electric')`,
		`INSERT INTO categories (key) VALUES ('energy'), ('hidden'), ('proposed_only')`,
		`INSERT INTO categories (key, enabled) VALUES ('off', false)`,
		`INSERT INTO category_tags (category, tag) VALUES
			('energy', 'batteries'), ('energy', 'electric'), ('off', 'batteries'), ('hidden', 'old_tech'), ('proposed_only', 'new_tech')`,
		`INSERT INTO entity_tags (entity, tag) VALUES
			('a_weak', 'electric'), ('b_strong', 'batteries'), ('b_strong', 'electric'), ('b_strong', 'new_tech'),
			('c_tie', 'old_tech'), ('d_tie', 'new_tech'), ('e_proposed', 'batteries'), ('f_disabled', 'batteries')`,
	)

	for i, key := range []string{"b_strong", "b_strong", "a_weak", "c_tie", "d_tie"} {
		f.linkKeys(f.post(i%3, "sv"), key)
	}

	// Outside the strength window.
	f.exec(`UPDATE post_entities SET created_at = now() - interval '31 days' WHERE entity = 'd_tie'`)

	list := func(filter domain.EntityFilter) []string {
		es, err := f.s.ListPublic(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}

		return publicKeys(es)
	}

	all := []string{"b_strong", "a_weak", "c_tie", "d_tie"}

	cases := map[string]struct {
		filter domain.EntityFilter
		want   []string
	}{
		"strength then key":    {domain.EntityFilter{}, all},
		"kind":                 {domain.EntityFilter{Kind: "technology"}, []string{"b_strong"}},
		"unknown kind":         {domain.EntityFilter{Kind: "person"}, nil},
		"tag":                  {domain.EntityFilter{Tag: "electric"}, []string{"b_strong", "a_weak"}},
		"proposed tag":         {domain.EntityFilter{Tag: "new_tech"}, nil},
		"disabled tag":         {domain.EntityFilter{Tag: "old_tech"}, nil},
		"category":             {domain.EntityFilter{Category: "energy"}, []string{"b_strong", "a_weak"}},
		"disabled category":    {domain.EntityFilter{Category: "off"}, nil},
		"category of hidden":   {domain.EntityFilter{Category: "hidden"}, nil},
		"category of proposed": {domain.EntityFilter{Category: "proposed_only"}, nil},
		"unknown category":     {domain.EntityFilter{Category: "nope"}, nil},
		"kind and tag":         {domain.EntityFilter{Kind: "company", Tag: "electric"}, []string{"a_weak"}},
		"limit":                {domain.EntityFilter{Filter: query.Filter{Limit: "2"}}, all[:2]},
		"offset":               {domain.EntityFilter{Filter: query.Filter{Limit: "2", Offset: "2"}}, all[2:]},
	}

	for name, c := range cases {
		if got := list(c.filter); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}

	es, err := f.s.ListPublic(ctx, domain.EntityFilter{})
	if err != nil {
		t.Fatal(err)
	}

	b, a := es[0], es[1]
	if b.Strength != 2 || a.Strength != 1 || es[3].Strength != 0 {
		t.Errorf("strength %d %d %d", b.Strength, a.Strength, es[3].Strength)
	}

	if !slices.Equal(b.Tags, []string{"batteries", "electric"}) || b.Name != "B" || b.Kind != "technology" {
		t.Errorf("b_strong %+v", b)
	}

	if !slices.Equal(a.Terms["sv"], []string{"en", "ett"}) || !slices.Equal(a.Terms["en"], []string{"one"}) {
		t.Errorf("a_weak terms %v", a.Terms)
	}

	if es[2].Tags == nil || es[2].Terms == nil || len(es[2].Tags) != 0 || len(es[2].Terms) != 0 {
		t.Errorf("c_tie tags %v, terms %v", es[2].Tags, es[2].Terms)
	}
}

func TestGetPublicEntity(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()

	f.exec(
		`INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active')`,
		`INSERT INTO entities (key, name, kind) VALUES ('northvolt', 'Northvolt', 'company')`,
		`INSERT INTO entities (key, name, kind, status, enabled) VALUES ('off', 'Off', 'company', 'active', false)`,
		`INSERT INTO entity_aliases (alias, key) VALUES ('volvo_car_corporation', 'volvo_cars'), ('northvolt_ab', 'northvolt'), ('off_alias', 'off')`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('volvo_cars', 'sv', 'Volvo Cars')`,
		`INSERT INTO entity_tags (entity, tag) VALUES ('volvo_cars', 'batteries'), ('volvo_cars', 'new_tech'), ('volvo_cars', 'old_tech')`,
	)

	f.linkKeys(f.post(0, "sv"), "volvo_cars")

	for _, key := range []string{"volvo_cars", "volvo_car_corporation"} {
		e, err := f.s.GetPublic(ctx, key)
		if err != nil || e.Key != "volvo_cars" || e.Name != "Volvo Cars" || e.Strength != 1 || !slices.Equal(e.Tags, []string{"batteries"}) || !slices.Equal(e.Terms["sv"], []string{"Volvo Cars"}) {
			t.Errorf("%s: %+v, %v", key, e, err)
		}
	}

	for _, key := range []string{"northvolt", "northvolt_ab", "off", "off_alias", "nope"} {
		if _, err := f.s.GetPublic(ctx, key); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: err %v", key, err)
		}
	}
}

// A resolution read before a merge committed still names the merged key. The insert must not bring it back.
func TestLinkEntitiesAliasGuard(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	f.seedVolvo()

	p := f.post(0, "en")
	c := entityCandidate{ExtractedEntity: ExtractedEntity{Name: "Volvo Car Corporation", Term: "Volvo Car Corporation", Kind: "company"}, target: "volvo_car_corporation"}

	var ok bool

	if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) (err error) {
		ok, _, err = f.s.linkEntity(ctx, tx, p, true, c)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if ok || f.count(`SELECT count(*) FROM entities WHERE key = 'volvo_car_corporation'`) != 0 || f.count(`SELECT count(*) FROM post_entities`) != 0 {
		t.Errorf("merged key re-created: linked %v", ok)
	}
}

func adminKeys(es []domain.Entity) []string {
	keys := make([]string, 0, len(es))

	for _, e := range es {
		keys = append(keys, e.Key)
	}

	return keys
}

func TestListAdminEntities(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()

	f.exec(
		`INSERT INTO entities (key, name, kind, status, focus) VALUES ('a_focus', 'Aye', 'company', 'active', true)`,
		`INSERT INTO entities (key, name, kind, status) VALUES ('b_strong', 'Bee', 'technology', 'active'), ('c_proposed', 'Cee', 'company', 'proposed')`,
		`INSERT INTO entities (key, name, kind, status, enabled) VALUES ('d_disabled', 'Dee Name', 'company', 'active', false)`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('c_proposed', 'sv', 'Ceeterm')`,
		`INSERT INTO entity_tags (entity, tag) VALUES ('b_strong', 'batteries'), ('b_strong', 'old_tech')`,
	)

	for i, key := range []string{"b_strong", "b_strong", "c_proposed"} {
		f.linkKeys(f.post(i%3, "sv"), key)
	}

	yes, no := true, false

	cases := map[string]struct {
		filter domain.AdminEntityFilter
		want   []string
	}{
		"focus then strength": {domain.AdminEntityFilter{}, []string{"a_focus", "b_strong", "c_proposed", "d_disabled"}},
		"kind":                {domain.AdminEntityFilter{Kind: "technology"}, []string{"b_strong"}},
		"status":              {domain.AdminEntityFilter{Status: "proposed"}, []string{"c_proposed"}},
		"focused":             {domain.AdminEntityFilter{Focus: &yes}, []string{"a_focus"}},
		"not focused":         {domain.AdminEntityFilter{Focus: &no}, []string{"b_strong", "c_proposed", "d_disabled"}},
		"search key":          {domain.AdminEntityFilter{Search: "STRONG"}, []string{"b_strong"}},
		"search name":         {domain.AdminEntityFilter{Search: "dee n"}, []string{"d_disabled"}},
		"search term":         {domain.AdminEntityFilter{Search: "ceeterm"}, []string{"c_proposed"}},
		"search none":         {domain.AdminEntityFilter{Search: "zzz"}, []string{}},
		"kind and status":     {domain.AdminEntityFilter{Kind: "company", Status: "active"}, []string{"a_focus", "d_disabled"}},
	}

	for name, c := range cases {
		c.filter.Page = 1

		got, err := f.s.ListAdminEntities(ctx, c.filter)
		if err != nil || got.Entities == nil || !slices.Equal(adminKeys(got.Entities), c.want) || got.Total != len(c.want) || got.Page != 1 || got.PageSize != 50 {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}

	all, err := f.s.ListAdminEntities(ctx, domain.AdminEntityFilter{Page: 1})
	if err != nil {
		t.Fatal(err)
	}

	b := all.Entities[1]
	if b.Strength != 2 || b.Status != "active" || !b.Enabled || b.Focus || b.Name != "Bee" || !slices.Equal(b.Tags, []string{"batteries", "old_tech"}) || b.CreatedAt.IsZero() {
		t.Errorf("b_strong %+v", b)
	}

	if c := all.Entities[2]; !slices.Equal(c.Terms["sv"], []string{"Ceeterm"}) || c.Tags == nil {
		t.Errorf("c_proposed %+v", c)
	}

	page2, err := f.s.ListAdminEntities(ctx, domain.AdminEntityFilter{Page: 2})
	if err != nil || page2.Entities == nil || len(page2.Entities) != 0 || page2.Total != 4 {
		t.Errorf("page 2: %+v, %v", page2, err)
	}
}

func TestGetAdminEntity(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	f.seedVolvo()

	f.exec(
		`INSERT INTO entity_aliases (alias, key) VALUES ('vcc', 'volvo_cars')`,
		`INSERT INTO entity_tags (entity, tag) VALUES ('volvo_cars', 'batteries'), ('volvo_cars', 'old_tech')`,
	)

	f.linkKeys(f.post(0, "en"), "volvo_cars")
	f.linkKeys(f.post(1, "en"), "volvo_cars")
	f.linkKeys(f.post(-1, "en"), "volvo_cars")
	old := f.post(2, "en")
	f.linkKeys(old, "volvo_cars")
	f.exec(fmt.Sprintf(`UPDATE post_entities SET created_at = now() - interval '31 days' WHERE post_id = '%s'`, old.ID))

	for i := range 21 {
		f.exec(fmt.Sprintf(`INSERT INTO discovery_search_queries (normalized_entity, action, query, created_at) VALUES ('volvo_cars', 'buyback', 'q%d', now() - interval '%d minutes')`, i, i))
	}

	f.exec(`INSERT INTO discovery_search_queries (normalized_entity, action, query) VALUES ('other', 'buyback', 'other')`)

	e, err := f.s.GetAdminEntity(ctx, "volvo_cars")
	if err != nil {
		t.Fatal(err)
	}

	if e.Key != "volvo_cars" || e.Name != "Volvo Cars" || e.Kind != "company" || e.Status != "active" || e.Strength != 3 || e.Support != 2 {
		t.Errorf("entity %+v", e)
	}

	if !slices.Equal(e.Aliases, []string{"vcc", "volvo_car_corporation"}) || !slices.Equal(e.Tags, []string{"batteries", "old_tech"}) || !slices.Equal(e.Terms["en"], []string{"Volvo Cars"}) {
		t.Errorf("aliases %v, tags %v, terms %v", e.Aliases, e.Tags, e.Terms)
	}

	if len(e.Queries) != 20 || e.Queries[0].Query != "q0" || e.Queries[19].Query != "q19" || e.Queries[0].NormalizedEntity != "volvo_cars" || e.Queries[0].Result != nil {
		t.Errorf("queries %d %+v", len(e.Queries), e.Queries)
	}

	for _, key := range []string{"nope", "volvo_car_corporation"} {
		if _, err := f.s.GetAdminEntity(ctx, key); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: err %v", key, err)
		}
	}

	f.exec(`INSERT INTO entities (key, name, kind) VALUES ('bare', 'Bare', 'concept')`)

	bare, err := f.s.GetAdminEntity(ctx, "bare")
	if err != nil || bare.Aliases == nil || bare.Queries == nil || bare.Tags == nil || bare.Terms == nil || bare.Support != 0 {
		t.Errorf("bare %+v, %v", bare, err)
	}
}

func (f *entityFixture) linkAt(p domain.Post, key, ago string) {
	f.t.Helper()

	f.exec(fmt.Sprintf(`INSERT INTO post_entities (post_id, entity, created_at) VALUES ('%s', '%s', now() - interval '%s')`, p.ID, key, ago))
}

// A nil relevance stores NULL, like a link from before scoring.
func (f *entityFixture) linkRelevance(p domain.Post, key string, relevance any, ago string) {
	f.t.Helper()

	if _, err := f.db.Exec(context.Background(), `INSERT INTO post_entities (post_id, entity, relevance, created_at) VALUES ($1, $2, $3, now() - $4::interval)`, p.ID, key, relevance, ago); err != nil {
		f.t.Fatalf("err link %s: %v", key, err)
	}
}

func TestStrengthCountsRelevant(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()

	f.exec(`INSERT INTO entities (key, name, kind, status) VALUES ('mixed', 'Mixed', 'company', 'active')`)

	f.linkRelevance(f.post(0, "sv"), "mixed", 90, "0 days")
	f.linkRelevance(f.post(1, "sv"), "mixed", nil, "0 days")
	f.linkRelevance(f.post(2, "sv"), "mixed", 20, "0 days")

	public, err := f.s.ListPublic(ctx, domain.EntityFilter{})
	if err != nil || len(public) != 1 || public[0].Strength != 2 {
		t.Errorf("public %+v, %v, want strength 2", public, err)
	}

	admin, err := f.s.ListAdminEntities(ctx, domain.AdminEntityFilter{Page: 1})
	if err != nil || len(admin.Entities) != 1 || admin.Entities[0].Strength != 2 {
		t.Errorf("admin %+v, %v, want strength 2", admin, err)
	}
}

func TestPromoteCountsRelevant(t *testing.T) {
	cases := map[string]struct {
		relevance *int
		want      string
	}{
		"below threshold": {new(20), domain.StatusProposed},
		"relevant":        {new(60), domain.StatusActive},
		"unscored":        {nil, domain.StatusActive},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := entityDB(t)
			f.exec(
				`INSERT INTO entities (key, name, kind) VALUES ('sodium_ion', 'Sodium-ion battery', 'technology')`,
				`INSERT INTO entity_terms (key, lang, term) VALUES ('sodium_ion', 'en', 'sodium-ion')`,
			)

			e := ExtractedEntity{Key: "sodium_ion", Name: "Sodium-ion battery", Term: "sodium-ion", Kind: "technology", Relevance: c.relevance}

			var linked []domain.LinkedEntity
			for site := range 3 {
				linked = f.link(f.post(site, "en"), "Sodium-ion is coming.", e)
			}

			if len(linked) != 1 || linked[0].Status != c.want {
				t.Errorf("third trusted post on two domains: %+v, want %s", linked, c.want)
			}

			if n := f.count(`SELECT count(*) FROM entities WHERE key = 'sodium_ion' AND status = $1`, c.want); n != 1 {
				t.Errorf("stored status is not %s", c.want)
			}
		})
	}
}

func TestSupportCountsRelevant(t *testing.T) {
	f := entityDB(t)
	f.seedVolvo()

	f.linkRelevance(f.post(0, "en"), "volvo_cars", 20, "0 days")
	f.linkRelevance(f.post(1, "en"), "volvo_cars", nil, "0 days")
	f.linkRelevance(f.post(2, "en"), "volvo_cars", 80, "0 days")

	e, err := f.s.GetAdminEntity(context.Background(), "volvo_cars")
	if err != nil || e.Support != 2 {
		t.Errorf("support %d, %v, want 2", e.Support, err)
	}
}

func TestFocusDepthUsesRelevantPost(t *testing.T) {
	f := entityDB(t)
	yes := true

	f.exec(
		`INSERT INTO entities (key, name, kind) VALUES ('volvo_cars', 'Volvo Cars', 'company')`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('volvo_cars', 'sv', 'Volvo Svenska')`,
	)

	older, newer := f.post(0, "sv"), f.post(1, "en")
	f.linkRelevance(older, "volvo_cars", 80, "2 days")
	f.linkRelevance(newer, "volvo_cars", 10, "1 day")

	id, err := f.s.PatchEntity(context.Background(), "volvo_cars", domain.EntityPatch{Focus: &yes})
	if err != nil || id == "" {
		t.Fatalf("focus on: %q, %v", id, err)
	}

	if n := f.count(`
		SELECT count(*) FROM discovery_search_queries q JOIN discovery_search_query_posts qp ON qp.query_id = q.id
		WHERE q.id = $1 AND q.query = 'Volvo Svenska' AND qp.post_id = $2
		`, id, older.ID); n != 1 {
		t.Errorf("depth query not from the newest relevant post: %d", n)
	}
}

func TestPromptKeysOrderRelevant(t *testing.T) {
	f := entityDB(t)

	// a_noisy has more links, so only counting relevant ones ranks b_relevant first.
	f.exec(`INSERT INTO entities (key, name, kind, status) VALUES ('a_noisy', 'A', 'concept', 'active'), ('b_relevant', 'B', 'concept', 'active')`)

	f.linkRelevance(f.post(0, "sv"), "a_noisy", 10, "0 days")
	f.linkRelevance(f.post(1, "sv"), "a_noisy", 10, "0 days")
	f.linkRelevance(f.post(2, "sv"), "b_relevant", 80, "0 days")

	keys, err := f.s.PromptKeys(context.Background())
	if want := []string{"b_relevant", "a_noisy"}; err != nil || !slices.Equal(keys, want) {
		t.Errorf("got %v, %v, want %v", keys, err, want)
	}
}

func TestPatchEntityFocus(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	yes, no := true, false

	f.exec(
		`INSERT INTO entities (key, name, kind) VALUES ('volvo_cars', 'Volvo Cars', 'company'), ('northvolt', 'Northvolt', 'company'), ('lonely', 'Lonely', 'concept'), ('blank', '', 'concept')`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('volvo_cars', 'sv', 'Volvo Personvagnar'), ('volvo_cars', 'sv', 'Volvo Cars Sverige'), ('volvo_cars', 'en', 'Volvo'), ('northvolt', 'en', 'Northvolt AB')`,
	)

	newest := f.post(0, "sv")
	f.linkAt(f.post(1, "en"), "volvo_cars", "2 days")
	f.linkAt(newest, "volvo_cars", "1 day")
	f.linkAt(f.post(2, "sv"), "northvolt", "1 day")
	f.linkAt(f.post(2, "sv"), "blank", "1 day")

	id, err := f.s.PatchEntity(ctx, "volvo_cars", domain.EntityPatch{Focus: &yes})
	if err != nil || id == "" {
		t.Fatalf("focus on: %q, %v", id, err)
	}

	if n := f.count(`
		SELECT count(*) FROM discovery_search_queries q JOIN discovery_search_query_posts qp ON qp.query_id = q.id
		WHERE q.id = $1 AND q.action = 'depth' AND q.normalized_entity = 'volvo_cars' AND q.query = 'Volvo Cars Sverige' AND qp.post_id = $2
		`, id, newest.ID); n != 1 || f.count(`SELECT count(*) FROM discovery_search_query_posts`) != 1 {
		t.Errorf("depth query %d", n)
	}

	if f.count(`SELECT count(*) FROM entities WHERE key = 'volvo_cars' AND focus`) != 1 {
		t.Error("focus not set")
	}

	if id, err := f.s.PatchEntity(ctx, "northvolt", domain.EntityPatch{Focus: &yes}); err != nil || f.count(`SELECT count(*) FROM discovery_search_queries WHERE id = $1 AND query = 'Northvolt'`, id) != 1 {
		t.Errorf("name fallback: %q, %v", id, err)
	}

	for _, key := range []string{"lonely", "blank"} {
		if id, err := f.s.PatchEntity(ctx, key, domain.EntityPatch{Focus: &yes}); err != nil || id != "" || f.count(`SELECT count(*) FROM entities WHERE key = $1 AND focus`, key) != 1 {
			t.Errorf("%s: %q, %v", key, id, err)
		}
	}

	if f.count(`SELECT count(*) FROM discovery_search_queries`) != 2 {
		t.Error("queued without a post or text")
	}

	if id, err := f.s.PatchEntity(ctx, "volvo_cars", domain.EntityPatch{Focus: &no}); err != nil || id != "" || f.count(`SELECT count(*) FROM discovery_search_queries WHERE normalized_entity = 'volvo_cars' AND searched_at IS NULL`) != 1 {
		t.Errorf("focus off: %q, %v", id, err)
	}

	if f.count(`SELECT count(*) FROM entities WHERE key = 'volvo_cars' AND NOT focus`) != 1 {
		t.Error("focus not cleared")
	}
}

func TestPatchEntityFocusTwice(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	yes, no := true, false

	f.seedVolvo()
	f.linkKeys(f.post(0, "en"), "volvo_cars")

	for i, focus := range []*bool{&yes, &no, &yes} {
		id, err := f.s.PatchEntity(ctx, "volvo_cars", domain.EntityPatch{Focus: focus})
		if err != nil || (id != "") != (i == 0) {
			t.Errorf("patch %d: %q, %v", i, id, err)
		}
	}

	if n := f.count(`SELECT count(*) FROM discovery_search_queries WHERE action = 'depth'`); n != 1 {
		t.Errorf("depth queries %d", n)
	}
}

func TestPatchEntity(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	yes, no := true, false
	str := func(s string) *string { return &s }

	f.seedVolvo()

	if _, err := f.s.PatchEntity(ctx, "volvo_cars", domain.EntityPatch{Enabled: &no, Kind: str(" Technology "), Name: str("  Volvo Car Group ")}); err != nil {
		t.Fatal(err)
	}

	if f.count(`SELECT count(*) FROM entities WHERE key = 'volvo_cars' AND NOT enabled AND kind = 'technology' AND name = 'Volvo Car Group' AND NOT focus`) != 1 {
		t.Error("patch not saved")
	}

	if _, err := f.s.PatchEntity(ctx, "volvo_cars", domain.EntityPatch{}); err != nil || f.count(`SELECT count(*) FROM entities WHERE key = 'volvo_cars' AND NOT enabled AND kind = 'technology'`) != 1 {
		t.Errorf("empty patch: %v", err)
	}

	cases := map[string]struct {
		patch domain.EntityPatch
		want  error
	}{
		"kind":       {domain.EntityPatch{Focus: &yes, Kind: str("person")}, domain.ErrUnknownKind},
		"empty name": {domain.EntityPatch{Focus: &yes, Name: str("  ")}, domain.ErrEntityName},
		"long name":  {domain.EntityPatch{Focus: &yes, Name: str(strings.Repeat("å", 201))}, domain.ErrEntityName},
	}

	for name, c := range cases {
		if _, err := f.s.PatchEntity(ctx, "volvo_cars", c.patch); !errors.Is(err, c.want) {
			t.Errorf("%s: err %v", name, err)
		}
	}

	if f.count(`SELECT count(*) FROM entities WHERE key = 'volvo_cars' AND NOT focus AND name = 'Volvo Car Group'`) != 1 {
		t.Error("invalid patch saved")
	}

	if _, err := f.s.PatchEntity(ctx, "volvo_cars", domain.EntityPatch{Name: str(strings.Repeat("å", 200))}); err != nil {
		t.Errorf("200 runes: %v", err)
	}

	if _, err := f.s.PatchEntity(ctx, "nope", domain.EntityPatch{Enabled: &yes}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("unknown: err %v", err)
	}
}

func TestSetEntityTags(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	f.seedVolvo()
	f.exec(`INSERT INTO entity_tags (entity, tag) VALUES ('volvo_cars', 'batteries')`)

	tags := func() []string {
		rows, err := f.db.Query(ctx, `SELECT tag FROM entity_tags WHERE entity = 'volvo_cars' ORDER BY tag`)
		if err != nil {
			t.Fatal(err)
		}

		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}

		return got
	}

	if err := f.s.SetEntityTags(ctx, "volvo_cars", []string{"old_tech", "new_tech", "old_tech"}); err != nil || !slices.Equal(tags(), []string{"new_tech", "old_tech"}) {
		t.Errorf("replace: %v, %v", tags(), err)
	}

	if err := f.s.SetEntityTags(ctx, "volvo_cars", []string{"batteries", "nope"}); !errors.Is(err, domain.ErrUnknownTag) || !slices.Equal(tags(), []string{"new_tech", "old_tech"}) {
		t.Errorf("unknown tag: %v, %v", tags(), err)
	}

	if err := f.s.SetEntityTags(ctx, "nope", []string{"batteries"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("unknown entity: %v", err)
	}

	if err := f.s.SetEntityTags(ctx, "volvo_cars", []string{}); err != nil || len(tags()) != 0 {
		t.Errorf("clear: %v, %v", tags(), err)
	}
}

func TestMergeEntities(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()

	f.exec(
		`INSERT INTO entities (key, name, kind, focus) VALUES ('volvo_car_corp', 'Volvo Car Corp', 'company', true)`,
		`INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active'), ('other', 'Other', 'company', 'active')`,
		`INSERT INTO entity_aliases (alias, key) VALUES ('vcc', 'volvo_car_corp')`,
		`INSERT INTO entity_terms (key, lang, term) VALUES ('volvo_car_corp', 'en', 'Volvo Car Corp'), ('volvo_car_corp', 'en', 'volvo cars'), ('volvo_cars', 'en', 'Volvo Cars')`,
		`INSERT INTO entity_tags (entity, tag) VALUES ('volvo_car_corp', 'batteries'), ('volvo_car_corp', 'new_tech'), ('volvo_cars', 'batteries')`,
		`INSERT INTO discovery_search_queries (normalized_entity, action, query) VALUES ('volvo_car_corp', 'buyback', 'q1'), ('volvo_cars', 'buyback', 'q2'), ('other', 'buyback', 'q3')`,
	)

	both, only := f.post(0, "en"), f.post(1, "en")
	f.linkKeys(both, "volvo_car_corp", "volvo_cars")
	f.linkAt(only, "volvo_car_corp", "3 days")

	if err := f.s.MergeEntities(ctx, "volvo_car_corp", "volvo_cars"); err != nil {
		t.Fatal(err)
	}

	for q, want := range map[string]int{
		`SELECT count(*) FROM entities WHERE key = 'volvo_car_corp'`:                                                0,
		`SELECT count(*) FROM entities WHERE key = 'volvo_cars' AND focus AND status = 'active'`:                    1,
		`SELECT count(*) FROM post_entities WHERE entity = 'volvo_cars'`:                                            2,
		`SELECT count(*) FROM post_entities WHERE entity = 'volvo_cars' AND created_at < now() - interval '2 days'`: 1,
		`SELECT count(*) FROM post_entities`:                                                                        2,
		`SELECT count(*) FROM entity_terms WHERE key = 'volvo_cars'`:                                                2,
		`SELECT count(*) FROM entity_terms WHERE key = 'volvo_cars' AND term = 'Volvo Car Corp'`:                    1,
		`SELECT count(*) FROM entity_tags WHERE entity = 'volvo_cars'`:                                              2,
		`SELECT count(*) FROM entity_aliases WHERE key = 'volvo_cars' AND alias IN ('vcc', 'volvo_car_corp')`:       2,
		`SELECT count(*) FROM entity_aliases`:                                                                       2,
		`SELECT count(*) FROM discovery_search_queries WHERE normalized_entity = 'volvo_cars'`:                      2,
		`SELECT count(*) FROM discovery_search_queries WHERE normalized_entity = 'other'`:                           1,
	} {
		if got := f.count(q); got != want {
			t.Errorf("%s: got %d, want %d", q, got, want)
		}
	}

	if err := f.s.MergeEntities(ctx, "volvo_cars", "volvo_cars"); !errors.Is(err, domain.ErrMergeEntitySelf) {
		t.Errorf("self: err %v", err)
	}

	for _, c := range [][2]string{{"other", "nope"}, {"nope", "other"}, {"other", "vcc"}} {
		if err := f.s.MergeEntities(ctx, c[0], c[1]); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%v: err %v", c, err)
		}
	}

	if f.count(`SELECT count(*) FROM entities WHERE key = 'other'`) != 1 {
		t.Error("failed merge deleted the source")
	}
}

func TestPatchEntityFocusDisabled(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()
	yes, no := true, false

	f.exec(`INSERT INTO entities (key, name, kind, enabled) VALUES ('off', 'Off', 'company', false), ('on', 'On', 'company', true)`)
	f.linkKeys(f.post(0, "en"), "off")
	f.linkKeys(f.post(1, "en"), "on")

	cases := map[string]domain.EntityPatch{
		"off": {Focus: &yes},
		"on":  {Enabled: &no, Focus: &yes},
	}

	for key, patch := range cases {
		if id, err := f.s.PatchEntity(ctx, key, patch); err != nil || id != "" || f.count(`SELECT count(*) FROM entities WHERE key = $1 AND focus AND NOT enabled`, key) != 1 {
			t.Errorf("%s: %q, %v", key, id, err)
		}
	}

	if n := f.count(`SELECT count(*) FROM discovery_search_queries`); n != 0 {
		t.Errorf("queued %d for disabled entities", n)
	}
}

func TestMergeEntitiesPromotesTarget(t *testing.T) {
	f := entityDB(t)

	f.exec(`INSERT INTO entities (key, name, kind, status) VALUES ('to_proposed', 'To', 'company', 'proposed'), ('from_active', 'From', 'company', 'active'), ('lonely', 'Lonely', 'company', 'proposed')`)
	f.linkKeys(f.post(0, "en"), "to_proposed")
	f.linkKeys(f.post(1, "en"), "from_active")
	f.linkKeys(f.post(2, "en"), "from_active")

	if err := f.s.MergeEntities(context.Background(), "from_active", "to_proposed"); err != nil {
		t.Fatal(err)
	}

	if f.count(`SELECT count(*) FROM entities WHERE key = 'to_proposed' AND status = 'active'`) != 1 {
		t.Error("merged support did not promote the target")
	}

	if f.count(`SELECT count(*) FROM entities WHERE key = 'lonely' AND status = 'proposed'`) != 1 {
		t.Error("unrelated entity promoted")
	}
}

func TestSetEntityTagsWaitsForMerge(t *testing.T) {
	f := entityDB(t)
	ctx := context.Background()

	f.exec(`INSERT INTO entities (key, name, kind) VALUES ('gone', 'Gone', 'company')`)

	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	if err := lockEntity(ctx, tx, "gone"); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- f.s.SetEntityTags(ctx, "gone", []string{"batteries"}) }()

	time.Sleep(200 * time.Millisecond)

	if _, err := tx.Exec(ctx, `DELETE FROM entities WHERE key = 'gone'`); err != nil {
		t.Fatal(err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-done; !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("err %v, want no rows", err)
	}
}

func TestPatchEntityRecords(t *testing.T) {
	yes, no := true, false
	str := func(s string) *string { return &s }

	t.Run("changed fields", func(t *testing.T) {
		cases := map[string]struct {
			patch domain.EntityPatch
			field string
			want  any
		}{
			"name":    {domain.EntityPatch{Name: str("Volvo Car Group")}, "name", "Volvo Car Group"},
			"kind":    {domain.EntityPatch{Kind: str("technology")}, "kind", "technology"},
			"enabled": {domain.EntityPatch{Enabled: &no}, "enabled", false},
		}

		for name, c := range cases {
			t.Run(name, func(t *testing.T) {
				f := entityDB(t)
				f.seedVolvo()
				id := f.idOf("volvo_cars")

				if _, err := f.s.PatchEntity(context.Background(), "volvo_cars", c.patch); err != nil {
					t.Fatal(err)
				}

				updated := one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity")
				if updated.Op != domain.OpUpdated {
					t.Errorf("op = %s, want updated", updated.Op)
				}

				data := dataOf(t, updated)
				if data["id"] != id || data[c.field] != c.want {
					t.Errorf("data id, %s = %v, %v, want %s, %v", c.field, data["id"], data[c.field], id, c.want)
				}

				if n := f.committedChanges(); n != 1 {
					t.Errorf("committed changes = %d, want 1", n)
				}
			})
		}
	})

	t.Run("all fields in one change", func(t *testing.T) {
		f := entityDB(t)
		f.seedVolvo()
		id := f.idOf("volvo_cars")

		if _, err := f.s.PatchEntity(context.Background(), "volvo_cars", domain.EntityPatch{Enabled: &no, Kind: str("technology"), Name: str("Volvo Car Group")}); err != nil {
			t.Fatal(err)
		}

		data := dataOf(t, one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity"))
		if data["name"] != "Volvo Car Group" || data["kind"] != "technology" || data["enabled"] != false {
			t.Errorf("data name, kind, enabled = %v, %v, %v", data["name"], data["kind"], data["enabled"])
		}
	})

	t.Run("each patch is its own change", func(t *testing.T) {
		f := entityDB(t)
		f.seedVolvo()
		id := f.idOf("volvo_cars")

		for i, p := range []domain.EntityPatch{{Name: str("Volvo A")}, {Name: str("Volvo B")}} {
			if _, err := f.s.PatchEntity(context.Background(), "volvo_cars", p); err != nil {
				t.Fatal(err)
			}

			if got := changesOf(t, f.db, domain.ChangeEntity, id); len(got) != i+1 {
				t.Fatalf("after patch %d: entity changes = %d, want %d", i, len(got), i+1)
			}
		}
	})

	t.Run("records nothing", func(t *testing.T) {
		cases := map[string]domain.EntityPatch{
			"empty":                 {},
			"focus only":            {Focus: &yes},
			"focus off":             {Focus: &no},
			"same name":             {Name: str("Volvo Cars")},
			"same name, whitespace": {Name: str("  Volvo   Cars ")},
			"same kind":             {Kind: str("company")},
			"same kind, case":       {Kind: str(" Company ")},
			"same enabled":          {Enabled: &yes},
			"all the same":          {Enabled: &yes, Kind: str("company"), Name: str("Volvo Cars")},
			"same values and focus": {Enabled: &yes, Focus: &yes, Name: str("Volvo Cars")},
		}

		for name, p := range cases {
			t.Run(name, func(t *testing.T) {
				f := entityDB(t)
				f.seedVolvo()
				id := f.idOf("volvo_cars")

				if _, err := f.s.PatchEntity(context.Background(), "volvo_cars", p); err != nil {
					t.Fatal(err)
				}

				if got := changesOf(t, f.db, domain.ChangeEntity, id); len(got) != 0 {
					t.Errorf("entity changes = %+v, want none", got)
				}
			})
		}
	})

	t.Run("focus with a changed field", func(t *testing.T) {
		f := entityDB(t)
		f.seedVolvo()
		id := f.idOf("volvo_cars")

		if _, err := f.s.PatchEntity(context.Background(), "volvo_cars", domain.EntityPatch{Focus: &yes, Name: str("Volvo Car Group")}); err != nil {
			t.Fatal(err)
		}

		if updated := one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity"); updated.Op != domain.OpUpdated {
			t.Errorf("op = %s, want updated", updated.Op)
		}
	})

	t.Run("rejected patch", func(t *testing.T) {
		f := entityDB(t)
		f.seedVolvo()

		if _, err := f.s.PatchEntity(context.Background(), "volvo_cars", domain.EntityPatch{Name: str("Volvo Car Group"), Kind: str("person")}); !errors.Is(err, domain.ErrUnknownKind) {
			t.Fatalf("err = %v, want unknown kind", err)
		}

		if _, err := f.s.PatchEntity(context.Background(), "nope", domain.EntityPatch{Name: str("Nope")}); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want no rows", err)
		}

		if n := f.committedChanges(); n != 0 {
			t.Errorf("committed changes = %d, want 0", n)
		}
	})
}

func TestSetEntityTagsRecords(t *testing.T) {
	ctx := context.Background()

	t.Run("replace", func(t *testing.T) {
		f := entityDB(t)
		f.seedVolvo()
		f.exec(`INSERT INTO entity_tags (entity, tag) VALUES ('volvo_cars', 'old_tech')`)
		id := f.idOf("volvo_cars")

		if err := f.s.SetEntityTags(ctx, "volvo_cars", []string{"batteries", "new_tech"}); err != nil {
			t.Fatal(err)
		}

		updated := one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity")
		if updated.Op != domain.OpUpdated {
			t.Errorf("op = %s, want updated", updated.Op)
		}

		data := dataOf(t, updated)
		if data["id"] != id {
			t.Errorf("data id = %v, want %s", data["id"], id)
		}

		if got := sortedStrings(t, data["tags"]); !slices.Equal(got, []string{"batteries", "new_tech"}) {
			t.Errorf("data tags = %v, want every linked key [batteries new_tech]", got)
		}

		if n := f.committedChanges(); n != 1 {
			t.Errorf("committed changes = %d, want 1", n)
		}
	})

	t.Run("clear", func(t *testing.T) {
		f := entityDB(t)
		f.seedVolvo()
		f.exec(`INSERT INTO entity_tags (entity, tag) VALUES ('volvo_cars', 'batteries')`)
		id := f.idOf("volvo_cars")

		if err := f.s.SetEntityTags(ctx, "volvo_cars", []string{}); err != nil {
			t.Fatal(err)
		}

		updated := one(t, changesOf(t, f.db, domain.ChangeEntity, id), "entity")
		if got := sortedStrings(t, dataOf(t, updated)["tags"]); len(got) != 0 {
			t.Errorf("data tags = %v, want none", got)
		}
	})

	t.Run("rejected", func(t *testing.T) {
		f := entityDB(t)
		f.seedVolvo()

		if err := f.s.SetEntityTags(ctx, "volvo_cars", []string{"batteries", "nope"}); !errors.Is(err, domain.ErrUnknownTag) {
			t.Fatalf("err = %v, want unknown tag", err)
		}

		if err := f.s.SetEntityTags(ctx, "nope", []string{"batteries"}); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want no rows", err)
		}

		if n := f.committedChanges(); n != 0 {
			t.Errorf("committed changes = %d, want 0", n)
		}
	})
}

func TestMergeEntitiesRecords(t *testing.T) {
	ctx := context.Background()

	t.Run("links and entities", func(t *testing.T) {
		f := entityDB(t)

		f.exec(
			`INSERT INTO entities (key, name, kind) VALUES ('volvo_car_corp', 'Volvo Car Corp', 'company'), ('volvo_cars', 'Volvo Cars', 'company')`,
			`INSERT INTO entity_aliases (alias, key) VALUES ('vcc', 'volvo_car_corp')`,
		)

		p1, p2 := f.post(0, "en"), f.post(1, "en")
		f.linkKeys(p1, "volvo_car_corp")
		f.linkKeys(p2, "volvo_car_corp", "volvo_cars")

		fromID, toID := f.idOf("volvo_car_corp"), f.idOf("volvo_cars")

		if err := f.s.MergeEntities(ctx, "volvo_car_corp", "volvo_cars"); err != nil {
			t.Fatal(err)
		}

		created := one(t, changesOf(t, f.db, domain.ChangePostEntity, p1.ID+":"+toID), "created link of p1 to the target")
		if created.Op != domain.OpCreated {
			t.Errorf("p1 to op = %s, want created", created.Op)
		}

		if data := dataOf(t, created); data["postId"] != p1.ID || data["entityId"] != toID || data["entityKey"] != "volvo_cars" {
			t.Errorf("p1 to data postId, entityId, entityKey = %v, %v, %v", data["postId"], data["entityId"], data["entityKey"])
		}

		if got := changesOf(t, f.db, domain.ChangePostEntity, p2.ID+":"+toID); len(got) != 0 {
			t.Errorf("p2 to changes = %+v, want none, the link existed", got)
		}

		for _, p := range []domain.Post{p1, p2} {
			removed := one(t, changesOf(t, f.db, domain.ChangePostEntity, p.ID+":"+fromID), "removed link from")
			if removed.Op != domain.OpRemoved {
				t.Errorf("%s from op = %s, want removed", p.ID, removed.Op)
			}

			if data := dataOf(t, removed); data["postId"] != p.ID || data["entityId"] != fromID || data["entityKey"] != "volvo_car_corp" {
				t.Errorf("%s from data postId, entityId, entityKey = %v, %v, %v", p.ID, data["postId"], data["entityId"], data["entityKey"])
			}
		}

		gone := one(t, changesOf(t, f.db, domain.ChangeEntity, fromID), "removed entity")
		if gone.Op != domain.OpRemoved {
			t.Errorf("from op = %s, want removed", gone.Op)
		}

		if data := dataOf(t, gone); data["id"] != fromID || data["key"] != "volvo_car_corp" || data["name"] != "Volvo Car Corp" || data["mergedInto"] != toID {
			t.Errorf("from data id, key, name, mergedInto = %v, %v, %v, %v, want %s, volvo_car_corp, Volvo Car Corp, %s", data["id"], data["key"], data["name"], data["mergedInto"], fromID, toID)
		}

		if got := sortedStrings(t, dataOf(t, gone)["aliases"]); !slices.Equal(got, []string{"vcc"}) {
			t.Errorf("from aliases = %v, want [vcc], its last state before the merge moved them", got)
		}

		target := one(t, changesOf(t, f.db, domain.ChangeEntity, toID), "target")
		if target.Op != domain.OpUpdated {
			t.Errorf("to op = %s, want updated", target.Op)
		}

		if data := dataOf(t, target); data["id"] != toID || !slices.Contains(sortedStrings(t, data["aliases"]), "volvo_car_corp") {
			t.Errorf("to data id, aliases = %v, %v, want %s with volvo_car_corp", data["id"], data["aliases"], toID)
		}

		if n := f.committedChanges(); n != 5 {
			t.Errorf("committed changes = %d, want 5: 1 link created, 2 links removed, entity removed, entity updated", n)
		}
	})

	t.Run("aliases of from and its key", func(t *testing.T) {
		f := entityDB(t)

		f.exec(
			`INSERT INTO entities (key, name, kind) VALUES ('from_key', 'From', 'company'), ('to_key', 'To', 'company')`,
			`INSERT INTO entity_aliases (alias, key) VALUES ('old_alias', 'from_key')`,
		)

		toID := f.idOf("to_key")

		if err := f.s.MergeEntities(ctx, "from_key", "to_key"); err != nil {
			t.Fatal(err)
		}

		target := one(t, changesOf(t, f.db, domain.ChangeEntity, toID), "target")

		got := sortedStrings(t, dataOf(t, target)["aliases"])
		if !slices.Equal(got, []string{"from_key", "old_alias"}) {
			t.Errorf("to aliases = %v, want [from_key old_alias]", got)
		}
	})

	t.Run("promotion folds into the target change", func(t *testing.T) {
		f := entityDB(t)

		f.exec(`INSERT INTO entities (key, name, kind, status) VALUES ('to_proposed', 'To', 'company', 'proposed'), ('from_active', 'From', 'company', 'active')`)
		f.linkKeys(f.post(0, "en"), "to_proposed")
		f.linkKeys(f.post(1, "en"), "from_active")
		f.linkKeys(f.post(2, "en"), "from_active")

		toID := f.idOf("to_proposed")

		if err := f.s.MergeEntities(ctx, "from_active", "to_proposed"); err != nil {
			t.Fatal(err)
		}

		target := one(t, changesOf(t, f.db, domain.ChangeEntity, toID), "target")
		if target.Op != domain.OpUpdated {
			t.Errorf("to op = %s, want updated", target.Op)
		}

		data := dataOf(t, target)
		if data["status"] != "active" || !slices.Contains(sortedStrings(t, data["aliases"]), "from_active") {
			t.Errorf("to data status, aliases = %v, %v, want active with from_active", data["status"], data["aliases"])
		}
	})

	t.Run("rejected merge", func(t *testing.T) {
		f := entityDB(t)

		f.exec(`INSERT INTO entities (key, name, kind) VALUES ('a', 'A', 'company')`)
		f.linkKeys(f.post(0, "en"), "a")

		if err := f.s.MergeEntities(ctx, "a", "a"); !errors.Is(err, domain.ErrMergeEntitySelf) {
			t.Fatalf("self: err = %v", err)
		}

		for _, c := range [][2]string{{"a", "nope"}, {"nope", "a"}} {
			if err := f.s.MergeEntities(ctx, c[0], c[1]); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("%v: err = %v, want no rows", c, err)
			}
		}

		if n := f.committedChanges(); n != 0 {
			t.Errorf("committed changes = %d, want 0", n)
		}
	})
}
