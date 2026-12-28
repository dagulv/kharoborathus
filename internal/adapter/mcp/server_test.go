package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/coreapi"
	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/core/service/admin"
	"github.com/dagulv/kharoborathus/internal/core/service/casework"
	"github.com/dagulv/kharoborathus/internal/core/service/entities"
	"github.com/dagulv/kharoborathus/internal/core/service/posts"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connect(t *testing.T, base string, o Options) *mcp.ClientSession {
	t.Helper()
	api, err := coreapi.New(base)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(api, o)
	if err != nil {
		t.Fatal(err)
	}
	a, b := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	c, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func call(t *testing.T, c *mcp.ClientSession, name, args string, wantError bool) string {
	t.Helper()
	r, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatal(err)
	}
	text := r.Content[0].(*mcp.TextContent).Text
	if r.IsError != wantError {
		t.Fatalf("%s: %s", name, text)
	}
	return text
}

func TestPublic(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/posts" || r.URL.Query().Get("search") != "QBIM & sales" || r.URL.Query().Get("limit") != "2" || r.Header.Get("Cookie") != "" {
			t.Error(r)
		}
		fmt.Fprint(w, "[]")
	}))
	defer h.Close()
	c := connect(t, h.URL, Options{})
	ts, err := c.ListTools(t.Context(), nil)
	if err != nil || len(ts.Tools) != 9 {
		t.Fatal(ts, err)
	}
	for _, tool := range ts.Tools {
		if !tool.Annotations.ReadOnlyHint {
			t.Error(tool.Name)
		}
	}
	call(t, c, "search_posts", `{"search":"QBIM & sales","limit":2}`, false)
	call(t, c, "search_posts", `{"search":"x","limit":11}`, true)
	call(t, c, "get_entity", `{"id":"../admin"}`, true)
	call(t, c, "get_edge", `{"id":"abc"}`, true)
	api, _ := coreapi.New("http://example.org")
	for _, o := range []Options{{Session: "secret"}, {LocalCases: true}, {Discovery: true}} {
		if _, err := New(api, o); err == nil {
			t.Fatal("unsafe options")
		}
	}
}

type provider struct{}

func (provider) Search(_ context.Context, _ *slog.Logger, q discovery.Query) ([]discovery.SearchResult, error) {
	if q.Freshness != "py" || q.Lang != "sv" || !strings.HasPrefix(q.Q, "QBIM ") {
		return nil, fmt.Errorf("query %v", q)
	}
	return []discovery.SearchResult{{URL: "https://mfn.se/example", Title: "QBIM"}, {URL: "https://mfn.se/example", Title: "QBIM"}}, nil
}
func (provider) Noul(context.Context, *slog.Logger, any, map[string]port.NoulQuestion) (map[string]float64, error) {
	return map[string]float64{"result": 1}, nil
}

