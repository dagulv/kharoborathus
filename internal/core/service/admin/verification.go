package admin

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func Issuers(raw string) (map[int64]domain.RegistryIssuer, error) {
	if raw == "" {
		return nil, nil
	}
	var list []domain.RegistryIssuer
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, err
	}
	out := map[int64]domain.RegistryIssuer{}
	for _, v := range list {
		if _, ok := out[v.Instrument]; ok || v.Instrument <= 0 {
			return nil, errors.New("invalid or duplicate instrument")
		}
		out[v.Instrument] = v
	}
	return out, nil
}

func verificationRoutes(mux *http.ServeMux, s Stores, l *slog.Logger) {
	failed := func(w http.ResponseWriter, err error) {
		if errors.Is(err, postgres.ErrVerification) || errors.Is(err, postgres.ErrIdentifierConflict) {
			http.Error(w, "identity or evidence conflict", 409)
			return
		}
		serverError(w, l, "verification failed", err)
	}
	mux.HandleFunc("POST /admin/research/verify", func(w http.ResponseWriter, r *http.Request) {
		var d domain.DirectoryIdentity
		if readJSON(w, r, &d) != nil {
			http.Error(w, "invalid directory record", 400)
			return
		}
		v, ok := s.Issuers[d.Instrument]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if err := s.Entities.VerifyIssuer(r.Context(), v, d); err != nil {
			failed(w, err)
			return
		}
		writeJSON(w, l, v)
	})
	mux.HandleFunc("POST /admin/research/promote", func(w http.ResponseWriter, r *http.Request) {
		var in domain.RelationReview
		if readJSON(w, r, &in) != nil {
			http.Error(w, "invalid review", 400)
			return
		}
		id, err := s.Entities.PromoteResearch(r.Context(), in)
		if err != nil {
			failed(w, err)
			return
		}
		writeJSON(w, l, map[string]string{"id": id})
	})
}

func evaluationRoutes(mux *http.ServeMux, s Stores, l *slog.Logger) {
	for _, op := range []string{"evaluate_company", "evaluate_relations"} {
		mux.HandleFunc("POST /admin/research/"+op, func(w http.ResponseWriter, r *http.Request) {
			var in domain.Evaluation
			if readJSON(w, r, &in) != nil {
				http.Error(w, "invalid evaluation", 400)
				return
			}
			result, e := s.Entities.Evaluate(r.Context(), in, s.Issuers[in.Instrument], op == "evaluate_relations")
			if e != nil {
				http.Error(w, "evaluation unavailable", 409)
				return
			}
			writeJSON(w, l, result)
		})
	}
	for _, path := range []string{"", "/{id}"} {
		mux.HandleFunc("GET /admin/research/reviews"+path, func(w http.ResponseWriter, r *http.Request) {
			data, err := s.Entities.Reviews(r.Context(), r.PathValue("id"))
			if err != nil {
				serverError(w, l, "reviews", err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, l, data)
		})
	}
	mux.HandleFunc("POST /admin/research/reviews", func(w http.ResponseWriter, r *http.Request) {
		var in domain.Resolution
		c, err := r.Cookie("session")
		if err != nil || readJSON(w, r, &in) != nil {
			http.Error(w, "invalid review", 400)
			return
		}
		h := sha256.Sum256([]byte(c.Value))
		if s.Entities.Resolve(r.Context(), in, h[:], s.Reviewers) != nil {
			http.Error(w, "review changed or unsupported", 409)
			return
		}
		writeJSON(w, l, map[string]string{"id": in.ID})
	})
}
