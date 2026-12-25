// Package admin serves the admin SPA's reads and writes. main puts it behind the session cookie.
package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/casework"
	"github.com/dagulv/kharoborathus/internal/core/service/edges"
)

type resyncFunc func(context.Context, string, bool) (bool, error)

type Stores struct {
	Reviewers []string
	Issuers   map[int64]domain.RegistryIssuer
	Discovery *discovery.Store
	Approvals map[string]discovery.Approval
	Cases     *casework.Service
	Stats     *postgres.StatsStore
	Sources   *postgres.SourceStore
	Posts     *postgres.PostStore
	Tags      *postgres.TagStore
	Logs      *postgres.LogStore
	Traces    *postgres.TraceStore

	Categories *postgres.CategoryStore
	Entities   *postgres.EntityStore
	Edges      *postgres.EdgeStore
}

func Routes(mux *http.ServeMux, resync resyncFunc, s Stores, l *slog.Logger) {
	if s.Entities != nil {
		evaluationRoutes(mux, s, l)
	}
	if s.Entities != nil && len(s.Issuers) > 0 {
		verificationRoutes(mux, s, l)
	}
	if s.Discovery != nil {
		discoveryRoutes(mux, s, l)
	}
	if s.Cases != nil {
		caseRoutes(mux, s.Cases, l)
	}
	mux.HandleFunc("GET /admin/stats", getStats(s.Stats, l))
	mux.HandleFunc("PUT /admin/ingestion", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Paused *bool `json:"paused"`
		}
		if readJSON(w, r, &in) != nil || in.Paused == nil {
			http.Error(w, "paused required", 400)
			return
		}
		if err := s.Stats.Pause(r.Context(), *in.Paused); err != nil {
			serverError(w, l, "update ingestion", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /admin/limits/{provider}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Limit        *int `json:"limit"`
			BudgetMicros *int `json:"budgetMicros"`
		}
		provider := r.PathValue("provider")
		if provider != "jev" && provider != "deepseek" {
			http.NotFound(w, r)
			return
		}
		if readJSON(w, r, &in) != nil || (in.Limit == nil && in.BudgetMicros == nil) {
			http.Error(w, "provide a daily request limit or budget in microdollars", http.StatusBadRequest)
			return
		}
		if in.BudgetMicros != nil && (*in.BudgetMicros < 0 || *in.BudgetMicros > math.MaxInt32) {
			http.Error(w, "invalid daily budget", http.StatusBadRequest)
			return
		}
		if in.Limit != nil && (*in.Limit < 0 || *in.Limit > 10000000) {
			http.Error(w, "invalid request limit", 400)
			return
		}
		if err := s.Stats.SetLimits(r.Context(), provider, in.Limit, in.BudgetMicros); err != nil {
			serverError(w, l, "update provider", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /admin/sources", listSources(s.Sources, l))
	mux.HandleFunc("POST /admin/sources", createSource(s.Sources, l))
	mux.HandleFunc("POST /admin/sources/{id}/review", reviewSource(s.Sources, l))
	mux.HandleFunc("GET /admin/posts", listPosts(s.Posts, l))
	mux.HandleFunc("GET /admin/posts/{id}", getPost(s.Posts, l))
	mux.HandleFunc("GET /admin/posts/{id}/trace", getTrace(s.Traces, l))
	mux.HandleFunc("POST /admin/posts/{id}/resync", resyncPost(s.Posts, resync, l))
	mux.HandleFunc("GET /admin/tags", getTags(s.Tags, l))
	mux.HandleFunc("PATCH /admin/tags/{key}", setTagEnabled(s.Tags, l))
	mux.HandleFunc("POST /admin/tags/merge", mergeTag(s.Tags, l))
	mux.HandleFunc("PUT /admin/tags/{key}/categories", setTagCategories(s.Categories, l))
	mux.HandleFunc("GET /admin/categories", listCategories(s.Categories, l))
	mux.HandleFunc("POST /admin/categories", createCategory(s.Categories, l))
	mux.HandleFunc("PATCH /admin/categories/{key}", setCategoryEnabled(s.Categories, l))
	mux.HandleFunc("GET /admin/edges/{id}", edges.Detail(s.Edges.GetAdmin, l))
	mux.HandleFunc("GET /admin/entities", listEntities(s.Entities, l))
	mux.HandleFunc("GET /admin/entities/{key}", getEntity(s.Entities, l))
	mux.HandleFunc("PATCH /admin/entities/{key}", patchEntity(s.Entities, l))
	mux.HandleFunc("PUT /admin/entities/{key}/tags", setEntityTags(s.Entities, l))
	mux.HandleFunc("POST /admin/entities/merge", mergeEntities(s.Entities, l))
	mux.HandleFunc("GET /admin/logs", listLogs(s.Logs, l))
	mux.HandleFunc("GET /admin/logs/{id}", getLog(s.Logs, l))
}

func writeJSON(w http.ResponseWriter, l *slog.Logger, v any) {
	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(v); err != nil {
		l.Error("write response", "err", err)
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("err decode body: %w", err)
	}

	return nil
}

func serverError(w http.ResponseWriter, l *slog.Logger, msg string, err error) {
	l.Error(msg, "err", err)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}
