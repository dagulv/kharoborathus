package postgres

import (
	"context"
	"encoding/json"
	"strconv"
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

// A consumer must be able to replay withdrawals without keeping the old
// quoted text. Compare its entire state after each transaction with SQL.
func TestGraphReplayLifecycle(t *testing.T) {
	f := changeDB(t)
	ctx := t.Context()
	es := NewEntityStore(f.db)
	cs := NewChangeStore(f.db)
	f.exec("INSERT INTO entities(key,name,kind) VALUES ('old','Old','company')")
	if _, err := cs.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	replay := map[string]any{}
	var after int64
	check := func() {
		t.Helper()
		changes, err := cs.ListChanges(ctx, after, 500)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range changes {
			after++
			if strconv.FormatInt(after, 10) != c.ID {
				t.Fatalf("gap %d %s", after, c.ID)
			}
			if c.Kind != "edge" && c.Kind != "edge_assertion" {
				continue
			}
			var data map[string]any
			if err := json.Unmarshal(c.Data, &data); err != nil {
				t.Fatal(err)
			}
			id := data["id"]
			if c.Kind == "edge_assertion" {
				id = data["assertionId"]
			}
			key := c.Kind + "/" + id.(string)
			switch c.Op {
			case "removed":
				if replay[key] == nil || data["quote"] != nil {
					t.Fatal(key, data)
				}
				delete(replay, key)
			case "created", "updated":
				if (replay[key] == nil) != (c.Op == "created") {
					t.Fatal(key, c.Op)
				}
				replay[key] = data
			}
		}
		var equal bool
		if err := f.db.QueryRow(ctx, `SELECT COALESCE(jsonb_object_agg(k,d),'{}')=$1::jsonb FROM
 (SELECT 'edge/'||id k,edge_change(id) d FROM supported_edges UNION ALL
 SELECT 'edge_assertion/'||id,assertion_change(id) FROM live_assertions) s WHERE d IS NOT NULL`, replay).Scan(&equal); err != nil || !equal {
			t.Fatalf("replay mismatch %v %v", replay, err)
		}
		if n, err := cs.Reconcile(ctx); err != nil || n != 0 {
			t.Fatal("unexpected reconciliation", n, err)
		}
	}
	post := domain.Post{ID: f.postID, SourceID: f.sourceID, FetchedAt: time.Now(), Content: "Old owns 20% of Northvolt."}
	claim := domain.ValidatedAssertion{From: "old", To: "northvolt", Statement: "assert", Type: "owns", Quote: post.Content, Props: map[string]any{"percent": 20.0}}
	write := func(p domain.Post, trusted bool, claims ...domain.ValidatedAssertion) {
		f.tx(func(tx pgx.Tx) error { return WriteEdges(ctx, tx, p, 1, trusted, claims) })
		check()
	}
	write(post, true, claim)
	before := after
	write(post, true, claim)
	if before != after {
		t.Fatal("unchanged replay emitted changes")
	}
	other := post
	other.ID, other.SourceID = f.discoveredPostID, f.discoveredID
	other.FetchedAt = post.FetchedAt.AddDate(0, 0, 1)
	hostile := claim
	hostile.Statement = "end"
	write(other, false, hostile)
	if after != before {
		t.Fatal("untrusted end changed graph")
	}
	write(other, false, claim)
	if len(replay) != 3 {
		t.Fatal("missing corroboration")
	}
	if err := es.MergeEntities(ctx, "old", "volvo_cars"); err != nil {
		t.Fatal(err)
	}
	check()
	for _, hide := range []bool{true, false} {
		f.tx(func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE posts SET editorial_review=CASE WHEN $2 THEN '{"path":""}'::jsonb END WHERE id=$1`, post.ID, hide); err != nil {
				return err
			}
			return reconcilePost(ctx, tx, post, 1, false, nil, hide)
		})
		check()
	}
	post.Content = "Correction."
	write(post, true)
	if len(replay) != 0 {
		t.Fatal("withdrawal left evidence")
	}
}
