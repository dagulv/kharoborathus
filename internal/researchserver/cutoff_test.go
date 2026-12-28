package researchserver

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/market"
	"github.com/google/uuid"
)

func TestCutoff(t *testing.T) {
	// Already the 26th in Stockholm.
	w := work{j: market.Session{Created: time.Date(2026, 12, 25, 23, 30, 0, 0, time.UTC)}}
	included := func(at time.Time, want bool) {
		t.Helper()
		if got := w.included(at); got != want {
			t.Errorf("cutoff %q: included(%v) = %t, want %t", w.r.Cutoff, at, got, want)
		}
	}
	bounds := func(through string, past bool) {
		t.Helper()
		if got := w.through(); got != through {
			t.Errorf("cutoff %q: through() = %q, want %q", w.r.Cutoff, got, through)
		}
		if got := w.past(); got != past {
			t.Errorf("cutoff %q: past() = %t, want %t", w.r.Cutoff, got, past)
		}
	}

	bounds("2026-12-26", false)
	included(time.Date(2026, 12, 26, 22, 59, 59, 0, time.UTC), true)
	included(time.Date(2026, 12, 26, 23, 0, 0, 0, time.UTC), false)
	included(time.Time{}, false)

	// Summer time, so the day ends an hour earlier in UTC.
	w.r.Cutoff = "2026-10-02"
	bounds("2026-10-02", true)
	included(time.Date(2026, 10, 2, 21, 59, 59, 0, time.UTC), true)
	included(time.Date(2026, 10, 2, 22, 0, 0, 0, time.UTC), false)
	included(time.Time{}, false)

	w.r.Cutoff = "2026-12-25"
	bounds("2026-12-25", true)
	w.r.Cutoff = "2026-12-26"
	bounds("2026-12-26", false)
}

func TestSubmitCutoff(t *testing.T) {
	ctx := t.Context()
	db, e := market.Open(ctx, dbtest.Empty(t))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	profiles, e := Profiles([]Profile{{Company: "qbim", Ticker: "QBIM", Instrument: 2592, ISIN: "SE0025667009", Case: map[string]any{"question": "q"}}})
	if e != nil {
		t.Fatal(e)
	}
	// 00:30 on 2026-12-26 in Stockholm.
	now := time.Date(2026, 12, 25, 23, 30, 0, 0, time.UTC)
	s := Server{Queue: market.Sessions{DB: db}, Profiles: profiles, Cases: true, Now: func() time.Time { return now }}
	const today, tomorrow, yesterday = "2026-12-26", "2026-12-27", "2026-12-25"
	submit := func(key, cutoff string, localCase bool) (market.Session, error) {
		return s.Submit(ctx, Request{Company: "qbim", Key: key, Cutoff: cutoff, LocalCase: localCase})
	}
	invalid := func(key, cutoff string, localCase bool) {
		t.Helper()
		if j, e := submit(key, cutoff, localCase); !errors.Is(e, Invalid) {
			t.Errorf("cutoff %q, case %t: got session %q, error %v, want %v", cutoff, localCase, j.ID, e, Invalid)
		}
	}

	invalid("malformed", "2026-13-01", false)
	invalid("future", tomorrow, false)
	invalid("past-case", yesterday, true)
	if _, e = submit("past", yesterday, false); e != nil {
		t.Error("past cutoff without a case:", e)
	}

	r := Request{Company: "qbim", Key: "k", Discover: true, Draft: true, LocalCase: true}
	before := struct {
		Company   string `json:"company"`
		Key       string `json:"idempotencyKey"`
		Discover  bool   `json:"discover,omitempty"`
		Draft     bool   `json:"draft,omitempty"`
		LocalCase bool   `json:"localCase,omitempty"`
	}{"qbim", "k", true, true, true}
	if domain.CaseHash(r) != domain.CaseHash(before) {
		t.Error("request without a cutoff changed its hash")
	}

	j, e := submit("replayed", today, true)
	if e != nil {
		t.Fatal(e)
	}
	var stored map[string]any
	if e = json.Unmarshal(j.Request, &stored); e != nil || stored["cutoff"] != today {
		t.Error("stored request:", string(j.Request), e)
	}
	// A malformed day is rejected before the key lookup can report a conflict.
	invalid("replayed", "2026-13-01", true)

	if _, e = db.Exec(ctx, "UPDATE research_sessions SET created_at=$2 WHERE id=$1", j.ID, now); e != nil {
		t.Fatal(e)
	}
	now = now.Add(24 * time.Hour)
	replay, e := submit("replayed", today, true)
	if e != nil || replay.ID != j.ID {
		t.Error("next-day replay:", replay.ID, e)
	}
	invalid("fresh", today, true)

	s.Now = nil
	invalid("far-future", "9999-01-01", false)
	if _, e = submit("long-ago", "2000-01-01", false); e != nil {
		t.Error("past cutoff on the default clock:", e)
	}
}

