package casework

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/port"
)

type fakeLive struct{ queries []string }

func (f *fakeLive) Search(ctx context.Context, l *slog.Logger, q discovery.Query) ([]discovery.SearchResult, error) {
	f.queries = append(f.queries, q.Q)
	return []discovery.SearchResult{{URL: "https://other.example/denial"}}, nil
}
func (f *fakeLive) Noul(context.Context, *slog.Logger, any, map[string]port.NoulQuestion) (map[string]float64, error) {
	return map[string]float64{"result": 1}, nil
}
func TestLiveLoop(t *testing.T) {
	s := local(t)
	ctx := t.Context()
	req, _ := Parse(north(t), s.Now())
	req.Mode = "live"
	req.MaxQueries = 5
	req.Countercase = "private material"
	if _, e := s.Enqueue(ctx, "live", req); e == nil {
		t.Fatal("ungated")
	}
	db := s.Store.DB
	if _, e := db.Exec(ctx, "UPDATE sources SET enabled=true;UPDATE ingestion_control SET paused=false;UPDATE provider_limits SET daily_limit=99,budget_micros=1000000"); e != nil {
		t.Fatal(e)
	}
	f := new(fakeLive)
	st := discovery.NewStore(db)
	now := time.Now()
	s.Now = func() time.Time { return now }
	s.Live = discovery.CaseSearch{Store: &st, Now: s.Now, Brave: f, Classifier: f}
	id, e := s.Enqueue(ctx, "live", req)
	if e != nil {
		t.Fatal(e)
	}
	for range 60 {
		ok, e := s.Next(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if !ok {
			now = now.Add(30 * time.Second)
		}
		r, e := s.Read(ctx, id)
		if e != nil {
			t.Fatal(e)
		}
		if r.Status == "finished" {
			if r.StopReason != "no_progress" || len(f.queries) != 4 || r.FilterCalls != 4 || r.Attempts != 4 || r.Round != 3 || r.Pending != 1 || strings.Contains(strings.Join(f.queries, " "), "private") {
				t.Fatal(r, f.queries)
			}
			return
		}
	}
	t.Fatal("no stop", f.queries)
}

func TestLiveStops(t *testing.T) {
	s := local(t)
	ctx := t.Context()
	req, _ := Parse(north(t), s.Now())
	req.Mode = "live"
	req.MaxQueries = 1
	f := new(fakeLive)
	st := discovery.NewStore(s.Store.DB)
	s.Live = discovery.CaseSearch{Store: &st, Now: s.Now, Brave: f, Classifier: f}
	for _, reason := range []string{"blocked", "disabled"} {
		id, e := s.Enqueue(ctx, reason, req)
		if e != nil {
			t.Fatal(e)
		}
		if reason == "disabled" {
			s.Live = nil
		}
		for range 4 {
			if _, e = s.Next(ctx); e != nil {
				t.Fatal(e)
			}
		}
		got, e := s.Read(ctx, id)
		if e != nil || got.StopReason != reason || len(f.queries) > 0 || got.Result == nil {
			t.Fatal(e, got)
		}
	}
}
func TestLiveCancelBeforeDispatch(t *testing.T) {
	s := local(t)
	ctx := t.Context()
	r, _ := Parse(north(t), s.Now())
	r.Mode = "live"
	r.MaxQueries = 1
	if _, e := s.Store.DB.Exec(ctx, "UPDATE sources SET enabled=true;UPDATE ingestion_control SET paused=false;UPDATE provider_limits SET daily_limit=99,budget_micros=1000000"); e != nil {
		t.Fatal(e)
	}
	f := new(fakeLive)
	st := discovery.NewStore(s.Store.DB)
	s.Live = discovery.CaseSearch{Store: &st, Now: s.Now, Brave: f, Classifier: f}
	id, e := s.Enqueue(ctx, "cancel", r)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Next(ctx); e != nil {
		t.Fatal(e)
	}
	claim, e := s.Store.Claim(ctx, s.Now())
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Store.Cancel(ctx, id); e != nil {
		t.Fatal(e)
	}
	if e = s.research(ctx, claim); e == nil || len(f.queries) > 0 {
		t.Fatal(e, f.queries)
	}
}
