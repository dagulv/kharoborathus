package researchserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/adapter/researchhttp"
	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	"github.com/dagulv/kharoborathus/internal/adapter/researchtools"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/core/service/admin"
	"github.com/dagulv/kharoborathus/internal/core/service/casework"
	"github.com/dagulv/kharoborathus/internal/core/service/edges"
	"github.com/dagulv/kharoborathus/internal/core/service/entities"
	"github.com/dagulv/kharoborathus/internal/core/service/events"
	"github.com/dagulv/kharoborathus/internal/core/service/posts"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/market"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type provider struct{}

func (provider) Search(_ context.Context, _ *slog.Logger, q discovery.Query) ([]discovery.SearchResult, error) {
	if q.Lang != "sv" || !strings.HasPrefix(q.Q, "QBIM ") {
		return nil, rs.Invalid
	}
	return []discovery.SearchResult{{URL: "https://mfn.se/example", Title: "QBIM"}, {URL: "https://mfn.se/example", Title: "QBIM"}}, nil
}
func (provider) Noul(context.Context, *slog.Logger, any, map[string]port.NoulQuestion) (map[string]float64, error) {
	return map[string]float64{"result": 1}, nil
}

type fakeDraft struct{ calls int }

func (f *fakeDraft) Run(_ context.Context, b []byte) ([]byte, error) {
	f.calls++
	if !strings.Contains(string(b), "United Spaces") || !strings.Contains(string(b), `"revenues":123`) || strings.Contains(string(b), "session=test") {
		return nil, rs.Invalid
	}
	return []byte("Unverified synthetic QBIM report"), nil
}

// The exact staged bytes, including session IDs and capture dates, must
// survive both adapters. The TLS endpoint never leaves the test process.
type mirror struct{ local, remote *researchstore.Store }

func (m mirror) Ready(ctx context.Context) error                      { return m.remote.Ready(ctx) }
func (m mirror) Open(ctx context.Context, key string) ([]byte, error) { return m.remote.Open(ctx, key) }
func (m mirror) Put(ctx context.Context, key string, b []byte) error {
	if err := m.local.Put(ctx, key, b); err != nil {
		return err
	}
	if err := m.remote.Put(ctx, key, b); err != nil {
		return err
	}
	first, err := m.local.Open(ctx, key)
	if err != nil {
		return err
	}
	second, err := m.remote.Open(ctx, key)
	if err != nil {
		return err
	}
	if !bytes.Equal(first, second) {
		return rs.Invalid
	}
	return nil
}
func fixtureS3(t *testing.T) *researchstore.Store {
	objects := map[string][]byte{}
	var mu sync.Mutex
	h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") == "" || !strings.HasPrefix(r.URL.Path, "/fixture/qbim/") {
			w.WriteHeader(403)
			return
		}
		if r.Method == "PUT" {
			objects[r.URL.Path], _ = io.ReadAll(r.Body)
			return
		}
		b, ok := objects[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(h.Close)
	st, e := researchstore.New(researchstore.Config{Backend: "s3", Endpoint: h.URL, Region: "fixture", Bucket: "fixture", Prefix: "qbim", Access: "fixture", Secret: "fixture", HTTPClient: h.Client()})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(st.Close)
	return st
}

