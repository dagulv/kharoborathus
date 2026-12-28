package researchserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/research"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/market"
	"github.com/jackc/pgx/v5"
)

const runnerMarker = "runner-secret-marker"

type countingRunner struct {
	calls  int
	input  []byte
	result []byte
	err    error
}

func (r *countingRunner) Run(_ context.Context, input []byte) ([]byte, error) {
	r.calls++
	r.input = bytes.Clone(input)
	return r.result, r.err
}

// draftSession returns a server with one session that is about to draft.
func draftSession(t *testing.T, runner research.Runner, evidence map[string]json.RawMessage, edit ...func(*Profile)) (Server, Request, market.Session) {
	t.Helper()
	ctx := t.Context()
	db, e := market.Open(ctx, dbtest.Empty(t))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(db.Close)
	store, e := researchstore.New(researchstore.Config{Backend: "fs", Root: filepath.Join(t.TempDir(), "objects")})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(store.Close)
	profile := Profile{Company: "qbim", Ticker: "QBIM", Instrument: 2592, ISIN: "SE0025667009", Queries: []string{"QBIM"}, Lang: "sv", AllowDraft: true}
	for _, f := range edit {
		f(&profile)
	}
	profiles, e := Profiles([]Profile{profile})
	if e != nil {
		t.Fatal(e)
	}
	approval := discovery.Approval{Instrument: 2592, Company: "qbim", Lang: "sv", Query: "QBIM"}
	tools := stubTools{
		"get_entity": func(args) (any, error) {
			return domain.PublicEntity{VerifiedIssuers: []domain.RegistryIssuer{{Instrument: 2592, Ticker: "QBIM", ISIN: "SE0025667009"}}}, nil
		},
		"list_discovery": func(args) (any, error) {
			return map[string]discovery.Approval{domain.CaseHash(approval): approval}, nil
		},
	}
	s := Server{Queue: market.Sessions{DB: db}, Profiles: profiles, Store: store, Runner: runner, Tools: tools, Limit: 1}
	req := Request{Company: "qbim", Key: "draft", Draft: true}
	j, e := s.Submit(ctx, req)
	if e != nil {
		t.Fatal(e)
	}
	saved := map[string]json.RawMessage{
		"directory": json.RawMessage(`[{"ins_id":2592,"name":"QBIM AB","ticker":"QBIM","isin":"SE0025667009"}]`),
		"Year":      json.RawMessage(`[]`),
		"Quarter":   json.RawMessage(`[]`),
		"R12":       json.RawMessage(`[]`),
	}
	for k, v := range evidence {
		saved[k] = v
	}
	if _, e = db.Exec(ctx, "UPDATE research_sessions SET phase='draft', progress=$2 WHERE id=$1", j.ID, progress{Evidence: saved}); e != nil {
		t.Fatal(e)
	}
	return s, req, j
}

// finish runs the session until no more work is due.
func finish(t *testing.T, s Server, id string) market.Session {
	t.Helper()
	for range 10 {
		e := s.Next(t.Context())
		if errors.Is(e, pgx.ErrNoRows) {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
	}
	j, e := s.Queue.Get(t.Context(), id)
	if e != nil {
		t.Fatal(e)
	}
	return j
}

// evidenceOnly checks a session without a draft and returns its input artifacts.
func evidenceOnly(t *testing.T, s Server, j market.Session) [][]byte {
	t.Helper()
	if j.State != "succeeded" || j.Reason != "" || j.Manifest == "" {
		t.Fatalf("state %q, reason %q, manifest %q, want succeeded", j.State, j.Reason, j.Manifest)
	}
	if gaps := Describe(j).Gaps; !slices.Equal(gaps, []string{"draft_unavailable"}) {
		t.Errorf("gaps = %v, want draft_unavailable", gaps)
	}
	files, e := s.Queue.Artifacts(t.Context(), j.ID, false)
	if e != nil {
		t.Fatal(e)
	}
	public, e := json.Marshal(Describe(j))
	if e != nil {
		t.Fatal(e)
	}
	var inputs [][]byte
	kinds := map[string]int{}
	for _, f := range files {
		b, e := s.Store.Open(t.Context(), researchstore.Key(j.ID, f.Kind, f.Digest))
		if e != nil {
			t.Fatal(e)
		}
		kinds[f.Kind]++
		public = append(public, b...)
		if f.Kind == "input" {
			inputs = append(inputs, b)
		}
		if f.Kind == "evidence" && !bytes.Contains(b, []byte("QBIM AB")) {
			t.Error("saved evidence not published")
		}
		if f.Kind == "manifest" && !bytes.Contains(b, []byte("draft_unavailable")) {
			t.Error("manifest lacks the gap")
		}
	}
	if kinds["evidence"] == 0 || kinds["manifest"] != 1 || kinds["draft"] != 0 {
		t.Errorf("artifacts = %v, want evidence and manifest without a draft", kinds)
	}
	if bytes.Contains(public, []byte(runnerMarker)) {
		t.Error("runner error is public")
	}
	return inputs
}

func TestInterruptedDraft(t *testing.T) {
	ctx := t.Context()
	runner := &countingRunner{}
	s, req, j := draftSession(t, runner, nil)
	// Crash immediately after committing a launch intent. The returning
	// worker cannot distinguish no dispatch from a lost paid response.
	leased, e := s.Queue.Claim(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Queue.Reserve(ctx, leased, 1); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Queue.DB.Exec(ctx, "UPDATE research_sessions SET lease_until=$1", time.Now().Add(-time.Hour)); e != nil {
		t.Fatal(e)
	}
	done := finish(t, s, j.ID)
	evidenceOnly(t, s, done)
	if runner.calls != 0 || !done.Launched {
		t.Errorf("%d runner calls, launched %t, want the earlier launch only", runner.calls, done.Launched)
	}
	replay, e := s.Submit(ctx, req)
	if e != nil || replay.ID != j.ID || replay.State != "succeeded" {
		t.Fatal(replay, e)
	}
	finish(t, s, j.ID)
	if runner.calls != 0 {
		t.Errorf("%d runner calls after replay, want none", runner.calls)
	}
}

// captureLogs collects the default logger's output for the rest of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	logger, out, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(logger)
		log.SetOutput(out)
		log.SetFlags(flags)
	})
	b := &bytes.Buffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(b, nil)))
	return b
}

