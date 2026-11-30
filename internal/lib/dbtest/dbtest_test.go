package dbtest_test

import (
	"context"
	"testing"

	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

const seedCategories = 18

func scalar[T any](t *testing.T, db *database.Database, q string, args ...any) T {
	t.Helper()

	var v T
	if err := db.QueryRow(context.Background(), q, args...).Scan(&v); err != nil {
		t.Fatalf("err query %q: %v", q, err)
	}

	return v
}

func TestConnEmbeddedHasSwedish(t *testing.T) {
	t.Setenv("TEST_POSTGRES_CONN", "")

	if dbtest.Conn(t) == "" {
		t.Fatal("Conn returned empty string without TEST_POSTGRES_CONN")
	}

	db := dbtest.Seeded(t)

	got := scalar[string](t, db, `SELECT to_tsvector('ts_swedish', 'bilarna')::text`)
	if got == "" {
		t.Fatal("ts_swedish gave empty tsvector for 'bilarna'")
	}
}

func TestSeededClonesTemplate(t *testing.T) {
	a := dbtest.Seeded(t)
	b := dbtest.Seeded(t)

	nameA := scalar[string](t, a, `SELECT current_database()`)
	nameB := scalar[string](t, b, `SELECT current_database()`)
	if nameA == nameB {
		t.Fatalf("both Seeded calls share database %q", nameA)
	}

	if _, err := a.Exec(context.Background(), `INSERT INTO categories (key) VALUES ('dbtest_probe')`); err != nil {
		t.Fatalf("err insert probe: %v", err)
	}

	if n := scalar[int](t, a, `SELECT count(*) FROM categories WHERE key = 'dbtest_probe'`); n != 1 {
		t.Fatalf("probe rows in first db = %d, want 1", n)
	}

	if n := scalar[int](t, b, `SELECT count(*) FROM categories WHERE key = 'dbtest_probe'`); n != 0 {
		t.Fatalf("probe leaked into second db: %d rows", n)
	}

	for _, db := range []*database.Database{a, b} {
		n := scalar[int](t, db, `SELECT count(*) FROM categories WHERE key <> 'dbtest_probe'`)
		if n != seedCategories {
			t.Fatalf("seed categories = %d, want %d", n, seedCategories)
		}
	}
}

func TestSeededTemplateNamedByMigrations(t *testing.T) {
	// A shared server may hold templates from older migrations; the embedded one holds only this run's.
	t.Setenv("TEST_POSTGRES_CONN", "")

	db := dbtest.Seeded(t)

	n := scalar[int](t, db, `
		SELECT count(*) FROM pg_database
		WHERE datistemplate
		  AND datname NOT IN ('template0', 'template1')`)
	if n != 1 {
		t.Fatalf("template databases = %d, want 1", n)
	}

	named := scalar[int](t, db, `
		SELECT count(*) FROM pg_database
		WHERE datistemplate AND starts_with(datname, 'kharo_tmpl_')`)
	if named != 1 {
		t.Fatalf("kharo_tmpl_ templates = %d, want 1", named)
	}
}