func TestQBIM(t *testing.T) {
	if _, e := exec.LookPath("duckdb"); e != nil {
		t.Skip("requires DuckDB CLI")
	}
	dir := t.TempDir()
	ctx := t.Context()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	fixture := func(name string) []byte { b, e := os.ReadFile("testdata/qbim/" + name); check(e); return b }
	cmd := func(name string, a ...string) {
		if b, e := exec.CommandContext(ctx, name, a...).CombinedOutput(); e != nil {
			t.Fatalf("%s %s: %v", name, b, e)
		}
	}
	duck := filepath.Join(dir, "fixture.duckdb")
	bin := filepath.Join(dir, "mcp")
	cmd("duckdb", "-init", "/dev/null", duck, string(fixture("market.sql")))
	cmd("go", "build", "-o", bin, "../../cmd/mcp")
	var profiles []rs.Profile
	check(json.Unmarshal(fixture("profiles.json"), &profiles))
	profile, e := rs.Profiles(profiles)
	check(e)
	approvals := map[string]discovery.Approval{}
	for _, q := range profiles[0].Queries {
		a := discovery.Approval{Company: "qbim", Lang: "sv", Instrument: 2592, Query: q}
		approvals[domain.CaseHash(a)] = a
	}
	core := dbtest.New(t)
	ds := discovery.NewStore(core)
	es := postgres.NewEntityStore(core)
	ps := postgres.NewPostStore(core)
	ev := postgres.NewEventStore(core)
	ed := postgres.NewEdgeStore(core)
	tr := postgres.NewTraceStore(core)
	cases := &casework.Service{Now: time.Now, Store: postgres.CaseStore{DB: core}}
	check(es.ImportRegistry(ctx, []byte(fmt.Sprintf(`{"observed":"%s","maxAgeDays":7,"issuers":[{"company":"qbim","name":"QBIM AB","ticker":"QBIM","instrument":2592,"isin":"SE0025667009","orgnr":"556944-6981","registryUrl":"https://registry.example/q","origins":["https://mfn.se"],"parties":[{"key":"united_spaces","name":"United Spaces","kind":"company","url":"https://registry.example/u"}]}]}`, time.Now().UTC().Format(time.RFC3339)))))
	l := slog.New(slog.DiscardHandler)
	mux := http.NewServeMux()
	entities.Routes(mux, &es, l)
	posts.Routes(mux, &ps, l)
	edges.Routes(mux, &ed, l)
	events.Routes(mux, &ev, l)
	admin.Routes(mux, nil, admin.Stores{Cases: cases, Discovery: &ds, Approvals: approvals, Entities: &es, Edges: &ed, Posts: &ps, Traces: &tr}, l)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/admin/") != (r.Header.Get("Cookie") == "session=test") {
			t.Error("credential scope")
		}
		mux.ServeHTTP(w, r)
	}))
	defer h.Close()
	client := &researchtools.Client{Path: bin, API: h.URL, Duck: duck, Session: "test", Discovery: true, Cases: true}
	defer client.Close()
	check(client.Connect(ctx))
	if _, e = client.Call(ctx, "promote_relation", nil); e == nil {
		t.Fatal("manual tool allowed")
	}
	dsn := dbtest.Empty(t)
	db, e := market.Open(ctx, dsn)
	check(e)
	defer db.Close()
	store, e := researchstore.New(researchstore.Config{Backend: "fs", Root: dir + "/objects"})
	check(e)
	defer store.Close()
	runner := &fakeDraft{}
	s := &rs.Server{Queue: market.Sessions{DB: db}, Store: store, Tools: client, Discover: true, Cases: true, Profiles: profile, Runner: runner, Limit: 1}
	token := strings.Repeat("a", 32)
	httpd := httptest.NewServer(researchhttp.API{Server: s, Token: token}.Handler())
	defer httpd.Close()
	cli := researchhttp.Client{Base: httpd.URL, Token: token}
	req := rs.Request{Company: "QBIM", Key: "qbim-step2-a", Discover: true, LocalCase: true, Draft: true}
	cliPath := filepath.Join(dir, "kharo")
	cmd("go", "build", "-o", cliPath, "../../cmd/kharo")
	submit := exec.CommandContext(ctx, cliPath, "research", "QBIM", "--discover", "--case", "--draft", "--key", req.Key)
	submit.Env = []string{"RESEARCH_URL=" + httpd.URL, "RESEARCH_TOKEN=" + token}
	b, e := submit.Output()
	check(e)
	var j rs.Status
	check(json.Unmarshal(b, &j))
	id := j.ID
	started := false
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	defer func() {
		stop()
		if started {
			<-done
		}
	}()
	archived := false
	caseRun := false
	restarted := false
	worker := *s
	for range 48 {
		session, e := s.Queue.Get(ctx, id)
		check(e)
		t.Log(session.Phase, session.State, session.Reason)
		if session.State == "succeeded" {
			break
		}
		if session.Reason != "" {
			t.Fatal("unexpected block", session.Reason)
		}
		if session.Phase == "intake" && !started {
			started = true
			client.Close()
			go func() {
				done <- discovery.RunSearch(run, &ds, provider{}, nil, discovery.NewResultFilter(provider{}), l, l)
			}()
			deadline := time.Now().Add(10 * time.Second)
			for {
				var n int
				check(core.QueryRow(ctx, "SELECT count(*) FROM discovery_search_queries WHERE result ? 'kept'").Scan(&n))
				if n == 3 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("search timeout")
				}
				time.Sleep(100 * time.Millisecond)
			}
			intake := postgres.NewDiscoveredStore(core)
			d, ok, e := intake.EnqueuePending(ctx, 7)
			check(e)
			if !ok {
				t.Fatal("missing intake")
			}
			raw := postgres.NewRawPostStore(core)
			published := time.Now().AddDate(0, 0, -30)
			p := domain.RawPost{ID: d.RawID, URL: d.URL, Title: "QBIM", PostedAt: &published}
			check(core.QueryRow(ctx, "SELECT domain_id,revision,claim_id FROM raw_posts WHERE id=$1", p.ID).Scan(&p.DomainID, &p.Revision, &p.ClaimID))
			const quote = "QBIM samarbetar med United Spaces"
			archived, e = raw.ArchiveResearch(ctx, p, quote, researchstore.Hash([]byte(strings.ToLower(quote))), json.RawMessage(`{"kind":"announcement","relations":[{"from":"QBIM","type":"partners_with","to":"United Spaces","quote":"QBIM samarbetar med United Spaces"},{"from":"Eva Ek","type":"board_member_of","to":"QBIM","quote":"Eva Ek, ledamot, QBIM"}]}`))
			check(e)
		}
		if session.Phase == "case" && rs.Describe(session).CaseID != "" && !caseRun {
			_, e = cases.Next(ctx)
			check(e)
			caseRun = true
		}
		if session.Phase == "upload" && !restarted {
			restarted = true
			client.Close()
			// Reopen the durable queue and backend after staging, before publication.
			newDB, err := market.Open(ctx, dsn)
			check(err)
			defer newDB.Close()
			other, err := researchstore.New(researchstore.Config{Backend: "fs", Root: dir + "/objects"})
			check(err)
			defer other.Close()
			worker = rs.Server{Queue: market.Sessions{DB: newDB}, Store: mirror{other, fixtureS3(t)}, Tools: client, Discover: true, Cases: true, Profiles: profile, Runner: runner, Limit: 1}
			pending, err := worker.Queue.Artifacts(ctx, id, true)
			check(err)
			if len(pending) != 3 {
				t.Fatal("missing staged output")
			}
			a := pending[0]
			// Simulate a completed PUT whose acknowledgement never arrived.
			check(other.Put(ctx, researchstore.Key(id, a.Kind, a.Digest), a.Bytes))
		}
		check(worker.Next(ctx))
	}
	b, e = cli.Call(ctx, "submit", researchhttp.Target{}, &req)
	check(e)
	check(json.Unmarshal(b, &j))
	if !restarted || !archived || !caseRun || runner.calls != 1 || j.ID != id || j.State != "succeeded" || len(j.Jobs) != 3 || len(j.Reviews) != 0 || j.Counts["verified"] != 1 {
		t.Fatalf("%s", b)
	}
	if slices.Contains(j.Gaps, "restricted_history") {
		t.Errorf("gaps = %v", j.Gaps)
	}
	a, z := mcp.NewInMemoryTransports()
	ss, e := cli.MCP().Connect(ctx, a, nil)
	check(e)
	defer ss.Close()
	cs, e := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, z, nil)
	check(e)
	defer cs.Close()
	result, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_research_result", Arguments: map[string]string{"id": id}})
	check(e)
	if result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "manifest") {
		t.Fatal(result)
	}
	files, e := s.Queue.Artifacts(ctx, id, false)
	check(e)
	chunk, e := cli.Call(ctx, "artifact", researchhttp.Target{ID: id, Artifact: "manifest"}, nil)
	check(e)
	var decoded struct {
		Base64 []byte
		SHA256 string
	}
	check(json.Unmarshal(chunk, &decoded))
	if researchstore.Hash(decoded.Base64) != decoded.SHA256 {
		t.Fatal("wrong download hash")
	}
	if len(files) != 4 {
		t.Fatal(files)
	}
	for _, a := range files {
		b, e = store.Open(ctx, researchstore.Key(id, a.Kind, a.Digest))
		check(e)
		if a.Kind == "input" && !strings.Contains(string(b), `"version":"session-v1"`) {
			t.Error("input artifact is not session-v1")
		}
		if a.Kind == "evidence" {
			var snapshot map[string]json.RawMessage
			check(json.Unmarshal(b, &snapshot))
			var paths []domain.CasePath
			check(json.Unmarshal(snapshot["paths"], &paths))
			if len(paths) != 1 {
				t.Fatalf("expected one verified path, got %s", snapshot["paths"])
			}
			var decisions []domain.Decision
			check(json.Unmarshal(snapshot["decisions-000"], &decisions))
			if len(decisions) != 2 {
				t.Fatalf("expected two decisions, got %s", snapshot["decisions-000"])
			}
		}
		if a.Kind == "evidence" && (!strings.Contains(string(b), "United Spaces") || !strings.Contains(string(b), `"revenues":123`)) {
			t.Fatal("missing fixture evidence")
		}
		// Through the real MCP binary: a history page states its total.
		if a.Kind == "evidence" && !strings.Contains(string(b), `"total":1`) {
			t.Error("history without a total")
		}
	}

	// Reuse the same three Core jobs without spending another launch.
	req.Key = "qbim-step2-b"
	req.Draft = false
	req.LocalCase = false
	j2, e := s.Submit(ctx, req)
	check(e)
	client.Close()
	for range 48 {
		check(s.Next(ctx))
		j2, e = s.Queue.Get(ctx, j2.ID)
		check(e)
		if j2.State == "succeeded" {
			break
		}
		if j2.Reason != "" {
			t.Fatal(j2.Reason)
		}
	}
	summary := rs.Describe(j2)
	if j2.State != "succeeded" || runner.calls != 1 || summary.Counts["reused"] != 2 || len(summary.Jobs) != 3 {
		t.Fatal(summary)
	}
	for i, job := range summary.Jobs {
		if job.ID != j.Jobs[i].ID {
			t.Fatal("job changed")
		}
	}
}
