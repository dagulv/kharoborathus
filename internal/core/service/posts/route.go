package posts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/iterx"
	"github.com/dagulv/kharoborathus/internal/lib/query"
	"github.com/jackc/pgx/v5"
)

type Store interface {
	ListPosts(ctx context.Context, filter domain.PostFilter) iter.Seq2[domain.Post, error]
	GetPost(ctx context.Context, id string) (domain.Post, error)
}

// The public API. Admin routes share the server under /admin/, behind a session.
func Routes(mux *http.ServeMux, s Store, l *slog.Logger) {
	mux.HandleFunc("GET /posts", listPosts(s, l))
	mux.HandleFunc("GET /posts/{id}", getPost(s, l))
}

// Each category and each entity adds a subquery to the feed query.
const (
	maxCategories = 10
	maxEntities   = 10
)

func listPosts(s Store, l *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		categories := unique(q["category"])
		if len(categories) > maxCategories {
			http.Error(w, fmt.Sprintf("at most %d categories: %v", maxCategories, domain.ErrInvalidFilter), http.StatusBadRequest)
			return
		}

		entities := unique(q["entity"])
		if len(entities) > maxEntities {
			http.Error(w, fmt.Sprintf("at most %d entities: %v", maxEntities, domain.ErrInvalidFilter), http.StatusBadRequest)
			return
		}

		minRelevance := domain.RelevantThreshold
		if v := q.Get("minRelevance"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 100 {
				http.Error(w, fmt.Sprintf("minRelevance must be an integer 0 to 100: %v", domain.ErrInvalidFilter), http.StatusBadRequest)
				return
			}

			minRelevance = n
		}

		filter := domain.PostFilter{
			Filter: query.Filter{
				Limit:   q.Get("limit"),
				Offset:  q.Get("offset"),
				Order:   q.Get("order"),
				OrderBy: q.Get("orderBy"),
				Search:  q.Get("search"),
			},
			Tags:       q["tag"],
			Categories: categories,
			Entities:   entities,
			Event:      q.Get("event"),
			After:      q.Get("after"),

			MinRelevance: minRelevance,
		}

		// Collected first, so a failure mid-list is a 500 and never a truncated 200.
		posts, err := iterx.Collect(s.ListPosts(r.Context(), filter))
		if errors.Is(err, domain.ErrInvalidFilter) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if err != nil {
			l.Error("list posts", "err", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}

		if posts == nil {
			posts = []domain.Post{}
		}

		writeJSON(w, l, posts)
	}
}

func unique(keys []string) []string {
	seen := make(map[string]bool, len(keys))
	var out []string

	for _, k := range keys {
		if seen[k] {
			continue
		}

		seen[k] = true
		out = append(out, k)
	}

	return out
}

func getPost(s Store, l *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		post, err := s.GetPost(r.Context(), r.PathValue("id"))
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
			return
		}

		if err != nil {
			l.Error("get post", "err", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}

		writeJSON(w, l, post)
	}
}

func writeJSON(w http.ResponseWriter, l *slog.Logger, v any) {
	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(v); err != nil {
		l.Error("write response", "err", err)
	}
}