func TestQueryOnly(t *testing.T) {
	db := dbtest.New(t)
	ctx := t.Context()
	ds := discovery.NewStore(db)
	cases := &casework.Service{Now: time.Now, Store: postgres.CaseStore{DB: db}}
	approvals := map[string]discovery.Approval{}
	for _, q := range []string{"QBIM AB Q-Sales delårsrapport tredje kvartalet 2026", "QBIM Crafoord Capital Partners riktad nyemission 2026", "QBIM AB Q-Sales tecknar avtal samarbete kund 2026"} {
		a := discovery.Approval{Company: "qbim", Lang: "sv", Instrument: 2592, Query: q}
		approvals[domain.CaseHash(a)] = a
	}
	mux := http.NewServeMux()
	l := slog.New(slog.DiscardHandler)
	es := postgres.NewEntityStore(db)
	ps := postgres.NewPostStore(db)
	entities.Routes(mux, &es, l)
	posts.Routes(mux, &ps, l)
	admin.Routes(mux, nil, admin.Stores{Cases: cases, Discovery: &ds, Approvals: approvals}, l)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/admin/") != (r.Header.Get("Cookie") == "session=test") {
			t.Error("wrong credential scope")
		}
		mux.ServeHTTP(w, r)
	}))
	defer h.Close()
	c := connect(t, h.URL, Options{Session: "test", LocalCases: true, Discovery: true})
	if got := call(t, c, "search_posts", `{"search":"QBIM"}`, false); strings.TrimSpace(got) != "[]" {
		t.Fatal(got)
	}
	list := call(t, c, "list_discovery", "{}", false)
	call(t, c, "queue_discovery", fmt.Sprintf(`{"key":"%s"}`, strings.Repeat("a", 64)), true)
	var ids []string
	for k := range approvals {
		if !strings.Contains(list, k) {
			t.Fatal(list)
		}
		arg := fmt.Sprintf(`{"key":"%s"}`, k)
		got := call(t, c, "queue_discovery", arg, false)
		if call(t, c, "queue_discovery", arg, false) != got {
			t.Fatal("duplicate job")
		}
		ids = append(ids, got)
	}
	ready, err := ds.ListUnfinished(ctx, 7, 10, false)
	if err != nil || len(ready) != 3 {
		t.Fatal(ready, err)
	}
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- discovery.RunSearch(run, &ds, provider{}, nil, discovery.NewResultFilter(provider{}), l, l)
	}()
	defer func() { stop(); <-done }()
	deadline := time.Now().Add(10 * time.Second)
	for _, id := range ids {
		for {
			got := call(t, c, "get_discovery", id, false)
			if strings.Contains(got, "filtered") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(got)
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	intake := postgres.NewDiscoveredStore(db)
	d, ok, err := intake.EnqueuePending(ctx, 7)
	if err != nil || !ok || d.FromPostID != "" || d.QueryID == "" || d.RawID == "" {
		t.Fatal(d, err)
	}
	raw := postgres.NewRawPostStore(db)
	if parent, err := raw.FromPost(ctx, d.ID); err != nil || parent != "" {
		t.Fatal(parent, err)
	}
	if _, ok, err = intake.EnqueuePending(ctx, 7); err != nil || ok {
		t.Fatal("duplicate", err)
	}
	for _, job := range ids {
		if got := call(t, c, "get_history", job, false); !strings.Contains(got, `"documents": []`) && !strings.Contains(got, `"documents":[]`) {
			t.Fatal(got)
		}
		if got := call(t, c, "get_discovery", job, false); !strings.Contains(got, d.RawID) {
			t.Fatal(got)
		}
	}
	var domainID string
	if err := db.QueryRow(ctx, "SELECT domain_id FROM raw_posts WHERE id=$1", d.RawID).Scan(&domainID); err != nil {
		t.Fatal(err)
	}
	sources := postgres.NewSourceStore(db)
	sourceID, err := sources.CreateProposed(ctx, domainID, "https://mfn.se", "")
	if err != nil {
		t.Fatal(err)
	}
	if trusted, err := ps.Trusted(ctx, sourceID); err != nil || trusted {
		t.Fatal("unexpected trust", trusted, err)
	}
	const request = `{"company":"qbim","idempotencyKey":"q1","debate":"growth","driver":"sales","countercase":"cost","falsifier":"churn"}`
	call(t, c, "start_case", request, true)
	// Only a separate company fixture permits local case creation.
	if _, err = db.Exec(ctx, "INSERT INTO entities(key,name,kind,status) VALUES('qbim','QBIM','company','active')"); err != nil {
		t.Fatal(err)
	}
	if got := call(t, c, "search_entities", `{"search":"QBIM"}`, false); !strings.Contains(got, "qbim") {
		t.Fatal(got)
	}
	if got := call(t, c, "search_entities", `{"search":"unrelated"}`, false); strings.Contains(got, "qbim") {
		t.Fatal(got)
	}
	id := call(t, c, "start_case", request, false)
	if _, err = cases.Next(ctx); err != nil {
		t.Fatal(err)
	}
	if got := call(t, c, "get_case", id, false); !strings.Contains(got, "finished") {
		t.Fatal(got)
	}
	call(t, c, "case_paths", id, false)
}

func TestDuckDB(t *testing.T) {
	if _, err := exec.LookPath("duckdb"); err != nil {
		t.Skip("DuckDB CLI unavailable")
	}
	path := filepath.Join(t.TempDir(), "fixture.duckdb")
	if b, err := exec.Command("duckdb", "-init", "/dev/null", path, `create table prices as select 2592 ins_id,'test' as source,now() observed_at,date '2026-12-23' as day,1 as open,1 as high,1 as low,1 as close,0 volume`).CombinedOutput(); err != nil {
		t.Fatal(string(b), err)
	}
	c := connect(t, "http://127.0.0.1", Options{DuckDB: path})
	if got := call(t, c, "get_prices", `{"instrument":2592,"through":"2026-12-22"}`, false); strings.TrimSpace(got) != "[]" {
		t.Fatal(got)
	}
	if got := call(t, c, "get_prices", `{"instrument":2592}`, false); !strings.Contains(got, "2026-12-23") {
		t.Fatal(got)
	}
	call(t, c, "get_prices", `{"instrument":2592,"through":"x' or true"}`, true)
	call(t, c, "get_fundamentals", `{"series":{"instrument":2592},"kind":"bad"}`, true)
}

func TestReportRows(t *testing.T) {
	if _, err := exec.LookPath("duckdb"); err != nil {
		t.Skip("DuckDB CLI unavailable")
	}
	path := filepath.Join(t.TempDir(), "fixture.duckdb")
	const fixture = `create table reports as select 162 ins_id,source,observed_at::date observed_at,kind,fiscal_year,period,
 null::date period_end,reported_on::date reported_on,'SEK' currency,revenues,0 operating_income,0 eps,0 free_cash_flow,0 net_debt,'{}' payload
 from (values
 ('Year',2023,5,'a','2026-01-01','2024-02-01',1),
 ('Year',2023,5,'b','2026-02-01','2024-02-01',2),
 ('Year',2024,5,'a','2026-01-01','2025-02-01',3),
 ('Year',2024,5,'b','2026-02-01','2026-11-01',4),
 ('Year',2025,5,'a','2026-01-01',null,5),
 ('Quarter',2024,1,'a','2026-01-01','2024-05-01',6),
 ('Quarter',2024,2,'a','2026-01-01','2024-08-01',7)
 ) t(kind,fiscal_year,period,source,observed_at,reported_on,revenues)`
	if b, err := exec.Command("duckdb", "-init", "/dev/null", path, fixture).CombinedOutput(); err != nil {
		t.Fatal(string(b), err)
	}
	c := connect(t, "http://127.0.0.1", Options{DuckDB: path})

	type row struct {
		Source     string `json:"source"`
		ObservedAt string `json:"observed_at"`
		Revenues   int    `json:"revenues"`
	}
	read := func(t *testing.T, args string) (rows []row, revenues []int) {
		t.Helper()
		if err := json.Unmarshal([]byte(call(t, c, "get_fundamentals", args, false)), &rows); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			revenues = append(revenues, r.Revenues)
		}
		return rows, revenues
	}

	for _, tc := range []struct {
		name, args string
		want       []int
	}{
		{"latest correction wins", `{"series":{"instrument":162},"kind":"Year"}`, []int{4, 2, 5}},
		{"later correction keeps earlier row", `{"series":{"instrument":162,"through":"2026-10-02"},"kind":"Year"}`, []int{3, 2}},
		{"undated only", `{"series":{"instrument":162},"kind":"Year","undated":true}`, []int{5}},
		{"periods stay apart", `{"series":{"instrument":162},"kind":"Quarter"}`, []int{7, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := read(t, tc.args); !slices.Equal(got, tc.want) {
				t.Fatalf("revenues %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("provenance kept", func(t *testing.T) {
		rows, _ := read(t, `{"series":{"instrument":162},"kind":"Year"}`)
		if len(rows) == 0 || rows[0].Source != "b" || rows[0].ObservedAt != "2026-02-01" {
			t.Fatal(rows)
		}
	})
}

func TestRateLimit(t *testing.T) {
	c := connect(t, "http://127.0.0.1", Options{})
	for i := 0; i < 60; i++ {
		call(t, c, "get_edge", `{"id":"invalid"}`, true)
	}
	if got := call(t, c, "get_edge", `{"id":"invalid"}`, true); !strings.Contains(got, "rate limit") {
		t.Fatal(got)
	}
}
