package changes

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/query"
)

type Store interface {
	ListChanges(ctx context.Context, after int64, limit int) ([]domain.Change, error)
}

// The public API.
func Routes(mux *http.ServeMux, s Store, l *slog.Logger) {
	mux.HandleFunc("GET /changes", listChanges(s, l))
}

type page struct {
	Changes []domain.Change `json:"changes"`
	Cursor  string          `json:"cursor"`
}

func listChanges(s Store, l *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		var after int64
		if raw := q.Get("after"); raw != "" {
			var err error

			after, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || after < 0 {
				http.Error(w, "invalid after cursor", http.StatusBadRequest)
				return
			}
		}

		limit := query.Filter{Limit: q.Get("limit")}.GetLimit()

		changes, err := s.ListChanges(r.Context(), after, limit)
		if err != nil {
			l.Error("list changes", "err", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}

		if changes == nil {
			changes = []domain.Change{}
		}

		cursor := strconv.FormatInt(after, 10)
		if len(changes) > 0 {
			cursor = changes[len(changes)-1].ID
		}

		writeJSON(w, l, page{Changes: changes, Cursor: cursor})
	}
}

func writeJSON(w http.ResponseWriter, l *slog.Logger, v any) {
	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(v); err != nil {
		l.Error("write response", "err", err)
	}
}
