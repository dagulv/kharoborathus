package researchserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/researchhttp"
	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/market"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
	"github.com/jackc/pgx/v5"
)

const evaluatedInstrument = 910001

// decisionCore answers every tool that a session without discovery uses.
type decisionCore struct {
	ds            []domain.Decision
	total, reused int
	identity      []string // Outcomes in turn. The last one repeats.
	evaluate      func(attempt int)
	page          func(n int, page []domain.Decision) ([]domain.Decision, error)

	attempts int
	after    []string // Of the latest attempt.
	edges    []string
}

func (c *decisionCore) Call(_ context.Context, op string, a any) (json.RawMessage, error) {
	b, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	var in struct {
		Instrument int64
		After, ID  string
	}
	if err = json.Unmarshal(b, &in); err != nil {
		return nil, err
	}
	var out any = []any{}
	switch op {
	case "find_instrument":
		out = []map[string]any{{"ins_id": evaluatedInstrument, "ticker": "LYKT", "isin": "SE0000001018"}}
	case "get_entity":
		out = domain.PublicEntity{VerifiedIssuers: []domain.RegistryIssuer{{Instrument: evaluatedInstrument, Ticker: "LYKT", ISIN: "SE0000001018"}}}
	case "evaluate_company":
		out = []domain.Decision{{ID: "identity", Outcome: c.identity[0]}}
		if len(c.identity) > 1 {
			c.identity = c.identity[1:]
		}
	case "evaluate_relations":
		c.attempts++
		c.after = nil
		if c.evaluate != nil {
			c.evaluate(c.attempts)
		}
		out = domain.Evaluated{Total: c.total, Reused: c.reused}
	case "list_decisions":
		if in.Instrument != evaluatedInstrument {
			return nil, fmt.Errorf("instrument %d", in.Instrument)
		}
		page := []domain.Decision{}
		for _, d := range c.ds {
			if d.ID > in.After && len(page) < 300 {
				page = append(page, d)
			}
		}
		n := len(c.after)
		c.after = append(c.after, in.After)
		if c.page != nil {
			if page, err = c.page(n, page); err != nil {
				return nil, err
			}
		}
		out = page
	case "get_edge":
		c.edges = append(c.edges, in.ID)
		out = map[string]any{"id": in.ID, "type": "partners_with", "evidence": []any{map[string]any{"at": time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)}}}
	case "search_posts", "search_events", "get_fundamentals", "get_prices", "get_insiders":
	default:
		return nil, fmt.Errorf("unknown tool %q", op)
	}
	return json.Marshal(out)
}

// set replaces the decisions with n of the given outcomes in turn.
func (c *decisionCore) set(n, reused int, outcomes ...string) {
	c.ds, c.total, c.reused = make([]domain.Decision, n), n, reused
	for i := range c.ds {
		outcome := outcomes[i%len(outcomes)]
		c.ds[i] = domain.Decision{ID: fmt.Sprintf("%08d-0000-4000-8000-000000000000", i+1), Fingerprint: strings.Repeat("f", 64), Outcome: outcome, Reason: "role_" + outcome}
	}
}

