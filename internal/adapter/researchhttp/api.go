// Package researchhttp serves the private operator API. It never proxies Core.
package researchhttp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"syscall"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	"github.com/dagulv/kharoborathus/internal/market"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const root = "/v1/research/sessions"

type API struct {
	Server          *rs.Server
	Token, Previous string
}

func fail(w http.ResponseWriter, e error) {
	code, msg := 503, "unavailable"
	switch {
	case errors.Is(e, rs.Invalid):
		code, msg = 400, "invalid"
	case errors.Is(e, rs.Forbidden):
		code, msg = 403, "disabled"
	case errors.Is(e, market.Conflict):
		code, msg = 409, "conflict"
	case errors.Is(e, pgx.ErrNoRows):
		code, msg = 404, "missing"
	}
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
func (a API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /live", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if probe, ok := a.Server.Tools.(interface{ Ready(context.Context) error }); ok && probe.Ready(ctx) != nil {
			w.WriteHeader(503)
			return
		}
		if a.Server.Queue.DB.Ping(ctx) != nil || a.Server.Store.Ready(ctx) != nil {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /metrics", a.metrics)
	mux.HandleFunc("POST "+root, a.session)
	mux.HandleFunc("GET "+root+"/{id}", a.session)
	for _, op := range []string{"resume", "cancel"} {
		mux.HandleFunc("POST "+root+"/{id}/"+op, a.session)
	}
	mux.HandleFunc("GET "+root+"/{id}/result", a.session)
	mux.HandleFunc("GET "+root+"/{id}/artifacts/{artifact}", a.session)
	gate := make(chan struct{}, 16)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "application/json")
		token := r.Header.Get("Authorization")
		check := func(k string) bool {
			return len(k) >= 32 && subtle.ConstantTimeCompare([]byte(token), []byte("Bearer "+k)) == 1
		}
		if r.URL.Path != "/live" && r.URL.Path != "/ready" && !check(a.Token) && !check(a.Previous) {
			w.WriteHeader(401)
			return
		}
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		default:
			w.WriteHeader(503)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
func (a API) metrics(w http.ResponseWriter, r *http.Request) {
	var disk syscall.Statfs_t
	var free *int64
	if syscall.Statfs(os.TempDir(), &disk) == nil {
		n := int64(disk.Bavail) * disk.Bsize
		free = &n
	}
	var b json.RawMessage
	e := a.Server.Queue.DB.QueryRow(r.Context(), `SELECT jsonb_build_object(
 'queued',count(*) FILTER(WHERE state='queued'),'blocked',count(*) FILTER(WHERE state='blocked'),
 'oldestSeconds',extract(epoch FROM now()-min(created_at) FILTER(WHERE state IN ('queued','waiting'))),
 'expiredLeases',count(*) FILTER(WHERE lease_until<now()),'launches',count(*) FILTER(WHERE launched),
 'unknown',count(*) FILTER(WHERE reason='launch_unknown' OR launched AND progress->'gaps' ? 'draft_unavailable'),'bytes',(SELECT sum(size) FROM research_artifacts),
 'phaseSeconds',(SELECT jsonb_object_agg(phase,seconds) FROM (SELECT phase,avg(extract(epoch FROM completed-started)) seconds FROM research_steps GROUP BY phase)q),
 'scratchFreeBytes',$1::bigint,
 'intake',(SELECT jsonb_object_agg(state,total) FROM (SELECT j->>'state' state,count(*) total FROM research_sessions CROSS JOIN LATERAL jsonb_array_elements(progress->'jobs') j WHERE j->>'state' IS NOT NULL GROUP BY j->>'state')c),
 'uploadRetries',(SELECT count(*) FROM research_events WHERE phase='upload' AND reason='retry'))
 FROM research_sessions`, free).Scan(&b)
	if e != nil {
		fail(w, e)
		return
	}
	w.Write(b)
}
func (a API) session(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s := a.Server
	id := r.PathValue("id")
	enc := json.NewEncoder(w)
	if id == "" {
		var req rs.Request
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			fail(w, rs.Invalid)
			return
		}
		job, e := s.Submit(ctx, req)
		if e != nil {
			fail(w, e)
			return
		}
		w.WriteHeader(202)
		enc.Encode(rs.Describe(job))
		return
	}
	if len(id) != 36 || uuid.Validate(id) != nil {
		fail(w, rs.Invalid)
		return
	}
	if r.Method == "POST" {
		if r.ContentLength != 0 {
			fail(w, rs.Invalid)
			return
		}
		if e := s.Queue.Control(ctx, id, path.Base(r.URL.Path)); e != nil {
			fail(w, e)
			return
		}
	}
	job, e := s.Queue.Get(ctx, id)
	if e != nil {
		fail(w, e)
		return
	}
	artifact := r.PathValue("artifact")
	if artifact == "" && r.URL.Path != root+"/"+id+"/result" {
		enc.Encode(rs.Describe(job))
		return
	}
	if job.State != "succeeded" {
		fail(w, market.Conflict)
		return
	}
	files, e := s.Queue.Artifacts(ctx, id, false)
	if e != nil {
		fail(w, e)
		return
	}
	cursor := 0
	if c := r.URL.Query().Get("cursor"); c != "" {
		cursor, e = strconv.Atoi(c)
		if e != nil || cursor < 0 {
			fail(w, rs.Invalid)
			return
		}
	}
	if artifact == "" {
		if cursor > len(files) {
			fail(w, rs.Invalid)
			return
		}
		end := min(len(files), cursor+50)
		next := 0
		if end < len(files) {
			next = end
		}
		enc.Encode(map[string]any{"session": rs.Describe(job), "artifacts": files[cursor:end], "nextCursor": next})
		return
	}
	for _, f := range files {
		if f.ID != artifact {
			continue
		}
		b, e := s.Store.Open(ctx, researchstore.Key(id, f.Kind, f.Digest))
		if e != nil || len(b) != f.Size {
			fail(w, errors.New("artifact unavailable"))
			return
		}
		if r.URL.Query().Has("cursor") {
			if cursor > len(b) {
				fail(w, rs.Invalid)
				return
			}
			end := min(cursor+65536, len(b))
			next := 0
			if end < len(b) {
				next = end
			}
			enc.Encode(map[string]any{"base64": b[cursor:end], "nextCursor": next, "sha256": f.Digest})
			return
		}
		w.Write(b)
		return
	}
	fail(w, pgx.ErrNoRows)
}
