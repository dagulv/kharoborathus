package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func discoveryRoutes(mux *http.ServeMux, s Stores, l *slog.Logger) {
	const path = "/admin/discovery"
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, l, s.Approvals)
	})
	read := func(lookup func(context.Context, string) (json.RawMessage, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			id := r.PathValue("id")
			if uuid.Validate(id) != nil {
				http.NotFound(w, r)
				return
			}
			raw, err := lookup(r.Context(), id)
			if errors.Is(err, pgx.ErrNoRows) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				serverError(w, l, "read discovery", err)
				return
			}
			writeJSON(w, l, raw)
		}
	}
	mux.HandleFunc("GET "+path+"/{id}", read(s.Discovery.ResearchStatus))
	mux.HandleFunc("GET "+path+"/{id}/history", func(w http.ResponseWriter, r *http.Request) {
		offset := 0
		if v := r.URL.Query().Get("offset"); v != "" {
			var err error
			offset, err = strconv.Atoi(v)
			if err != nil || offset < 0 || offset > 1000 {
				http.Error(w, "invalid offset", 400)
				return
			}
		}
		read(func(ctx context.Context, id string) (json.RawMessage, error) {
			return s.Discovery.History(ctx, id, offset)
		})(w, r)
	})
	if len(s.Approvals) > 0 {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Key string `json:"key"`
			}
			if readJSON(w, r, &in) != nil {
				http.Error(w, "invalid request", 400)
				return
			}
			a, ok := s.Approvals[in.Key]
			if !ok {
				http.Error(w, "query not approved", 403)
				return
			}
			id, err := s.Discovery.QueueResearch(r.Context(), a)
			if errors.Is(err, pgx.ErrNoRows) {
				http.Error(w, "company blocked", 409)
				return
			}
			if err != nil {
				serverError(w, l, "queue discovery", err)
				return
			}
			w.WriteHeader(202)
			writeJSON(w, l, map[string]string{"id": id})
		})
	}
}
