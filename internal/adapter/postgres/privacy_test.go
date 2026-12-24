package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

func TestPrivateGraph(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()
	f.exec("INSERT INTO entities(key,name,kind,status) VALUES('private_person','Private Person','person','active')",
		"INSERT INTO post_entities(post_id,entity) SELECT id,'private_person' FROM posts",
		"INSERT INTO events(entity,action,started_at) VALUES('private_person','batteries',now())",
		"INSERT INTO event_posts(event_id,post_id) SELECT events.id,posts.id FROM events CROSS JOIN posts",
		"INSERT INTO changes(kind,op,ref) SELECT 'entity','created',id FROM entities WHERE kind='person' UNION ALL SELECT 'event','created',id FROM events")
	if n := f.clock(); n != 0 {
		t.Errorf("private positions: %d", n)
	}
	es := NewEntityStore(f.db)
	if keys, err := es.PromptKeys(ctx); err != nil || slices.Contains(keys, "private_person") {
		t.Errorf("prompt %v %v", keys, err)
	}
	if _, err := es.GetPublic(ctx, "private_person"); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("public person: %v", err)
	}
	ev := NewEventStore(f.db)
	if rows, err := ev.ListPublic(ctx, domain.EventFilter{}); err != nil || len(rows) > 0 {
		t.Errorf("events: %v %v", rows, err)
	}
	ps := NewPostStore(f.db)
	if p, err := ps.GetPost(ctx, f.postID); err != nil || slices.Contains(p.Entities, "private_person") || len(p.Events) > 0 {
		t.Errorf("post: %+v %v", p, err)
	}
	cs := NewChangeStore(f.db)
	if _, err := cs.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := cs.Reconcile(ctx); err != nil || n != 0 {
		t.Fatalf("second reconcile %d %v", n, err)
	}
	changes, err := cs.ListChanges(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range changes {
		if strings.Contains(string(c.Data), "private_person") || strings.HasPrefix(c.Kind, "event") {
			t.Errorf("leak: %s", c.Data)
		}
	}
	focus := true
	company := "company"
	for _, patch := range []domain.EntityPatch{{Focus: &focus}, {Kind: &company}} {
		if _, err := es.PatchEntity(ctx, "private_person", patch); err == nil {
			t.Error("allowed private patch")
		}
	}
	if err := es.MergeEntities(ctx, "private_person", "volvo_cars"); err == nil {
		t.Error("allowed merge")
	}
}

func TestGraphReconciliation(t *testing.T) {
	f := changeDB(t)
	ctx := context.Background()
	cs := NewChangeStore(f.db)
	if _, err := cs.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	f.exec("INSERT INTO edges(from_entity,to_entity,type,relation_key,observed_at) VALUES ('volvo_cars','northvolt','owns','a',now())",
		"INSERT INTO edge_assertions(edge_id,from_id,to_id,type,post_id,post_revision,body_digest,source_id,trusted,quote,statement,published_at,recorded_at) SELECT g.id,f.id,t.id,g.type,p.id,1,'body',p.source_id,true,'quote','assert',now(),now() FROM edges g JOIN entities f ON f.key=g.from_entity JOIN entities t ON t.key=g.to_entity CROSS JOIN posts p WHERE p.url='https://c.example/a'")
	for _, step := range []struct {
		sql string
		n   int
	}{{"", 2}, {"", 0}, {"UPDATE posts SET editorial_review='{\"path\":\"\"}'", 2}, {"", 0}, {"UPDATE posts SET editorial_review=NULL", 2}} {
		if step.sql != "" {
			f.exec(step.sql)
		}
		before := f.clock()
		n, err := cs.Reconcile(ctx)
		if err != nil || n != step.n {
			t.Fatalf("step %q got %d expected %d err %v", step.sql, n, step.n, err)
		}
		rows, err := cs.ListChanges(ctx, before, 10)
		if err != nil || len(rows) != n {
			t.Fatal(rows, err)
		}
		for _, c := range rows {
			if c.Op == "removed" && strings.Contains(string(c.Data), "quote") {
				t.Fatal("withdrawal leaked quote")
			}
		}
	}
}
