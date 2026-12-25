package admin

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/casework"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func caseRoutes(mux *http.ServeMux, s *casework.Service, l *slog.Logger) {
	const path = "/admin/case-research"
	for _, route := range []string{"POST " + path, "GET " + path + "/{id}", "POST " + path + "/{id}/cancel", "GET " + path + "/{id}/paths"} {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Content-Type", "application/json")
			v, status, e := caseOperation(s, r)
			if e != nil {
				switch {
				case errors.Is(e, pgx.ErrNoRows):
					status = 404
				case errors.Is(e, casework.ErrInput):
					status = 400
				case errors.Is(e, postgres.ErrCaseConflict):
					status = 409
				default:
					status = 500
				}
				w.WriteHeader(status)
				writeJSON(w, l, map[string]string{"error": http.StatusText(status)})
				return
			}
			w.WriteHeader(status)
			if v != nil {
				writeJSON(w, l, v)
			}
		})
	}
}
func caseOperation(s *casework.Service, r *http.Request) (any, int, error) {
	ctx := r.Context()
	id := r.PathValue("id")
	if id == "" {
		b, e := io.ReadAll(io.LimitReader(r.Body, 16385))
		if e != nil {
			return nil, 400, casework.ErrInput
		}
		req, e := casework.Parse(b, s.Now())
		if e != nil {
			return nil, 400, e
		}
		run, e := s.Enqueue(ctx, r.Header.Get("Idempotency-Key"), req)
		return map[string]string{"id": run}, 202, e
	}
	if uuid.Validate(id) != nil {
		return nil, 404, pgx.ErrNoRows
	}
	if r.Method == "POST" {
		return nil, 204, s.Store.Cancel(ctx, id)
	}
	run, e := s.Read(ctx, id)
	if e != nil || run.Result == nil {
		return run, 200, e
	}
	q := r.URL.Query()
	result := run.Result
	if strings.HasSuffix(r.URL.Path, "/paths") {
		types := q["type"]
		target := q.Get("target")
		if target != "" && uuid.Validate(target) != nil {
			return nil, 400, casework.ErrInput
		}
		for _, k := range types {
			if _, ok := domain.EdgeTypes[k]; !ok && k != "certified_adviser_for" && k != "issuing_agent_for" {
				return nil, 400, casework.ErrInput
			}
		}
		index := map[string]string{}
		for _, v := range result.Evidence {
			index[v.ID] = v.Type
		}
		paths := slices.DeleteFunc(result.Paths, func(p domain.CasePath) bool {
			if target != "" && p.Target != target {
				return true
			}
			for _, leg := range p.Legs {
				if len(types) > 0 && !slices.Contains(types, index[leg]) {
					return true
				}
			}
			return false
		})
		return paths, 200, nil
	}
	if ref := q.Get("evidenceId"); ref != "" {
		for _, v := range result.Evidence {
			if v.ID == ref {
				return v, 200, nil
			}
		}
		return nil, 404, pgx.ErrNoRows
	}
	next, e := casePage(id, q.Get("cursor"), result)
	return struct {
		domain.CaseRun
		Next string `json:"nextCursor,omitempty"`
	}{run, next}, 200, e
}
func casePage(id, cursor string, result *domain.CaseSnapshot) (string, error) {
	token := func(i int) string { return domain.CaseHash([]any{id, result.Fingerprint, i}) }
	n := len(result.Evidence)
	start := 0
	if cursor != "" {
		for start = 25; start < n && token(start) != cursor; start += 25 {
		}
		if start >= n {
			return "", casework.ErrInput
		}
	}
	end := min(start+25, n)
	result.Evidence = result.Evidence[start:end]
	if end < n {
		return token(end), nil
	}
	return "", nil
}
