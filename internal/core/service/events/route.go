package events

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/query"
	"github.com/jackc/pgx/v5"
)

type Store interface {
	ListPublic(ctx context.Context, f domain.EventFilter) ([]domain.Event, error)
	GetPublic(ctx context.Context, id string) (domain.EventDetail, error)
}

func Routes(mux *http.ServeMux, s Store, l *slog.Logger) {
	mux.HandleFunc("GET /events", listEvents(s, l))
	mux.HandleFunc("GET /events/{id}", getEvent(s, l))
}

func listEvents(s Store, l *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		events, err := s.ListPublic(r.Context(), domain.EventFilter{
			Filter: query.Filter{
				Limit: q.Get("limit"),
			},
			Entity: q.Get("entity"),
			Action: q.Get("action"),
			After:  q.Get("after"),
		})
		if errors.Is(err, domain.ErrInvalidFilter) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if err != nil {
			l.Error("list events", "err", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}

		if events == nil {
			events = []domain.Event{}
		}

		writeJSON(w, l, events)
	}
}

func getEvent(s Store, l *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		event, err := s.GetPublic(r.Context(), r.PathValue("id"))
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
			return
		}

		if err != nil {
			l.Error("get event", "err", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}

		writeJSON(w, l, event)
	}
}

func writeJSON(w http.ResponseWriter, l *slog.Logger, v any) {
	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(v); err != nil {
		l.Error("write response", "err", err)
	}
}
