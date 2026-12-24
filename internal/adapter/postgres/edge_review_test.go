package postgres

import (
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/jackc/pgx/v5"
)

func TestGraphEditorialRevision(t *testing.T) {
	ctx := t.Context()
	db := dbtest.New(t)
	d, s := seedSource(t, db, "https://a.example", "https://a.example/feed")
	id := seedPost(t, db, s, d, "https://a.example/article", "sv", "Published", nil, "0", "0")
	store := NewPostStore(db)
	if _, err := db.Exec(ctx, `INSERT INTO entities(key,kind,name) VALUES ('a','company','A'),('b','company','B');
 UPDATE posts SET raw_revision=1, content='A owns B. A supplies B.'`); err != nil {
		t.Fatal(err)
	}
	p := domain.Post{ID: id, SourceID: s, Content: "A owns B. A supplies B.", FetchedAt: time.Now()}
	claims := []domain.ValidatedAssertion{}
	for _, typ := range []string{"owns", "supplies"} {
		claims = append(claims, domain.ValidatedAssertion{From: "a", To: "b", Type: typ, Statement: "assert", Quote: "A " + typ + " B.", Props: map[string]any{}})
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return WriteEdges(ctx, tx, p, 1, true, claims) }); err != nil {
		t.Fatal(err)
	}
	for i, path := range []string{"", "allowed", "", "allowed"} {
		raw, err := store.NextReview(ctx, i+1, "2100-01-01T00:00:00Z")
		if err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			raw.Content = "A correction."
		}
		if err := store.SaveReview(ctx, raw, i+1, map[string]any{"version": i + 1, "path": path}, path == ""); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM edges").Scan(&n); err != nil || n != map[int]int{1: 2}[i] {
			t.Fatalf("step %d edges %d: %v", i, n, err)
		}
	}
}

