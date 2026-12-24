package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func identifierDB(t *testing.T) *entityFixture {
	f := entityDB(t)
	f.exec(`INSERT INTO entities(key,name,kind) VALUES ('a','A','company'),('b','B','company'),('p','P','person'),('c','C','concept')`)
	return f
}

func TestIdentifiers(t *testing.T) {
	f := identifierDB(t)
	ctx := context.Background()
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(1, 0, 0)
	for _, k := range []IdentifierKey{
		{" LEI ", "", " 5493001kjtiigc8y1r12 "},
		{"orgnr", "se", "556016-0680"},
		{"qid", "", "q42"},
		{"isin", "", "us0378331005"},
		{"isin", "", "US5949181045"},
		{"ticker", "xnas", "abc"},
	} {
		i := Identifier{Key: k, Entity: "a", Verified: true, Source: "registry", ValidFrom: &start}
		for range 2 {
			if err := PutIdentifier(ctx, tx, i); err != nil {
				t.Fatalf("%v: %v", k, err)
			}
		}
	}
	if err := validateIdentifierKind(ctx, tx, "a", "concept"); !errors.Is(err, ErrIdentifierConflict) {
		t.Fatal(err)
	}
	for _, k := range []IdentifierKey{{"orgnr", "SE", "5560160680"}, {"qid", "", "Q42"}, {"ticker", "XNAS", "ABC"}} {
		if owner, err := LookupIdentifier(ctx, tx, k, start); err != nil || owner != "a" {
			t.Fatal(owner, err)
		}
	}
	key := IdentifierKey{"ticker", "XNAS", "ABC"}
	i := Identifier{Key: key, Entity: "b", Verified: true, Source: "registry", ValidFrom: &end}
	if err := PutIdentifier(ctx, tx, i); !errors.Is(err, ErrIdentifierConflict) {
		t.Fatal(err)
	}
	if err := RetireIdentifier(ctx, tx, "a", key, end); err != nil {
		t.Fatal(err)
	}
	if err := PutIdentifier(ctx, tx, i); err != nil {
		t.Fatal(err)
	}
	i.Key.Namespace = "XNYS"
	if err := PutIdentifier(ctx, tx, i); err != nil {
		t.Fatal(err)
	}
	for at, want := range map[time.Time]string{start: "a", end: "b"} {
		if owner, err := LookupIdentifier(ctx, tx, key, at); err != nil || owner != want {
			t.Fatal(owner, err)
		}
	}
	if err := validateIdentifierMerge(ctx, tx, "a", "b", "company"); err != nil {
		t.Fatal(err)
	}
	if err := transferIdentifiers(ctx, tx, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM entity_identifiers`); n != 0 {
		t.Fatal("uncommitted rows visible")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM entity_identifiers WHERE entity='b'`); n != 8 {
		t.Fatal(n)
	}
}

func TestIdentifierValidation(t *testing.T) {
	f := identifierDB(t)
	ctx := context.Background()
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	now := time.Now()
	for _, k := range []IdentifierKey{{"lei", "", "junk"}, {"orgnr", "NO", "5560160680"}, {"orgnr", "SE", "5560160681"}, {"qid", "", "Q0"}, {"qid", "SE", "Q7"}, {"isin", "", "US0378331006"}, {"ticker", "", "ABC"}, {"ticker", "XNAS", "A B"}, {"other", "", "Q1"}} {
		if err := PutIdentifier(ctx, tx, Identifier{Key: k, Entity: "a", Source: "registry", Verified: true}); err == nil {
			t.Errorf("accepted %v", k)
		}
	}
	a := Identifier{Key: IdentifierKey{"lei", "", "5493001KJTIIGC8Y1R12"}, Entity: "a", Source: "registry", Verified: true}
	for _, change := range []func(*Identifier){
		func(i *Identifier) { i.Entity = "p"; i.Key = IdentifierKey{"qid", "", "Q1"} },
		func(i *Identifier) { i.Entity = "c" },
		func(i *Identifier) { i.Verified = false },
		func(i *Identifier) { i.Source = " " },
		func(i *Identifier) { i.ValidFrom = &now; i.ValidTo = &now },
	} {
		bad := a
		change(&bad)
		if err := PutIdentifier(ctx, tx, bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if err := PutIdentifier(ctx, tx, a); err != nil {
		t.Fatal(err)
	}
	a.Key.Value = "529900T8BM49AURSDO55"
	if err := PutIdentifier(ctx, tx, a); !errors.Is(err, ErrIdentifierConflict) {
		t.Fatal(err)
	}
	a.Entity = "b"
	if err := PutIdentifier(ctx, tx, a); err != nil {
		t.Fatal(err)
	}
	if err := validateIdentifierMerge(ctx, tx, "a", "b", "company"); !errors.Is(err, ErrIdentifierConflict) {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM entity_identifiers`); n != 0 {
		t.Fatal(n)
	}
}

func TestIdentifierParallel(t *testing.T) {
	f := identifierDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	results := make(chan error, 2)
	for _, owner := range []string{"a", "b"} {
		go func() {
			results <- pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
				return PutIdentifier(ctx, tx, Identifier{Key: IdentifierKey{"ticker", "XNAS", "ABC"}, Entity: owner, Verified: true, Source: "registry"})
			})
		}()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrIdentifierConflict) {
		t.Fatal(first, second)
	}
}
