package postgres

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCaseHistory(t *testing.T) {
	f := entityDB(t)
	p := f.post(0, "sv")
	ctx := t.Context()
	f.exec("INSERT INTO entities(key,name,kind) VALUES('north_mill','North Mill','company')",
		"INSERT INTO post_entities(post_id,entity) SELECT id,'north_mill' FROM posts",
		"UPDATE posts SET content='North Mill förnekar ett avtal.'")
	var id string
	if e := f.db.QueryRow(ctx, "SELECT id FROM entities").Scan(&id); e != nil {
		t.Fatal(e)
	}
	cutoff := time.Now()
	check := func(want int) {
		t.Helper()
		err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
			r := CaseReader{Tx: tx, Known: cutoff}
			got, _, e := r.Text(ctx, []string{id}, []string{"avtal"}, []string{"sv"})
			if e != nil || len(got) != want || want == 1 && got[0].ID != p.ID {
				t.Fatalf("%v %v", got, e)
			}
			_, _, e = r.Families(ctx, id)
			return e
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check(1)
	f.exec("UPDATE posts SET raw_revision=2,content='North Mill avtal.'")
	check(0)
	cutoff = time.Now()
	check(1)
	f.exec("UPDATE posts SET editorial_review='{}'")
	check(0)
}
func TestCaseBroadTextLimit(t *testing.T) {
	f := entityDB(t)
	p := f.post(0, "sv")
	ctx := t.Context()
	f.exec("INSERT INTO entities(key,name,kind) VALUES('north_mill','North Mill','company')",
		`INSERT INTO posts(source_id,domain_id,url,lang,title,short_content,content)
 SELECT source_id,domain_id,'https://posts.example/'||n,'sv','t','','North Mill avtal '||n FROM posts CROSS JOIN generate_series(1,150) n`)
	var id string
	if e := f.db.QueryRow(ctx, "SELECT id FROM entities").Scan(&id); e != nil {
		t.Fatal(e)
	}
	if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
		r := CaseReader{Tx: tx, Known: time.Now()}
		docs, flags, e := r.Text(ctx, []string{id}, []string{"avtal"}, []string{"sv"})
		if e != nil || len(docs) != 100 || len(flags) != 1 || flags[0] != "text_limit" || docs[0].ID == p.ID {
			t.Fatalf("%v %v %d", flags, e, len(docs))
		}
		if _, e = tx.Exec(ctx, "SET LOCAL enable_seqscan=off"); e != nil {
			return e
		}
		var plan string
		if e = tx.QueryRow(ctx, `EXPLAIN (FORMAT JSON) SELECT id FROM posts WHERE to_tsvector('simple',title||' '||content) @@ to_tsquery('simple','avtal')`).Scan(&plan); e != nil {
			return e
		}
		if !strings.Contains(plan, "case_text") {
			t.Error(plan)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
