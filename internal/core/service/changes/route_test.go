package changes

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

type fakeStore struct {
	changes []domain.Change
	err     error

	called bool
	after  int64
	limit  int
}

func (f *fakeStore) ListChanges(_ context.Context, after int64, limit int) ([]domain.Change, error) {
	f.called = true
	f.after = after
	f.limit = limit

	return f.changes, f.err
}

func serve(s Store, target string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	Routes(mux, s, slog.New(slog.DiscardHandler))

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))

	return w
}

func TestListChangesRoute(t *testing.T) {
	t.Run("no after passes 0 and the default limit", func(t *testing.T) {
		s := &fakeStore{}

		w := serve(s, "/changes")
		if w.Code != http.StatusOK {
			t.Fatalf("status %d", w.Code)
		}

		if s.after != 0 || s.limit != 50 {
			t.Errorf("after, limit = %d, %d, want 0, 50", s.after, s.limit)
		}
	})

	t.Run("after is passed on", func(t *testing.T) {
		s := &fakeStore{}

		serve(s, "/changes?after=42&limit=10")

		if s.after != 42 || s.limit != 10 {
			t.Errorf("after, limit = %d, %d, want 42, 10", s.after, s.limit)
		}
	})

	t.Run("limit 500 passes 200", func(t *testing.T) {
		s := &fakeStore{}

		serve(s, "/changes?limit=500")

		if s.limit != 200 {
			t.Errorf("limit = %d, want 200", s.limit)
		}
	})

	for _, target := range []string{"/changes?after=abc", "/changes?after=-1", "/changes?after=1.5", "/changes?after=99999999999999999999"} {
		t.Run("invalid "+target, func(t *testing.T) {
			s := &fakeStore{}

			if w := serve(s, target); w.Code != http.StatusBadRequest {
				t.Errorf("status %d, want 400", w.Code)
			}

			if s.called {
				t.Errorf("store was called on invalid input")
			}
		})
	}

	t.Run("empty page keeps the cursor", func(t *testing.T) {
		w := serve(&fakeStore{}, "/changes?after=7")
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("status %d, type %q", w.Code, w.Header().Get("Content-Type"))
		}

		var got map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("err decode %s: %v", w.Body, err)
		}

		if string(got["changes"]) != "[]" || string(got["cursor"]) != `"7"` {
			t.Errorf("body %s, want changes [] and cursor \"7\"", w.Body)
		}
	})

	t.Run("empty page without after has cursor 0", func(t *testing.T) {
		w := serve(&fakeStore{}, "/changes")

		var got struct {
			Cursor string `json:"cursor"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Cursor != "0" {
			t.Errorf("body %s, %v, want cursor \"0\"", w.Body, err)
		}
	})

	t.Run("page cursor is the last change id", func(t *testing.T) {
		at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
		s := &fakeStore{changes: []domain.Change{
			{ID: "8", Kind: domain.ChangePost, Op: domain.OpCreated, At: at, Data: json.RawMessage(`{"id":"p1"}`)},
			{ID: "11", Kind: domain.ChangeEntity, Op: domain.OpRemoved, At: at, Data: json.RawMessage(`{"id":"e1"}`)},
		}}

		w := serve(s, "/changes?after=7")
		if w.Code != http.StatusOK {
			t.Fatalf("status %d", w.Code)
		}

		var got struct {
			Changes []domain.Change `json:"changes"`
			Cursor  string          `json:"cursor"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("err decode %s: %v", w.Body, err)
		}

		if got.Cursor != "11" {
			t.Errorf("cursor = %q, want 11", got.Cursor)
		}

		if len(got.Changes) != 2 || got.Changes[0].ID != "8" || got.Changes[1].Kind != domain.ChangeEntity || got.Changes[1].Op != domain.OpRemoved {
			t.Errorf("changes = %+v", got.Changes)
		}

		if string(got.Changes[0].Data) != `{"id":"p1"}` || !got.Changes[0].At.Equal(at) {
			t.Errorf("first change data, at = %s, %v", got.Changes[0].Data, got.Changes[0].At)
		}
	})

	t.Run("store error is a 500", func(t *testing.T) {
		if w := serve(&fakeStore{err: errors.New("boom")}, "/changes"); w.Code != http.StatusInternalServerError {
			t.Errorf("status %d, want 500", w.Code)
		}
	})
}
