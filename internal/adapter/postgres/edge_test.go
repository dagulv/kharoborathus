package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

func TestEdgeHistory(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()
	p := domain.Post{ID: f.postID, SourceID: f.sourceID, Content: "Volvo Cars owns 40% of Northvolt.", FetchedAt: time.Now()}
	a := domain.ValidatedAssertion{From: "volvo_cars", To: "northvolt", Type: "owns", Quote: p.Content, Statement: "assert", Props: map[string]any{"percent": 40.0}}
	for i := 1; i <= 2; i++ {
		f.tx(func(tx pgx.Tx) error { return WriteEdges(ctx, tx, p, int64(i), true, []domain.ValidatedAssertion{a}) })
	}
	var n int
	if err := f.db.QueryRow(ctx, "SELECT count(*) FROM edge_assertions").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	p.Content = "Correction"
	f.tx(func(tx pgx.Tx) error { return WriteEdges(ctx, tx, p, 3, true, nil) })
	if err := f.db.QueryRow(ctx, "SELECT count(*) FROM edges").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err := f.db.QueryRow(ctx, "SELECT count(*) FROM edge_assertions WHERE superseded_at IS NOT NULL").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestGraphConcurrentEvidence(t *testing.T) {
	f := changeDB(t)
	ctx := t.Context()
	c := domain.ValidatedAssertion{From: "volvo_cars", To: "northvolt", Type: "owns", Quote: "Volvo Cars owns Northvolt.", Statement: "assert", Props: map[string]any{}}
	errs := make(chan error, 2)
	for _, id := range []string{f.postID, f.discoveredPostID} {
		go func() {
			errs <- pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
				return WriteEdges(ctx, tx, domain.Post{ID: id, Content: c.Quote, FetchedAt: time.Now(), SourceID: f.sourceID}, 1, true, []domain.ValidatedAssertion{c})
			})
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var edges, claims int
	if err := f.db.QueryRow(ctx, "SELECT count(distinct edge_id),count(*) FROM live_assertions").Scan(&edges, &claims); err != nil || edges != 1 || claims != 2 {
		t.Fatal(edges, claims, err)
	}
}
