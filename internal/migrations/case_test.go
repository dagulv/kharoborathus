package migrations_test

import (
	"log/slog"
	"testing"

	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/migrations"
	"github.com/jackc/pgx/v5"
)

func TestCaseUpgrade(t *testing.T) {
	c := t.Context()
	dsn := dbtest.Empty(t)
	l := slog.New(slog.DiscardHandler)
	if err := migrations.MigrateTo(c, dsn, l, 12); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(c, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(c)
	exec := func(q string) {
		if _, e := db.Exec(c, q); e != nil {
			t.Fatal(e)
		}
	}
	exec(`WITH d AS (INSERT INTO domains(base_url) VALUES('https://x.example') RETURNING id),
 s AS (INSERT INTO sources(domain_id,adapter,url) SELECT id,'rss','https://x.example/rss' FROM d RETURNING id,domain_id)
 INSERT INTO posts(source_id,domain_id,url,lang,title,short_content,content) SELECT id,domain_id,'https://x.example/p','en','t','','before' FROM s`)
	if err := migrations.MigrateTo(c, dsn, l, 13); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE posts SET content='after',raw_revision=2")
	exec("UPDATE posts SET content='after'")
	exec("BEGIN; UPDATE posts SET content='rollback'; ROLLBACK")
	exec("UPDATE posts SET editorial_review='{}'")
	var n, open, visible int
	if err := db.QueryRow(c, "SELECT count(*),count(*) filter(where retired_at is null),count(*) filter(where visible) FROM case_post_versions").Scan(&n, &open, &visible); err != nil || n != 3 || open != 1 || visible != 2 {
		t.Fatal(err, n, open, visible)
	}
}
