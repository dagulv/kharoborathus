package market

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/jackc/pgx/v5"
)

func TestSessionFencing(t *testing.T) {
	ctx := t.Context()
	db, e := Open(ctx, dbtest.Empty(t))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	q := Sessions{db}
	v := map[string]any{}
	ids := make(chan string, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			s, e := q.Submit(ctx, "k", "hash", "profile", v, v)
			if e != nil {
				t.Error(e)
			}
			ids <- s.ID
		})
	}
	wg.Wait()
	close(ids)
	id := <-ids
	for other := range ids {
		if other != id {
			t.Fatal("duplicate session")
		}
	}
	if _, e = q.Submit(ctx, "k", "different", "profile", v, v); !errors.Is(e, Conflict) {
		t.Fatal(e)
	}
	j, e := q.Claim(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = q.Claim(ctx); !errors.Is(e, pgx.ErrNoRows) {
		t.Fatal(e)
	}
	if e = q.Reserve(ctx, j, 1); e != nil {
		t.Fatal(e)
	}
	if e = ReserveLaunch(ctx, db, 1); !errors.Is(e, ErrIdle) {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "UPDATE research_sessions SET lease_until=now()-interval '1 second'"); e != nil {
		t.Fatal(e)
	}
	next, e := q.Claim(ctx)
	if e != nil || !next.Launched {
		t.Fatal(next, e)
	}
	if q.Reserve(ctx, next, 2) == nil || q.Renew(ctx, j) == nil || q.Save(ctx, j, v, 0, nil, "") == nil {
		t.Fatal("stale worker or duplicate reservation")
	}
	next.State = "blocked"
	next.Reason = "launch_unknown"
	if e = q.Save(ctx, next, v, time.Duration(0), nil, ""); e != nil {
		t.Fatal(e)
	}
	if q.Control(ctx, id, "resume") == nil {
		t.Fatal("uncertain launch resumed")
	}
	for range 2 {
		if e = q.Control(ctx, id, "cancel"); e != nil {
			t.Fatal(e)
		}
	}
	s, e := q.Get(ctx, id)
	if e != nil || s.State != "cancelled" {
		t.Fatal(s, e)
	}
	_, e = q.Submit(ctx, "b", "h", "p", v, v)
	if e != nil {
		t.Fatal(e)
	}
	j, e = q.Claim(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = q.Control(ctx, j.ID, "cancel"); e != nil {
		t.Fatal(e)
	}
	j.State = "succeeded"
	j.Manifest = "manifest"
	if e = q.Save(ctx, j, v, 0, nil, ""); e != nil {
		t.Fatal(e)
	}
	s, e = q.Get(ctx, j.ID)
	if e != nil || s.State != "cancelled" || s.Manifest != "" {
		t.Fatal(s, e)
	}
}
