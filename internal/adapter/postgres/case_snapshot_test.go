package postgres

import (
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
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