func TestSnapshotCutoff(t *testing.T) {
	at := func(month time.Month) time.Time { return time.Date(2026, month, 1, 12, 0, 0, 0, time.UTC) }
	// The extra field is lost if a retained item is re-encoded through its domain type.
	item := func(id, field string, v any) args { return args{"id": id, field: v, "extra": id} }
	posts := []args{
		item("early", "postedAt", "2026-10-01T12:00:00Z"),
		item("late", "postedAt", "2026-10-03T12:00:00Z"),
		item("undated", "postedAt", nil),
	}
	events := []args{
		item("early", "latestAt", "2026-10-01T12:00:00Z"),
		item("late", "latestAt", "2026-10-03T12:00:00Z"),
	}
	evidence := func(months ...time.Month) domain.EvidenceList {
		var out domain.EvidenceList
		for _, m := range months {
			out = append(out, domain.EdgeEvidence{Quote: m.String(), At: at(m)})
		}
		return out
	}
	edge := func(id string, months ...time.Month) *domain.PublicEdge {
		return &domain.PublicEdge{EdgeSummary: domain.EdgeSummary{ID: id, Type: "owns", Evidence: evidence(months...)}}
	}
	private := func(current *domain.PublicEdge, months ...time.Month) domain.AdminEdge {
		out := domain.AdminEdge{Current: current}
		for _, e := range evidence(months...) {
			out.History = append(out.History, domain.AssertionHistory{EdgeEvidence: e, Type: "owns"})
		}
		return out
	}
	public := map[string]*domain.PublicEdge{
		"mixed": edge("mixed", time.September, time.November),
		"late":  edge("late", time.November),
	}
	hidden := map[string]domain.AdminEdge{
		"proposed": private(nil, time.September, time.November),
		"retired":  private(edge("retired", time.September, time.November), time.September, time.November),
		"unseen":   private(nil, time.November),
	}
	tools := stubTools{
		"get_entity": func(args) (any, error) {
			return domain.PublicEntity{VerifiedIssuers: []domain.RegistryIssuer{{Instrument: 1, Ticker: "T", ISIN: "SE0000000001"}}}, nil
		},
		"search_posts":  func(args) (any, error) { return posts, nil },
		"search_events": func(args) (any, error) { return events, nil },
		"get_edge": func(a args) (any, error) {
			id, _ := a["id"].(string)
			if e, ok := public[id]; ok {
				return e, nil
			}
			return nil, errors.New("not public")
		},
		"get_private_edge": func(a args) (any, error) {
			id, _ := a["id"].(string)
			return hidden[id], nil
		},
	}
	start := func(cutoff string, tools stubTools) *work {
		w := seriesWork(t, tools)
		w.j.Phase = "snapshot"
		w.r.Cutoff = cutoff
		for _, id := range []string{"mixed", "late", "proposed", "retired", "unseen"} {
			w.x.Decisions = append(w.x.Decisions, domain.Decision{ID: id, Edge: id, Outcome: "verified"})
		}
		return w
	}
	snapshot := func(cutoff string) *work {
		t.Helper()
		w := start(cutoff, tools)
		if e := w.snapshot(); e != nil {
			t.Fatal(e)
		}
		return w
	}
	decode := func(w *work, key string, to any) {
		t.Helper()
		if e := json.Unmarshal(w.x.Evidence[key], to); e != nil {
			t.Fatalf("evidence %s = %s: %v", key, w.x.Evidence[key], e)
		}
	}
	months := func(list domain.EvidenceList) []time.Month {
		var out []time.Month
		for _, e := range list {
			out = append(out, e.At.Month())
		}
		return out
	}

	w := snapshot("2026-10-02")
	for key, want := range map[string]args{"search_posts": posts[0], "search_events": events[0]} {
		var got []args
		decode(w, key, &got)
		if !reflect.DeepEqual(got, []args{want}) {
			t.Errorf("%s = %v, want only %v", key, got, want)
		}
	}
	early := []time.Month{time.September}
	var shown domain.PublicEdge
	decode(w, "edge-mixed", &shown)
	if shown.ID != "mixed" || shown.Type != "owns" || !slices.Equal(months(shown.Evidence), early) {
		t.Errorf("edge-mixed = %s, want the September source only", w.x.Evidence["edge-mixed"])
	}
	for _, id := range []string{"proposed", "retired"} {
		var got domain.AdminEdge
		decode(w, "private-"+id, &got)
		var history []time.Month
		for _, h := range got.History {
			history = append(history, h.At.Month())
		}
		if !slices.Equal(history, early) {
			t.Errorf("private-%s history = %v, want %v", id, history, early)
		}
		if id == "proposed" && got.Current != nil {
			t.Errorf("private-%s gained a current edge", id)
		}
		if id == "retired" && (got.Current == nil || !slices.Equal(months(got.Current.Evidence), early)) {
			t.Errorf("private-%s = %s, want current evidence from September only", id, w.x.Evidence["private-"+id])
		}
	}
	for _, key := range []string{"edge-late", "private-late", "private-unseen", "edge-unseen"} {
		if b := w.x.Evidence[key]; b != nil {
			t.Errorf("%s saved with no source by the cutoff: %s", key, b)
		}
	}
	for _, g := range []string{"posts_after_cutoff", "posts_undated", "events_after_cutoff", "relation_after_cutoff", "provider_history_unavailable"} {
		if !slices.Contains(w.x.Gaps, g) {
			t.Errorf("missing gap %s in %v", g, w.x.Gaps)
		}
	}

	w = snapshot("2026-08-01")
	for _, key := range []string{"search_posts", "search_events"} {
		if got := string(w.x.Evidence[key]); got != "[]" {
			t.Errorf("%s with nothing by the cutoff = %s, want []", key, got)
		}
	}

	// The second is the creation day, so it is not in the past.
	for _, cutoff := range []string{"", "2026-12-25"} {
		if w = snapshot(cutoff); slices.Contains(w.x.Gaps, "provider_history_unavailable") {
			t.Errorf("cutoff %q: gaps = %v", cutoff, w.x.Gaps)
		}
	}

	for _, op := range []string{"search_posts", "search_events"} {
		broken := stubTools{}
		for k, f := range tools {
			broken[k] = f
		}
		broken[op] = func(args) (any, error) { return args{"postedAt": "2026-10-03T12:00:00Z"}, nil }
		if e := start("2026-10-02", broken).snapshot(); e == nil {
			t.Errorf("%s returned no list, want an error", op)
		}
	}
}

func TestManifestCutoff(t *testing.T) {
	ctx := t.Context()
	db, e := market.Open(ctx, dbtest.Empty(t))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	for cutoff, want := range map[string]string{
		"2026-10-02": "2026-10-02",
		// Already the 26th in Stockholm.
		"": "2026-12-26",
	} {
		w := work{
			Server: &Server{Queue: market.Sessions{DB: db}},
			ctx:    ctx,
			j:      market.Session{ID: uuid.NewString(), Created: time.Date(2026, 12, 25, 23, 30, 0, 0, time.UTC)},
			r:      Request{Cutoff: cutoff},
		}
		if e = w.upload(); e != nil {
			t.Fatal(e)
		}
		if len(w.stage) != 1 || w.stage[0].Kind != "manifest" {
			t.Fatal("staged artifacts:", w.stage)
		}
		var m struct{ Cutoff string }
		if e = json.Unmarshal(w.stage[0].Bytes, &m); e != nil {
			t.Fatal(e)
		}
		if m.Cutoff != want {
			t.Errorf("request cutoff %q: manifest cutoff = %q, want %q", cutoff, m.Cutoff, want)
		}
	}
}
