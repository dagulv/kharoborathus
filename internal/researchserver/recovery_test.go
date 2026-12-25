package researchserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/market"
)

type forbiddenCalls struct{ t *testing.T }

func (f forbiddenCalls) Run(context.Context, []byte) ([]byte, error) {
	f.t.Fatal("duplicate external launch")
	return nil, nil
}
func (f forbiddenCalls) Call(context.Context, string, any) (json.RawMessage, error) {
	f.t.Fatal("unexpected external action")
	return nil, nil
}

func TestInterruptedDraft(t *testing.T) {
	ctx := t.Context()
	db, e := market.Open(ctx, dbtest.Empty(t))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	profiles, e := Profiles([]Profile{{Company: "qbim", Ticker: "QBIM", Instrument: 2592, ISIN: "SE0025667009", Queries: []string{"QBIM"}, Lang: "sv", AllowDraft: true}})
	if e != nil {
		t.Fatal(e)
	}
	q := market.Sessions{DB: db}
	s := Server{Queue: q, Profiles: profiles, Runner: forbiddenCalls{t}, Tools: forbiddenCalls{t}, Limit: 1}
	req := Request{Company: "qbim", Key: "interrupted", Draft: true}
	j, e := s.Submit(ctx, req)
	if e != nil {
		t.Fatal(e)
	}
	// Crash immediately after committing a launch intent. The returning
	// worker cannot distinguish no dispatch from a lost paid response.
	if _, e = db.Exec(ctx, "UPDATE research_sessions SET phase='draft' WHERE id=$1", j.ID); e != nil {
		t.Fatal(e)
	}
	leased, e := q.Claim(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = q.Reserve(ctx, leased, 1); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "UPDATE research_sessions SET lease_until=$1", time.Now().Add(-time.Hour)); e != nil {
		t.Fatal(e)
	}
	if e = s.Next(ctx); e != nil {
		t.Fatal(e)
	}
	replay, e := s.Submit(ctx, req)
	if e != nil || replay.ID != j.ID || replay.State != "blocked" || replay.Reason != "launch_unknown" || !replay.Launched {
		t.Fatal(replay, e)
	}
	if q.Control(ctx, j.ID, "resume") == nil {
		t.Fatal("resume rearmed a launch")
	}
}
