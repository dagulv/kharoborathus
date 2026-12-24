package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

func TestMergeGraphEvidence(t *testing.T) {
	f := changeDB(t)
	ctx := t.Context()
	es := NewEntityStore(f.db)
	f.exec("INSERT INTO entities(key,name,kind) VALUES ('old','Old','company'),('bad','Bad','technology')")
	snapshot := time.Now().UTC().Truncate(time.Hour)
	for i, target := range []string{"old", "northvolt"} {
		p := domain.Post{ID: []string{f.postID, f.discoveredPostID}[i], SourceID: f.sourceID, Content: "Volvo Cars owns " + target, FetchedAt: snapshot.AddDate(0, 0, i)}
		fact := domain.ValidatedAssertion{From: "volvo_cars", To: target, Type: "owns", Quote: p.Content, Statement: "change", Props: map[string]any{"percent": float64(40 + i)}}
		f.tx(func(tx pgx.Tx) error { return WriteEdges(ctx, tx, p, 1, true, []domain.ValidatedAssertion{fact}) })
	}
	var older string
	if err := f.db.QueryRow(ctx, "SELECT id FROM edges WHERE to_entity='old'").Scan(&older); err != nil {
		t.Fatal(err)
	}
	if err := es.MergeEntities(ctx, "old", "bad"); !errors.Is(err, domain.ErrEntityBoundary) {
		t.Fatalf("invalid target: %v", err)
	}
	if err := es.MergeEntities(ctx, "old", "northvolt"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM live_assertions a JOIN edges g ON a.edge_id=g.id WHERE g.id=$1 AND g.to_entity='northvolt' AND g.props->>'percent'='41' AND EXISTS (SELECT 1 FROM live_assertions x WHERE x.id::text=g.support->>'percent')`, older).Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if err := f.db.QueryRow(ctx, "SELECT count(*) FROM changes WHERE kind='edge' AND op='removed' AND data->>'mergedInto'=$1", older).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := es.MergeEntities(ctx, "volvo_cars", "northvolt"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow(ctx, "SELECT count(*) FROM edge_assertions WHERE superseded_at IS NULL").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestMergeIdenticalEvidence(t *testing.T) {
	f := changeDB(t)
	ctx := t.Context()
	es := NewEntityStore(f.db)
	f.exec("INSERT INTO entities(key,name,kind) VALUES ('old','Old','company')")
	p := domain.Post{ID: f.postID, SourceID: f.sourceID, Content: "Volvo Cars owns Old (Northvolt).", FetchedAt: time.Now()}
	var facts []domain.ValidatedAssertion
	for _, target := range []string{"old", "northvolt"} {
		facts = append(facts, domain.ValidatedAssertion{From: "volvo_cars", To: target, Type: "owns", Quote: p.Content, Statement: "assert", Props: map[string]any{}})
	}
	f.tx(func(tx pgx.Tx) error { return WriteEdges(ctx, tx, p, 1, true, facts) })
	if err := es.MergeEntities(ctx, "old", "northvolt"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM changes c JOIN edges g ON c.data->>'mergedInto'=g.id::text WHERE c.kind='edge' AND c.op='removed'`).Scan(&n); err != nil || n != 1 {
		t.Fatal("missing fold tombstone", n, err)
	}
}
