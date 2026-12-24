package postgres

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

func TestEdgeReads(t *testing.T) {
	f := entityDB(t)
	ctx := t.Context()
	s := NewEdgeStore(f.db)
	f.exec(`INSERT INTO entities(key,name,kind,status) VALUES ('one','One','company','active'),('two','Two','company','proposed')`,
		`INSERT INTO edges(from_entity,type,to_entity,relation_key,observed_at) VALUES ('one','owns','two','a','2020-01-04')`)
	for i := range 5 {
		p := f.post(0, "en")
		_, err := f.db.Exec(ctx, `INSERT INTO edge_assertions(edge_id,from_id,to_id,type,post_id,post_revision,body_digest,source_id,trusted,quote,statement,published_at,recorded_at)
 SELECT g.id,f.id,t.id,g.type,p.id,1,'digest',p.source_id,true,$2,'assert',date '2020-01-01'+$3::int,now()
 FROM edges g JOIN entities f ON f.key=g.from_entity JOIN entities t ON t.key=g.to_entity CROSS JOIN posts p CROSS JOIN generate_series(1,$4::int)
 WHERE p.id=$1`, p.ID, string(rune('a'+i)), i, max(1, 2-i))
		if err != nil {
			t.Fatal(err)
		}
	}
	f.exec(`UPDATE posts SET editorial_review='{"path":""}' WHERE id IN (SELECT post_id FROM edge_assertions WHERE quote='e')`)
	one, err := f.s.GetPublic(ctx, "one")
	if err != nil || len(one.Edges) != 1 {
		t.Fatal(one, err)
	}
	e := one.Edges[0]
	if e.Direction != "out" || e.Entity.Key != "two" || e.PostCount != 4 || e.FirstAt.Day() != 1 || e.LatestAt.Day() != 4 || len(e.Evidence) != 3 || e.Evidence[0].Quote != "d" || e.Evidence[2].Quote != "b" {
		t.Fatal(e)
	}
	full, err := s.GetPublic(ctx, e.ID)
	if err != nil || len(full.Evidence) != 5 || full.From.Key != "one" || full.To.Key != "two" {
		t.Fatal(full, err)
	}
	list, err := f.s.ListPublic(ctx, domain.EntityFilter{})
	b, _ := json.Marshal(list)
	if err != nil || len(list) != 1 || strings.Contains(string(b), "edges") {
		t.Fatal(string(b), err)
	}
	two, err := f.s.GetAdminEntity(ctx, "two")
	if err != nil || len(two.Edges) != 1 || two.Edges[0].Direction != "in" {
		t.Fatal(two, err)
	}
	f.exec(`UPDATE edges SET type='partners_with'`)
	one, err = f.s.GetPublic(ctx, "one")
	if err != nil || len(one.Edges) != 1 || one.Edges[0].Direction != "both" {
		t.Fatal(one, err)
	}
	f.exec(`UPDATE entities SET enabled=false WHERE key='two'`)
	one, err = f.s.GetPublic(ctx, "one")
	b, _ = json.Marshal(one)
	if err != nil || !strings.Contains(string(b), `"edges":[]`) {
		t.Fatal(string(b), err)
	}
	if _, err = s.GetPublic(ctx, e.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	f.exec(`UPDATE entities SET enabled=true,kind='person' WHERE key='one'`, `UPDATE entities SET enabled=true WHERE key='two'`, `UPDATE edge_assertions SET edge_id=NULL WHERE quote='e'`)
	if _, err = s.GetPublic(ctx, e.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	private, err := f.s.GetAdminEntity(ctx, "one")
	if err != nil || len(private.Edges) != 1 || len(private.History) != 1 || private.History[0].EdgeID != nil {
		t.Fatal(private, err)
	}
	f.exec(`UPDATE edge_assertions SET superseded_at=now(),reason='hidden' WHERE edge_id IS NOT NULL`, `DELETE FROM edges`)
	history, err := s.GetAdmin(ctx, e.ID)
	if err != nil || len(history.History) != 5 || history.Current != nil || history.History[0].SupersededAt == nil {
		t.Fatal(history, err)
	}
}

func TestEdgeReadsAfterHide(t *testing.T) {
	f := entityDB(t)
	ctx := t.Context()
	s := NewEdgeStore(f.db)
	f.exec(`INSERT INTO entities(key,name,kind,status) VALUES ('one','One','company','active'),('two','Two','company','active')`)
	var post domain.Post
	for i, statement := range []string{"assert", "change"} {
		post = f.post(0, "en")
		post.FetchedAt = time.Date(2024, 1, i+1, 0, 0, 0, 0, time.UTC)
		post.Content = fmt.Sprintf("One owns %d%% of Two.", 10+i)
		claim := domain.ValidatedAssertion{From: "one", To: "two", Type: "owns", Quote: post.Content, Statement: statement, Props: map[string]any{"percent": float64(10 + i)}}
		if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { return WriteEdges(ctx, tx, post, 1, true, []domain.ValidatedAssertion{claim}) }); err != nil {
			t.Fatal(err)
		}
	}
	entity, err := f.s.GetPublic(ctx, "one")
	if err != nil || len(entity.Edges) != 1 || entity.Edges[0].Props["percent"] != 11.0 {
		t.Fatal(entity, err)
	}
	if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE posts SET editorial_review='{"path":""}' WHERE id=$1`, post.ID); err != nil {
			return err
		}
		return reconcilePost(ctx, tx, post, 1, false, nil, true)
	}); err != nil {
		t.Fatal(err)
	}
	edge, err := s.GetPublic(ctx, entity.Edges[0].ID)
	if err != nil || edge.PostCount != 1 || len(edge.Evidence) != 1 || edge.Props["percent"] != 10.0 || edge.Support["percent"] != edge.Evidence[0].AssertionID || edge.ObservedAt.Day() != 1 || edge.LatestAt.Day() != 1 {
		t.Fatal(edge, err)
	}
}
