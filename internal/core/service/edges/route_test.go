package edges

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

type missingStore struct{}

func (missingStore) GetPublic(context.Context, string) (domain.PublicEdge, error) {
	return domain.PublicEdge{}, pgx.ErrNoRows
}
func TestEdgeRoutes(t *testing.T) {
	mux := http.NewServeMux()
	Routes(mux, missingStore{}, slog.Default())

	for path, want := range map[string]int{"/edges/bad": 400, "/edges/00000000-0000-0000-0000-000000000000": 404, "/admin/edges/bad": 404} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatal(path, w.Code)
		}
	}
}
