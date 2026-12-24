package casework

import (
	"errors"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/lib/database"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

func local(t *testing.T) *Service {
	return localOn(t, dbtest.New(t))
}
func localOn(t *testing.T, db *database.Database) *Service {
	ctx := t.Context()
	_, err := db.Exec(ctx, `INSERT INTO entities(key,name,kind,status) VALUES('north_mill','North Mill','company','active');
 WITH d AS (INSERT INTO domains(base_url) VALUES('https://x.example') RETURNING id),
 s AS (INSERT INTO sources(domain_id,adapter,url) SELECT id,'rss','https://x.example/rss' FROM d RETURNING id,domain_id),
 p AS (INSERT INTO posts(source_id,domain_id,url,lang,title,short_content,content) SELECT id,domain_id,'https://x.example/p','en','t','','North Mill won a customer contract.' FROM s RETURNING id)
 INSERT INTO post_entities(post_id,entity) SELECT id,'north_mill' FROM p`)
	if err != nil {
		t.Fatal(err)
	}
	return &Service{Store: postgres.CaseStore{DB: db}, Now: time.Now}
}
func TestLocalRun(t *testing.T) {
	s := local(t)
	ctx := t.Context()
	req, _ := Parse(north(t), s.Now())
	id, e := s.Enqueue(ctx, "unique", req)
	if e != nil {
		t.Fatal(e)
	}
	if next, e := s.Enqueue(ctx, "unique", req); e != nil || id != next {
		t.Fatal(e, next)
	}
	req.Driver = "new"
	if _, e = s.Enqueue(ctx, "unique", req); !errors.Is(e, postgres.ErrCaseConflict) {
		t.Fatal(e)
	}
	if ok, e := s.Next(ctx); !ok || e != nil {
		t.Fatal(ok, e)
	}
	run, e := s.Read(ctx, id)
	if e != nil || run.Status != "finished" || run.Result == nil || len(run.Result.Evidence) == 0 {
		t.Fatal(e, run)
	}
	if _, e = s.Store.DB.Exec(ctx, "UPDATE posts SET editorial_review='{}'"); e != nil {
		t.Fatal(e)
	}
	run, e = s.Read(ctx, id)
	if e != nil || run.Result != nil || run.Status != "redacted" {
		t.Fatal(e, run)
	}
}
func TestFence(t *testing.T) {
	s := local(t)
	ctx := t.Context()
	req, _ := Parse(north(t), s.Now())
	id, e := s.Enqueue(ctx, "repeat", req)
	if e != nil {
		t.Fatal(e)
	}
	r, e := s.Store.Claim(ctx, s.Now())
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Store.Claim(ctx, s.Now().Add(time.Minute*3)); e != nil {
		t.Fatal(e)
	}
	if e = s.collectRound(ctx, &r); !errors.Is(e, postgres.ErrCaseLease) {
		t.Fatal(e)
	}
	for range 2 {
		if e = s.Store.Cancel(ctx, id); e != nil {
			t.Fatal(e)
		}
	}
	got, e := s.Read(ctx, id)
	if e != nil || got.Status != "cancelled" || got.Result != nil {
		t.Fatal(got, e)
	}
}
func TestLocalNoStaleCoverage(t *testing.T) {
	s := local(t)
	ctx := t.Context()
	req, _ := Parse(north(t), s.Now())
	id, err := s.Enqueue(ctx, "stale", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Next(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Store.DB.Exec(ctx, "UPDATE sources SET enabled=true"); err != nil {
		t.Fatal(err)
	}
	run, err := s.Read(ctx, id)
	if err != nil || run.Status != "redacted" {
		t.Fatal(run, err)
	}
}