func TestFailedDraft(t *testing.T) {
	for name, runner := range map[string]*countingRunner{
		"runner error":     {err: errors.New(runnerMarker)},
		"blank output":     {result: []byte("   ")},
		"oversized output": {result: bytes.Repeat([]byte("x"), 65537)},
		"invalid UTF-8":    {result: []byte("draft \xff")},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			s, req, j := draftSession(t, runner, nil)
			done := finish(t, s, j.ID)
			inputs := evidenceOnly(t, s, done)
			if len(inputs) != 1 {
				t.Errorf("%d input artifacts, want 1", len(inputs))
			} else if saved := decode[struct{ Prompt string }](t, inputs[0]); saved.Prompt != string(runner.input) {
				t.Errorf("saved prompt is %d bytes, want the %d bytes the runner got", len(saved.Prompt), len(runner.input))
			}
			if runner.calls != 1 || !done.Launched {
				t.Errorf("%d runner calls, launched %t, want one launch", runner.calls, done.Launched)
			}
			logged := slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
				return strings.Contains(line, runnerMarker) && strings.Contains(line, j.ID)
			})
			if runner.err != nil && !logged {
				t.Errorf("runner error not logged with the session ID:\n%s", logs)
			}

			replay, e := s.Submit(t.Context(), req)
			if e != nil || replay.ID != j.ID || replay.State != "succeeded" {
				t.Fatal(replay, e)
			}
			finish(t, s, j.ID)
			if runner.calls != 1 {
				t.Errorf("%d runner calls after replay, want 1", runner.calls)
			}
		})
	}
}

func TestOversizedDraftInput(t *testing.T) {
	runner := &countingRunner{}
	insiders := json.RawMessage(`[{"source":"` + strings.Repeat("x", 100<<10) + `"}]`)
	s, _, j := draftSession(t, runner, map[string]json.RawMessage{"get_insiders-0000": insiders})
	done := finish(t, s, j.ID)
	if inputs := evidenceOnly(t, s, done); len(inputs) != 0 {
		t.Errorf("%d input artifacts without a launch", len(inputs))
	}
	if runner.calls != 0 || done.Launched {
		t.Errorf("%d runner calls, launched %t, want no launch", runner.calls, done.Launched)
	}
}

func TestDraftBudget(t *testing.T) {
	runner := &countingRunner{}
	s, _, j := draftSession(t, runner, nil)
	if e := market.ReserveLaunch(t.Context(), s.Queue.DB, s.Limit); e != nil {
		t.Fatal(e)
	}
	done := finish(t, s, j.ID)
	if done.State != "blocked" || done.Reason != "budget" || done.Launched || runner.calls != 0 {
		t.Errorf("state %q, reason %q, launched %t, %d runner calls, want blocked budget without a launch",
			done.State, done.Reason, done.Launched, runner.calls)
	}
	for _, pending := range []bool{true, false} {
		files, e := s.Queue.Artifacts(t.Context(), j.ID, pending)
		if e != nil {
			t.Fatal(e)
		}
		if len(files) != 0 {
			t.Errorf("artifacts of a blocked session, pending %t: %v", pending, files)
		}
	}
}
