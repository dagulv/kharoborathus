// Package researchserver orchestrates bounded research through typed MCP tools.
package researchserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/research"
	"github.com/dagulv/kharoborathus/internal/core/service/verification"
	"github.com/dagulv/kharoborathus/internal/market"
	"github.com/jackc/pgx/v5"
)

var Invalid = errors.New("invalid request")
var Forbidden = errors.New("capability disabled")

type Request struct {
	Company   string `json:"company"`
	Key       string `json:"idempotencyKey"`
	Discover  bool   `json:"discover,omitempty"`
	Draft     bool   `json:"draft,omitempty"`
	LocalCase bool   `json:"localCase,omitempty"`
	Cutoff    string `json:"cutoff,omitempty"`
}
type Profile struct {
	Company, Ticker, ISIN, Lang              string
	Instrument                               int64
	Queries                                  []string
	AllowDiscovery, AllowDraft, AllowHistory bool
	Case                                     map[string]any
	// Names withheld from the model. An empty list keeps the profile's hash.
	Private []string `json:",omitempty"`
}
type Tools interface {
	Call(context.Context, string, any) (json.RawMessage, error)
}
type Storage interface {
	Put(context.Context, string, []byte) error
	Open(context.Context, string) ([]byte, error)
	Ready(context.Context) error
}
type Server struct {
	Queue           market.Sessions
	Profiles        map[string]Profile
	Tools           Tools
	Store           Storage
	Runner          research.Runner
	Discover, Cases bool
	Limit           int
	Poll, Deadline  time.Duration
	Now             func() time.Time
}

var valid = regexp.MustCompile("^[A-Za-z0-9._-]{1,128}$")

func Profiles(list []Profile) (map[string]Profile, error) {
	m := map[string]Profile{}
	if len(list) == 0 {
		return nil, Invalid
	}
	for _, p := range list {
		if !valid.MatchString(p.Company) || !valid.MatchString(p.Ticker) || p.Instrument <= 0 || len(p.ISIN) != 12 || len(p.Private) > 50 || len(p.Queries) > 5 || len(p.Queries) > 0 && (p.Lang != "sv" && p.Lang != "en") {
			return nil, Invalid
		}
		seen := map[string]bool{}
		for _, q := range p.Queries {
			if len(q) > 300 || strings.TrimSpace(q) == "" || strings.ContainsAny(q, "\r\n\x00") || seen[q] {
				return nil, Invalid
			}
			seen[q] = true
		}
		for _, name := range p.Private {
			name = strings.TrimSpace(name)
			if len(name) < 2 || len(name) > 150 || verification.IssuerName(name, p.Company, p.Ticker, "") {
				return nil, Invalid
			}
		}
		for _, alias := range []string{p.Company, p.Ticker} {
			k := strings.ToLower(alias)
			if _, ok := m[k]; ok {
				return nil, Invalid
			}
			m[k] = p
			if strings.EqualFold(p.Company, p.Ticker) {
				break
			}
		}
	}
	return m, nil
}
func (s *Server) permitted(r Request, p Profile) bool {
	return (!r.Discover || s.Discover && p.AllowDiscovery && len(p.Queries) > 0) && (!r.Draft || s.Runner != nil && s.Limit > 0 && p.AllowDraft && len(p.Queries) > 0) && (!r.LocalCase || s.Cases && len(p.Case) > 0)
}
func (s *Server) Submit(ctx context.Context, r Request) (market.Session, error) {
	r.Company = strings.ToLower(r.Company)
	if !valid.MatchString(r.Key) || !valid.MatchString(r.Company) {
		return market.Session{}, Invalid
	}
	if _, e := time.Parse(time.DateOnly, r.Cutoff); r.Cutoff != "" && e != nil {
		return market.Session{}, Invalid
	}
	hash := domain.CaseHash(r)
	if session, e := s.Queue.Lookup(ctx, r.Key, hash); !errors.Is(e, pgx.ErrNoRows) {
		return session, e
	}
	// After the lookup, so a replay on a later day still finds its session.
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	today := day(now())
	if r.Cutoff > today || r.LocalCase && r.Cutoff != "" && r.Cutoff < today {
		return market.Session{}, Invalid
	}
	p, ok := s.Profiles[r.Company]
	if !ok {
		return market.Session{}, Invalid
	}
	if !s.permitted(r, p) {
		return market.Session{}, Forbidden
	}
	return s.Queue.Submit(ctx, r.Key, hash, domain.CaseHash(p), r, p)
}

type Job struct {
	ID    string `json:"id"`
	State string `json:"state"`
}
type Summary struct {
	Jobs    []Job          `json:"jobs,omitempty"`
	Gaps    []string       `json:"gaps,omitempty"`
	Reviews []string       `json:"reviews,omitempty"`
	Counts  map[string]int `json:"counts,omitempty"`
	CaseID  string         `json:"caseId,omitempty"`
}
type progress struct {
	Summary
	Failures  int
	Since     time.Time
	Decisions []domain.Decision
	Evidence  map[string]json.RawMessage
	Sources   map[string][]string
	Cursor    string
	Page      int
	Series    int
	Offset    int
}
type Status struct {
	market.Session
	Summary
}

func Describe(s market.Session) Status {
	var p progress
	json.Unmarshal(s.Progress, &p)
	return Status{s, p.Summary}
}
func (s *Server) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if e := s.Next(ctx); e != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}
func (s *Server) Next(ctx context.Context) error {
	j, e := s.Queue.Claim(ctx)
	if e != nil {
		return e
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-tick.C:
				if s.Queue.Renew(run, j) != nil {
					cancel()
					return
				}
			}
		}
	}()
	w := work{Server: s, ctx: run, j: j}
	if json.Unmarshal(j.Request, &w.r) != nil || json.Unmarshal(j.Profile, &w.p) != nil || json.Unmarshal(j.Progress, &w.x) != nil {
		return Invalid
	}
	if w.x.Evidence == nil {
		w.x.Evidence = map[string]json.RawMessage{}
	}
	w.j.State = "queued"
	w.j.Reason = ""
	switch {
	case j.State == "cancelling":
		w.j.State = "cancelled"
	case domain.CaseHash(s.Profiles[w.r.Company]) != j.ProfileHash || !s.permitted(w.r, w.p):
		w.block("profile_changed")
	default:
		if err := w.step(); err != nil {
			slog.Error("research step failed", "session", j.ID, "phase", j.Phase, "err", err)
			w.x.Failures++
			if w.x.Failures >= 4 {
				w.block("dependency_unavailable")
				w.x.Failures = 0
			} else {
				w.wait = time.Second << w.x.Failures
				w.wait += rand.N(time.Second)
				w.j.State = "waiting"
				w.j.Reason = "retry"
			}
		} else {
			w.x.Failures = 0
		}
	}
	if w.j.Phase != j.Phase {
		w.x.Since = time.Time{}
	}
	if w.j.Reason != "" || w.j.State == "succeeded" {
		slog.Info("research transition", "session", j.ID, "phase", j.Phase, "state", w.j.State, "reason", w.j.Reason)
	}
	return s.Queue.Save(ctx, w.j, w.x, w.wait, w.stage, w.published)
}
