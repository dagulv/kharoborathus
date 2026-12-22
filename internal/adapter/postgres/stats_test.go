package postgres

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

func TestStats(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()

	domainID, live := seedSource(t, db, "https://a.example", "https://a.example/feed")
	_, deleted := seedSource(t, db, "https://a.example", "https://a.example/old")

	if _, err := db.Exec(ctx, `UPDATE sources SET enabled = true, status = 'flagged' WHERE id = $1`, live); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(ctx, `UPDATE sources SET deleted_at = now() WHERE id = $1`, deleted); err != nil {
		t.Fatal(err)
	}

	post := seedPost(t, db, live, domainID, "https://a.example/1", "en", "One", nil, "0", "0")
	seedPost(t, db, live, domainID, "https://a.example/2", "en", "Two", nil, "2 days", "2 days")

	if _, err := db.Exec(ctx, `
		INSERT INTO discovery_posts (url, from_post_id, status) VALUES ('https://b.example/1', $1, 'pending'), ('https://b.example/2', $1, 'accepted');
		`, post); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(ctx, `
		INSERT INTO discovery_search_queries (normalized_entity, action, query, searched_at, result)
		VALUES ('e', 'a', 'q1', now(), '{}'), ('e', 'a', 'q2', now(), NULL), ('e', 'a', 'q3', now() - interval '2 days', '{}')
		`); err != nil {
		t.Fatal(err)
	}

	s := NewStatsStore(db)

	got, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if got.Sources != 1 || got.EnabledSources != 1 || got.FlaggedSources != 1 || got.Posts != 2 || got.PostsToday != 1 || got.SearchesToday != 1 {
		t.Errorf("got %+v", got)
	}

	if !maps.Equal(got.Links, map[string]int{"pending": 1, "accepted": 1}) {
		t.Errorf("links %v", got.Links)
	}
}

func TestProviderReservations(t *testing.T) {
	ctx := context.Background()
	db := dbtest.New(t)
	s := NewStatsStore(db)
	if err := s.SetLimits(ctx, "jev", new(4), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reserve(ctx, "jev", 123); err == nil {
		t.Fatal("paused provider allowed")
	}
	if err := s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reserve(ctx, "brave", 5000); err == nil {
		t.Fatal("zero limit allowed")
	}
	ch := make(chan error, 20)
	for range 20 {
		go func() { _, err := s.reserve(ctx, "jev", 123); ch <- err }()
	}
	used := 0
	for range 20 {
		if <-ch == nil {
			used++
		}
	}
	if used != 4 {
		t.Fatal("allowed", used)
	}
	st, err := s.Stats(ctx)
	if err != nil || len(st.Providers) != 3 || st.Providers[2].EstimatedMicros != 492 {
		t.Fatal(st, err)
	}
	if _, err = db.Exec(ctx, `UPDATE provider_usage SET day=day-1`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.reserve(ctx, "jev", 123); err != nil {
		t.Fatal(err)
	}
}

func TestDollarBudgetAndUsage(t *testing.T) {
	ctx := context.Background()
	s := NewStatsStore(dbtest.New(t))
	if err := s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reserve(ctx, "jev", 999999); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reserve(ctx, "jev", 2); err == nil {
		t.Fatal("over budget")
	}
	if _, err := s.reserve(ctx, "jev", 1); err != nil {
		t.Fatal(err)
	}
	if got := charge("jev", []byte(`{"usage":{"input_tokens":1000}}`)); got != 42 {
		t.Fatal(got)
	}
	if got := charge("deepseek", []byte(`{"usage":{"input_tokens":1000,"output_tokens":100}}`)); got != 420 {
		t.Fatal(got)
	}
	if charge("deepseek", []byte(`{"usage":{"input_tokens":1}}`)) != 0 {
		t.Fatal("incomplete usage")
	}
}

func TestProviderTransport(t *testing.T) {
	ctx := context.Background()
	s := NewStatsStore(dbtest.New(t))
	if err := s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLimits(ctx, "deepseek", new(1), nil); err != nil {
		t.Fatal(err)
	}
	const response = `{"usage":{"input_tokens":1000,"output_tokens":100}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, response) }))
	defer srv.Close()
	client := &http.Client{Transport: s.Transport("deepseek")}
	res, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || string(body) != response {
		t.Fatal("SDK response changed", err)
	}
	if _, err = client.Get(srv.URL); !errors.Is(err, port.ErrUnavailable) {
		t.Fatal(err)
	}
	st, err := s.Stats(ctx)
	if err != nil || st.Providers[1].EstimatedMicros != 420 || st.Providers[1].Used != 1 {
		t.Fatal(st, err)
	}
}

func TestLiveBudgetChange(t *testing.T) {
	ctx := t.Context()
	s := NewStatsStore(dbtest.New(t))
	if err := s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	hold := reservationMicros("deepseek")
	for _, tc := range []struct {
		budget int
		allow  bool
	}{
		{320000, true}, {639999, false}, {0, false}, {640000, true}, {640000, false},
	} {
		if err := s.SetLimits(ctx, "deepseek", nil, &tc.budget); err != nil {
			t.Fatal(err)
		}
		_, err := s.reserve(ctx, "deepseek", hold)
		if tc.allow && err != nil || !tc.allow && !errors.Is(err, port.ErrUnavailable) {
			t.Fatalf("%v: %v", tc, err)
		}
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p := st.Providers[1]
	if p.Name != "deepseek" || p.Used != 2 || p.Limit != 400 || p.EstimatedMicros != 640000 || p.BudgetMicros != 640000 || p.ReservationMicros != hold {
		t.Fatal(p)
	}
}

func TestReviewAllowance(t *testing.T) {
	db := dbtest.New(t)
	ctx := t.Context()
	s := NewStatsStore(db)
	if err := s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLimits(ctx, "jev", new(1), new(300)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reserve(ctx, "jev", 100); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reserveWithAllowance(ctx, "jev", 201, 1); !errors.Is(err, port.ErrUnavailable) {
		t.Fatal("money cap", err)
	}
	if _, err := s.reserveWithAllowance(ctx, "jev", 100, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reserveWithAllowance(ctx, "jev", 100, 1); !errors.Is(err, port.ErrUnavailable) {
		t.Fatal("extra calls exceeded", err)
	}
	if _, err := s.reserve(ctx, "jev", 100); !errors.Is(err, port.ErrUnavailable) {
		t.Fatal("normal traffic", err)
	}
}
