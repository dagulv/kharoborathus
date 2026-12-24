package edges

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Store interface {
	GetPublic(context.Context, string) (domain.PublicEdge, error)
}

func Routes(mux *http.ServeMux, s Store, l *slog.Logger) {
	mux.HandleFunc("GET /edges/{id}", Detail(s.GetPublic, l))
}

func Detail[T any](get func(context.Context, string) (T, error), l *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if len(id) != 36 || uuid.Validate(id) != nil {
			http.Error(w, "Invalid edge ID", http.StatusBadRequest)
			return
		}
		result, err := get(r.Context(), id)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
			return
		}
		if err != nil {
			l.Error("get edge", "err", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(result); err != nil {
			l.Error("write edge", "err", err)
		}
	}
}