func decisionSession(t *testing.T, core *decisionCore) (*rs.Server, string) {
	t.Helper()
	if core.identity == nil {
		core.identity = []string{"verified"}
	}
	db, err := market.Open(t.Context(), dbtest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	store, err := researchstore.New(researchstore.Config{Backend: "fs", Root: filepath.Join(t.TempDir(), "objects")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	profiles, err := rs.Profiles([]rs.Profile{{Company: "lyktexempel", Ticker: "LYKT", ISIN: "SE0000001018", Instrument: evaluatedInstrument}})
	if err != nil {
		t.Fatal(err)
	}
	s := &rs.Server{Queue: market.Sessions{DB: db}, Profiles: profiles, Store: store, Tools: core}
	j, err := s.Submit(t.Context(), rs.Request{Company: "lyktexempel", Key: "decisions"})
	if err != nil {
		t.Fatal(err)
	}
	return s, j.ID
}

// settle runs the session without its waits until no work is left.
func settle(t *testing.T, s *rs.Server, id string) market.Session {
	t.Helper()
	for range 40 {
		if _, err := s.Queue.DB.Exec(t.Context(), "UPDATE research_sessions SET due=now()"); err != nil {
			t.Fatal(err)
		}
		err := s.Next(t.Context())
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	j, err := s.Queue.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

type published struct {
	decisions json.RawMessage
	pages     map[string][]domain.Decision
}

func succeeded(t *testing.T, s *rs.Server, j market.Session) (out published) {
	t.Helper()
	if j.State != "succeeded" || j.Manifest == "" {
		t.Fatalf("phase %q, state %q, reason %q", j.Phase, j.State, j.Reason)
	}
	files, err := s.Queue.Artifacts(t.Context(), j.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	out.pages = map[string][]domain.Decision{}
	for _, f := range files {
		b, err := s.Store.Open(t.Context(), researchstore.Key(j.ID, f.Kind, f.Digest))
		if err != nil {
			t.Fatal(err)
		}
		var part map[string]json.RawMessage
		if err = json.Unmarshal(b, &part); err != nil {
			t.Fatal(err)
		}
		if f.Kind == "manifest" {
			out.decisions = part["decisions"]
			continue
		}
		for key, b := range part {
			if !strings.HasPrefix(key, "decisions-") {
				continue
			}
			var page []domain.Decision
			if err = json.Unmarshal(b, &page); err != nil {
				t.Fatal(key, err)
			}
			out.pages[key] = page
		}
	}
	return out
}

func TestDecisionsReachManifest(t *testing.T) {
	for _, tc := range []struct {
		n, reused int
		pages     map[string]int
	}{
		{0, 0, map[string]int{"decisions-000": 0}},
		{1, 1, map[string]int{"decisions-000": 1}},
		{299, 0, map[string]int{"decisions-000": 299}},
		{300, 12, map[string]int{"decisions-000": 300, "decisions-001": 0}},
		{720, 417, map[string]int{"decisions-000": 300, "decisions-001": 300, "decisions-002": 120}},
	} {
		t.Run(fmt.Sprint(tc.n), func(t *testing.T) {
			core := &decisionCore{}
			core.set(tc.n, tc.reused, "verified", "insufficient", "ambiguous", "conflicting", "rejected")
			counts := map[string]int{"reused": tc.reused}
			var reviews, edges []string
			for i := range core.ds {
				d := &core.ds[i]
				if d.Outcome == "verified" && i >= tc.n-5 {
					d.Edge, d.Human = strings.Replace(d.ID, "-4000-", "-4001-", 1), true
					edges = append(edges, d.Edge)
					counts["human"]++
				}
				if d.Outcome == "ambiguous" || d.Outcome == "conflicting" {
					reviews = append(reviews, d.ID)
				}
				counts[d.Outcome]++
			}
			s, id := decisionSession(t, core)
			j := settle(t, s, id)
			got := succeeded(t, s, j)

			sizes, stored := map[string]int{}, []domain.Decision{}
			for _, key := range slices.Sorted(maps.Keys(got.pages)) {
				sizes[key] = len(got.pages[key])
				stored = append(stored, got.pages[key]...)
			}
			if !maps.Equal(sizes, tc.pages) || !slices.Equal(stored, core.ds) {
				t.Errorf("stored pages %v with %d decisions, want %v", sizes, len(stored), tc.pages)
			}
			var listed []domain.Decision
			if err := json.Unmarshal(got.decisions, &listed); err != nil || listed == nil || !slices.Equal(listed, core.ds) {
				t.Errorf("manifest has %d decisions, want %d: %v %.100s", len(listed), tc.n, err, got.decisions)
			}
			after := []string{""}
			for i := 300; i <= tc.n; i += 300 {
				after = append(after, core.ds[i-1].ID)
			}
			if core.attempts != 1 || !slices.Equal(core.after, after) {
				t.Errorf("%d evaluations, read after %v, want %v", core.attempts, core.after, after)
			}
			if !slices.Equal(core.edges, edges) {
				t.Errorf("read edges %v, want %v", core.edges, edges)
			}

			summary := rs.Describe(j)
			maps.DeleteFunc(summary.Counts, func(_ string, n int) bool { return n == 0 })
			maps.DeleteFunc(counts, func(_ string, n int) bool { return n == 0 })
			if !maps.Equal(summary.Counts, counts) || !slices.Equal(summary.Reviews, reviews) {
				t.Errorf("counts %v, want %v, %d reviews, want %d", summary.Counts, counts, len(summary.Reviews), len(reviews))
			}
			for gap, want := range map[string]int{"relation_review": len(reviews), "relation_evidence_missing": counts["insufficient"]} {
				if slices.Contains(summary.Gaps, gap) != (want > 0) {
					t.Errorf("gap %s with %d such decisions: %v", gap, want, summary.Gaps)
				}
			}
		})
	}
}

func TestInconsistentDecisions(t *testing.T) {
	for name, tc := range map[string]struct {
		n, total int
		page     func(core *decisionCore, n int, page []domain.Decision) []domain.Decision
	}{
		"total above the pages": {720, 721, nil},
		"total below the pages": {720, 719, nil},
		"pages without a total": {5, 0, nil},
		"total without pages":   {0, 5, nil},
		"full page with fewer":  {300, 301, nil},
		"repeat on the next page": {301, 302, func(core *decisionCore, n int, page []domain.Decision) []domain.Decision {
			if n == 1 {
				return append([]domain.Decision{core.ds[299]}, page...)
			}
			return page
		}},
		"repeat on one page": {5, 6, func(core *decisionCore, _ int, page []domain.Decision) []domain.Decision {
			return append(page, page[4])
		}},
		"same page forever": {300, 300, func(core *decisionCore, _ int, _ []domain.Decision) []domain.Decision {
			return core.ds
		}},
	} {
		t.Run(name, func(t *testing.T) {
			core := &decisionCore{}
			core.set(tc.n, 0, "verified")
			core.total = tc.total
			if tc.page != nil {
				core.page = func(n int, page []domain.Decision) ([]domain.Decision, error) {
					if n > 5 {
						t.Fatal("reads on")
					}
					return tc.page(core, n, page), nil
				}
			}
			s, id := decisionSession(t, core)
			j := settle(t, s, id)
			if (j.State != "blocked" && j.State != "failed") || j.Reason == "" || j.Phase != "relations" || j.Manifest != "" {
				t.Errorf("phase %q, state %q, reason %q, manifest %q", j.Phase, j.State, j.Reason, j.Manifest)
			}
			if len(core.after) == 0 {
				t.Error("no page was read")
			}
			for _, pending := range []bool{true, false} {
				if files, err := s.Queue.Artifacts(t.Context(), id, pending); err != nil || len(files) != 0 {
					t.Error(files, err)
				}
			}
		})
	}
}

func TestDecisionPagesRetry(t *testing.T) {
	for name, failures := range map[string]int{"next attempt": 1, "resumed": 4} {
		t.Run(name, func(t *testing.T) {
			core := &decisionCore{}
			core.evaluate = func(attempt int) {
				core.set(120, 7, "verified")
				core.page = nil
				if attempt > failures {
					return
				}
				core.set(720, 500, "ambiguous", "insufficient")
				core.page = func(n int, page []domain.Decision) ([]domain.Decision, error) {
					if n == 2 {
						return nil, errors.New("unavailable")
					}
					return page, nil
				}
			}
			s, id := decisionSession(t, core)
			j := settle(t, s, id)
			if failures == 4 {
				if j.State != "blocked" || j.Phase != "relations" {
					t.Fatal(j.Phase, j.State, j.Reason)
				}
				if err := s.Queue.Control(t.Context(), id, "resume"); err != nil {
					t.Fatal(err)
				}
				j = settle(t, s, id)
			}

			got := succeeded(t, s, j)
			if core.attempts != failures+1 {
				t.Errorf("%d evaluations, want %d", core.attempts, failures+1)
			}
			if len(got.pages) != 1 || !slices.Equal(got.pages["decisions-000"], core.ds) {
				t.Errorf("stored pages %v, want one with 120", slices.Sorted(maps.Keys(got.pages)))
			}
			var listed []domain.Decision
			if err := json.Unmarshal(got.decisions, &listed); err != nil || !slices.Equal(listed, core.ds) {
				t.Errorf("manifest has %d decisions, want 120: %v", len(listed), err)
			}
			summary := rs.Describe(j)
			if !maps.Equal(summary.Counts, map[string]int{"verified": 120, "reused": 7}) || len(summary.Reviews) != 0 {
				t.Errorf("counts %v, %d reviews", summary.Counts, len(summary.Reviews))
			}
			for _, gap := range []string{"relation_review", "relation_evidence_missing"} {
				if slices.Contains(summary.Gaps, gap) {
					t.Errorf("gap %s is left from a failed attempt", gap)
				}
			}
		})
	}
}

func TestDecisionsAfterIdentityReview(t *testing.T) {
	core := &decisionCore{identity: []string{"ambiguous", "conflicting", "verified"}}
	core.set(301, 0, "ambiguous")
	s, id := decisionSession(t, core)
	if err := s.Next(t.Context()); err != nil {
		t.Fatal(err)
	}
	j, err := s.Queue.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != "waiting" || j.Reason != "identity_review" || !slices.Equal(rs.Describe(j).Reviews, []string{"identity"}) || core.attempts != 0 {
		t.Fatal(j.State, j.Reason, rs.Describe(j).Reviews, core.attempts)
	}

	j = settle(t, s, id)
	got := succeeded(t, s, j)
	want := []string{}
	for _, d := range core.ds {
		want = append(want, d.ID)
	}
	if reviews := rs.Describe(j).Reviews; !slices.Equal(reviews, want) {
		t.Errorf("%d reviews, want %d", len(reviews), len(want))
	}
	if len(got.pages["decisions-000"]) != 300 || len(got.pages["decisions-001"]) != 1 {
		t.Error("pages", slices.Sorted(maps.Keys(got.pages)))
	}
}

func TestDecisionReplySizes(t *testing.T) {
	core := &decisionCore{}
	// Reviews are also listed in the summary, so this is the largest reply.
	core.set(720, 0, "conflicting")
	s, id := decisionSession(t, core)
	succeeded(t, s, settle(t, s, id))
	token := strings.Repeat("a", 32)
	h := httptest.NewServer(researchhttp.API{Server: s, Token: token}.Handler())
	defer h.Close()
	c := researchhttp.Client{Base: h.URL, Token: token}
	read := func(op string, target researchhttp.Target, to any) {
		t.Helper()
		b, err := c.Call(t.Context(), op, target, nil)
		if err != nil || len(b) > 128<<10 {
			t.Fatal(op, target, len(b), err)
		}
		if err = json.Unmarshal(b, to); err != nil {
			t.Fatal(op, target, err)
		}
	}

	var status rs.Status
	read("status", researchhttp.Target{ID: id}, &status)
	if len(status.Reviews) != 720 {
		t.Error("status lists", len(status.Reviews))
	}
	var files []market.Artifact
	for cursor := 0; ; {
		var page struct {
			Artifacts  []market.Artifact
			NextCursor int
		}
		read("result", researchhttp.Target{ID: id, Cursor: cursor}, &page)
		files = append(files, page.Artifacts...)
		if cursor = page.NextCursor; cursor == 0 {
			break
		}
	}
	var manifest struct{ Decisions []domain.Decision }
	for _, f := range files {
		var body []byte
		for cursor := 0; ; {
			var chunk struct {
				Base64     []byte
				NextCursor int
			}
			read("artifact", researchhttp.Target{ID: id, Artifact: f.ID, Cursor: cursor}, &chunk)
			body = append(body, chunk.Base64...)
			if cursor = chunk.NextCursor; cursor == 0 {
				break
			}
		}
		if researchstore.Hash(body) != f.Digest {
			t.Errorf("%s: read %d other bytes", f.ID, len(body))
		}
		if f.Kind == "manifest" {
			if len(body) <= 128<<10 {
				t.Errorf("a manifest of %d bytes fits in one reply", len(body))
			}
			if err := json.Unmarshal(body, &manifest); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !slices.Equal(manifest.Decisions, core.ds) {
		t.Error("manifest lists", len(manifest.Decisions))
	}
}
