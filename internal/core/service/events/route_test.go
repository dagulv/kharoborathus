package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

type fakeStore struct {
	events []domain.Event
	detail domain.EventDetail
	filter domain.EventFilter
	id     string
	err    error
}

func (f *fakeStore) ListPublic(_ context.Context, filter domain.EventFilter) ([]domain.Event, error) {
	f.filter = filter

	return f.events, f.err
}

func (f *fakeStore) GetPublic(_ context.Context, id string) (domain.EventDetail, error) {
	f.id = id

	return f.detail, f.err
}

func serve(s Store, target string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	Routes(mux, s, slog.New(slog.DiscardHandler))

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))

	return w
}

var (
	at        = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	sentiment = 0.2
	volvoAcq  = domain.Event{
		ID: "e1", EntityID: "en1", Entity: "volvo_cars", Action: "acquisition",
		StartedAt: at, EarliestAt: at, LatestAt: at,
		PostCount: 2, DuplicateCount: 1, SourceCount: 3, TrustedSourceCount: 2,
		FirstReport: domain.EventReport{URL: "https://e.example/a", SourceID: "s1", DomainURL: "https://e.example", FetchedAt: at, Duplicate: true},
		Sentiment:   &sentiment,
	}
)

func keys(t *testing.T, m map[string]any, want ...string) {
	t.Helper()

	got := slices.Sorted(maps.Keys(m))
	if slices.Sort(want); !slices.Equal(got, want) {
		t.Errorf("keys %v, want %v", got, want)
	}
}

var eventKeys = []string{"id", "entityId", "entity", "action", "startedAt", "earliestAt", "latestAt", "postCount", "duplicateCount", "sourceCount", "trustedSourceCount", "firstReport", "sentiment"}

func TestEventsRoute(t *testing.T) {
	s := &fakeStore{events: []domain.Event{volvoAcq}}

	w := serve(s, "/events?entity=volvo_cars&action=acquisition&limit=10&after=e0")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, type %q", w.Code, w.Header().Get("Content-Type"))
	}

	var list []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list) != 1 {
		t.Fatalf("body %s, %v", w.Body, err)
	}

	keys(t, list[0], eventKeys...)
	keys(t, list[0]["firstReport"].(map[string]any), "url", "sourceId", "domainUrl", "fetchedAt", "duplicate")

	if list[0]["id"] != "e1" || list[0]["postCount"] != float64(2) || list[0]["sentiment"] != 0.2 {
		t.Errorf("body %s", w.Body)
	}

	if f := s.filter; f.Entity != "volvo_cars" || f.Action != "acquisition" || f.Limit != "10" || f.After != "e0" {
		t.Errorf("filter %+v", f)
	}

	s.detail = domain.EventDetail{
		Event:      volvoAcq,
		Posts:      []domain.Post{{ID: "p1"}},
		Duplicates: []domain.EventDuplicate{{ID: "r1", PostID: "p1"}},
	}

	w = serve(s, "/events/e1")

	var one map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &one); err != nil || w.Code != http.StatusOK || s.id != "e1" {
		t.Fatalf("status %d, body %s, id %q, %v", w.Code, w.Body, s.id, err)
	}

	keys(t, one, append(slices.Clone(eventKeys), "posts", "duplicates")...)
	keys(t, one["duplicates"].([]any)[0].(map[string]any), "id", "postId", "url", "sourceId", "domainUrl", "fetchedAt", "source")

	if _, ok := one["posts"].([]any)[0].(map[string]any)["content"]; ok {
		t.Errorf("post has content: %s", w.Body)
	}
}

func TestEventsRouteEmpty(t *testing.T) {
	w := serve(&fakeStore{}, "/events")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("status %d, body %q", w.Code, w.Body)
	}
}

func TestEventsRouteNotFound(t *testing.T) {
	if w := serve(&fakeStore{err: fmt.Errorf("get: %w", pgx.ErrNoRows)}, "/events/nope"); w.Code != http.StatusNotFound {
		t.Errorf("status %d", w.Code)
	}
}

func TestEventsRouteBadFilter(t *testing.T) {
	w := serve(&fakeStore{err: fmt.Errorf("after: %w", domain.ErrInvalidFilter)}, "/events?after=abc")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid filter") {
		t.Errorf("status %d, body %q", w.Code, w.Body)
	}
}

func TestEventsRouteError(t *testing.T) {
	for _, target := range []string{"/events", "/events/e1"} {
		w := serve(&fakeStore{err: errors.New("boom")}, target)
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "boom") {
			t.Errorf("%s: status %d, body %q", target, w.Code, w.Body)
		}
	}
}
