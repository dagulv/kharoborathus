// Package dbtest gives tests a fresh, migrated database. Without TEST_POSTGRES_CONN it starts an embedded Postgres per test binary.
package dbtest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/migrations"
	"github.com/jackc/pgx/v5"
)

// Conn returns the admin conn string: TEST_POSTGRES_CONN, or the package-wide embedded server.
func Conn(t *testing.T) string {
	t.Helper()

	if conn := os.Getenv("TEST_POSTGRES_CONN"); conn != "" {
		return conn
	}

	conn, err := embeddedConn()
	if err != nil {
		t.Fatalf("err start embedded postgres: %v", err)
	}

	return conn
}

// Empty returns the conn string of an unmigrated database, dropped when the test ends.
// Needs a postgres with the Swedish dictionary files, such as the infra/db image.
func Empty(t *testing.T) string {
	t.Helper()

	return create(t, Conn(t), "")
}

func create(t *testing.T, conn, template string) string {
	t.Helper()

	ctx := context.Background()

	admin, err := pgx.Connect(ctx, conn)
	if err != nil {
		t.Fatalf("err connect admin: %v", err)
	}
	defer admin.Close(ctx)

	name := "kharo_test_" + RandomHex(t)

	stmt := "CREATE DATABASE " + name
	if template != "" {
		stmt += " TEMPLATE " + template
	}

	if _, err := admin.Exec(ctx, stmt); err != nil {
		t.Fatalf("err create database: %v", err)
	}

	t.Cleanup(func() {
		admin, err := pgx.Connect(ctx, conn)
		if err != nil {
			t.Errorf("err connect admin: %v", err)
			return
		}
		defer admin.Close(ctx)

		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("err drop database: %v", err)
		}
	})

	u, err := url.Parse(conn)
	if err != nil {
		t.Fatalf("err parse conn: %v", err)
	}

	u.Path = "/" + name

	return u.String()
}

// Seeded is migrated with the category and tag seed kept.
func Seeded(t *testing.T) *database.Database {
	t.Helper()

	conn := Conn(t)
	ctx := context.Background()

	tmpl, err := template(ctx, conn)
	if err != nil {
		t.Fatalf("err prepare template: %v", err)
	}

	connString := create(t, conn, tmpl)

	db, err := database.NewDatabase(ctx, connString)
	if err != nil {
		t.Fatalf("err open database: %v", err)
	}

	t.Cleanup(db.Close)

	return db
}

// New is Seeded without the seed, so tests keep their own fixtures.
func New(t *testing.T) *database.Database {
	t.Helper()

	db := Seeded(t)

	// CASCADE reaches events, which reference tags. A fresh database has none.
	if _, err := db.Exec(context.Background(), `TRUNCATE entity_tags, category_tags, category_terms, categories, tag_aliases, tag_terms, tags CASCADE`); err != nil {
		t.Fatalf("err empty seed: %v", err)
	}

	return db
}

func RandomHex(t *testing.T) string {
	b := make([]byte, 6)

	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}

	return hex.EncodeToString(b)
}

var (
	templateMu    sync.Mutex
	templateReady = map[string]string{}
)

// Keyed by conn, since a test may switch between TEST_POSTGRES_CONN and the embedded server.
func template(ctx context.Context, conn string) (string, error) {
	templateMu.Lock()
	defer templateMu.Unlock()

	if name, ok := templateReady[conn]; ok {
		return name, nil
	}

	name, err := templateName()
	if err != nil {
		return "", err
	}

	if err := ensureTemplate(ctx, conn, name); err != nil {
		return "", err
	}

	templateReady[conn] = name

	return name, nil
}

// Same migrations give the same name, so a shared server reuses the template across runs and packages.
func templateName() (string, error) {
	files := migrations.Files()

	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		return "", fmt.Errorf("err list migrations: %w", err)
	}

	h := sha256.New()
	for _, n := range names {
		b, err := fs.ReadFile(files, n)
		if err != nil {
			return "", fmt.Errorf("err read migration %s: %w", n, err)
		}

		h.Write([]byte(n))
		h.Write(b)
	}

	return "kharo_tmpl_" + hex.EncodeToString(h.Sum(nil))[:12], nil
}

func ensureTemplate(ctx context.Context, conn, name string) error {
	admin, err := pgx.Connect(ctx, conn)
	if err != nil {
		return fmt.Errorf("err connect admin: %w", err)
	}
	// Closing the session also releases the advisory lock.
	defer admin.Close(ctx)

	if _, err := admin.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", name); err != nil {
		return fmt.Errorf("err lock template: %w", err)
	}

	var ready bool
	err = admin.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1 AND datistemplate)", name).Scan(&ready)
	if err != nil {
		return fmt.Errorf("err check template: %w", err)
	}

	if ready {
		return nil
	}

	// A run killed mid-migration leaves a database that is not yet a template.
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("err drop partial template: %w", err)
	}

	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return fmt.Errorf("err create template: %w", err)
	}

	u, err := url.Parse(conn)
	if err != nil {
		return fmt.Errorf("err parse conn: %w", err)
	}

	u.Path = "/" + name

	// Migrate closes its own connection, so the template is left without sessions.
	if err := migrations.Migrate(ctx, u.String(), slog.New(slog.DiscardHandler)); err != nil {
		return fmt.Errorf("err migrate template: %w", err)
	}

	if _, err := admin.Exec(ctx, "ALTER DATABASE "+name+" IS_TEMPLATE true"); err != nil {
		return fmt.Errorf("err mark template: %w", err)
	}

	return nil
}
