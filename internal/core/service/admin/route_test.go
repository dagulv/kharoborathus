package admin

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/service/auth"
	"github.com/dagulv/kharoborathus/internal/core/service/source"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

func newMux(t *testing.T) (*http.ServeMux, *database.Database) {
	return newMuxOn(t, dbtest.New(t))
}

func newMuxOn(t *testing.T, db *database.Database) (*http.ServeMux, *database.Database) {
	t.Helper()

	stats := postgres.NewStatsStore(db)
	sources := postgres.NewSourceStore(db)
	posts := postgres.NewPostStore(db)
	tags := postgres.NewTagStore(db)
	logs := postgres.NewLogStore(db)
	traces := postgres.NewTraceStore(db)
	categories := postgres.NewCategoryStore(db)
	entities := postgres.NewEntityStore(db)
	edges := postgres.NewEdgeStore(db)

	raw := postgres.NewRawPostStore(db)
	svc := source.Service{RawPostStore: &raw, Calls: slog.New(slog.DiscardHandler)}

	mux := http.NewServeMux()
	Routes(mux, svc.Resync, Stores{Stats: &stats, Sources: &sources, Posts: &posts, Tags: &tags, Logs: &logs, Traces: &traces, Categories: &categories, Entities: &entities, Edges: &edges}, slog.New(slog.DiscardHandler))

	return mux, db
}

func do(mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	return rec
}

func TestEdgeDetail(t *testing.T) {
	mux, _ := newMux(t)
	protected := auth.RequireSession(nil, slog.Default(), mux)
	if got := do(protected, "GET", "/admin/edges/invalid", "").Code; got != http.StatusUnauthorized {
		t.Fatal(got)
	}
	for id, want := range map[string]int{"invalid": 400, "00000000-0000-0000-0000-000000000000": 404} {
		if got := do(mux, "GET", "/admin/edges/"+id, "").Code; got != want {
			t.Fatal(id, got)
		}
	}
}
