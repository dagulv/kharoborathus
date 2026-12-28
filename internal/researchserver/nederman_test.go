package researchserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	profile "github.com/dagulv/kharoborathus/agents/research"
	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	"github.com/dagulv/kharoborathus/internal/adapter/researchtools"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/market"
	"github.com/jackc/pgx/v5"
)

// realMarket passes the MCP bytes through untouched, so the model input has its
// production size. stubTools would compact them.
type realMarket struct {
	client *researchtools.Client
	core   stubTools
}

func (m realMarket) Call(ctx context.Context, op string, a any) (json.RawMessage, error) {
	switch op {
	case "find_instrument", "get_fundamentals", "get_prices", "get_insiders":
		return m.client.Call(ctx, op, a)
	}
	return m.core.Call(ctx, op, a)
}

type savingRunner struct{ inputs [][]byte }

func (r *savingRunner) Run(_ context.Context, b []byte) ([]byte, error) {
	r.inputs = append(r.inputs, slices.Clone(b))
	return nil, errors.New("no model in tests")
}

type nedermanReport struct {
	Year     int    `json:"fiscal_year"`
	Period   int    `json:"period"`
	Reported string `json:"reported_on"`
}

type nedermanPrice struct {
	Day   string  `json:"day"`
	Close float64 `json:"close"`
}

var isoDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)

// dates collects every date value by its path. observed_at is when we fetched
// the row, not when anything was published.
func dates(path string, v any, out map[string][]string) {
	switch v := v.(type) {
	case map[string]any:
		for k, item := range v {
			if k != "observed_at" {
				dates(path+"."+k, item, out)
			}
		}
	case []any:
		for _, item := range v {
			dates(path, item, out)
		}
	case string:
		if isoDate.MatchString(v) {
			out[path] = append(out[path], v[:10])
		}
	}
}

func TestNedermanCutoff(t *testing.T) {
	duck := os.Getenv("KHARO_TEST_DUCKDB")
	if duck == "" {
		t.Skip("requires KHARO_TEST_DUCKDB")
	}
	const (
		cutoff     = "2026-10-02"
		isin       = "SE0011204510"
		instrument = 152
	)
	ctx := t.Context()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "mcp")
	if b, e := exec.CommandContext(ctx, "go", "build", "-o", bin, "../../cmd/mcp").CombinedOutput(); e != nil {
		t.Fatalf("%s: %v", b, e)
	}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected Core request %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer core.Close()
	client := &researchtools.Client{Path: bin, API: core.URL, Duck: duck, Session: "test"}
	defer client.Close()
	check(client.Connect(ctx))

	approval := discovery.Approval{Instrument: instrument, Company: "nederman", Lang: "sv", Query: "Nederman"}
	tools := realMarket{client: client, core: stubTools{
		"get_entity": func(args) (any, error) {
			return domain.PublicEntity{VerifiedIssuers: []domain.RegistryIssuer{{Instrument: instrument, Ticker: "NMAN", ISIN: isin}}}, nil
		},
		"evaluate_company": func(args) (any, error) {
			return []domain.Decision{{ID: "identity", Outcome: "verified"}}, nil
		},
		"evaluate_relations": func(args) (any, error) { return domain.Evaluated{}, nil },
		"list_decisions":     func(args) (any, error) { return []domain.Decision{}, nil },
		"search_posts":       func(args) (any, error) { return []args{}, nil },
		"search_events":      func(args) (any, error) { return []args{}, nil },
		"list_discovery": func(args) (any, error) {
			return map[string]discovery.Approval{domain.CaseHash(approval): approval}, nil
		},
	}}
	profiles, e := Profiles([]Profile{{Company: "nederman", Ticker: "NMAN", ISIN: isin, Instrument: instrument, Queries: []string{"Nederman"}, Lang: "sv", AllowDraft: true}})
	check(e)
	db, e := market.Open(ctx, dbtest.Empty(t))
	check(e)
	defer db.Close()
	store, e := researchstore.New(researchstore.Config{Backend: "fs", Root: filepath.Join(dir, "objects")})
	check(e)
	defer store.Close()
	runner := &savingRunner{}
	s := Server{Queue: market.Sessions{DB: db}, Profiles: profiles, Store: store, Runner: runner, Tools: tools, Limit: 1}
	req := Request{Company: "nederman", Key: "nederman-cutoff", Draft: true, Cutoff: cutoff}
	j, e := s.Submit(ctx, req)
	check(e)
	for range 60 {
		e = s.Next(ctx)
		if errors.Is(e, pgx.ErrNoRows) {
			break
		}
		check(e)
		j, e = s.Queue.Get(ctx, j.ID)
		check(e)
		if j.Reason != "" {
			t.Fatalf("phase %q, state %q, reason %q", j.Phase, j.State, j.Reason)
		}
	}

	if j.State != "succeeded" || j.Manifest == "" {
		t.Fatalf("phase %q, state %q, manifest %q, want succeeded", j.Phase, j.State, j.Manifest)
	}
	gaps := Describe(j).Gaps
	t.Logf("gaps: %v", gaps)
	for _, g := range []string{"draft_unavailable", "provider_history_unavailable"} {
		if !slices.Contains(gaps, g) {
			t.Errorf("missing gap %s in %v", g, gaps)
		}
	}
	replay, e := s.Submit(ctx, req)
	check(e)
	if replay.ID != j.ID {
		t.Errorf("replay session %s, want %s", replay.ID, j.ID)
	}
	if e = s.Next(ctx); !errors.Is(e, pgx.ErrNoRows) {
		t.Errorf("work after success: %v", e)
	}
	if len(runner.inputs) != 1 || !j.Launched {
		t.Fatalf("%d runner calls, launched %t, want one launch", len(runner.inputs), j.Launched)
	}

	evidence := map[string]json.RawMessage{}
	files, e := s.Queue.Artifacts(ctx, j.ID, false)
	check(e)
	kinds := map[string]int{}
	for _, f := range files {
		kinds[f.Kind]++
		if f.Kind != "evidence" {
			continue
		}
		b, e := store.Open(ctx, researchstore.Key(j.ID, f.Kind, f.Digest))
		check(e)
		part := map[string]json.RawMessage{}
		check(json.Unmarshal(b, &part))
		maps.Copy(evidence, part)
	}
	if kinds["draft"] != 0 || kinds["input"] != 1 {
		t.Errorf("artifacts = %v, want one input and no draft", kinds)
	}

	var prices []nedermanPrice
	for i := 0; ; i++ {
		b, ok := evidence[fmt.Sprintf("get_prices-%04d", i)]
		if !ok {
			break
		}
		var page []nedermanPrice
		check(json.Unmarshal(b, &page))
		prices = append(prices, page...)
	}
	if len(prices) != 1257 {
		t.Errorf("saved %d prices, want 1257", len(prices))
	}
	if len(prices) == 0 {
		t.Fatal("no saved prices")
	}
	if prices[0] != (nedermanPrice{cutoff, 124.6}) {
		t.Errorf("latest price %+v, want %s close 124.6", prices[0], cutoff)
	}
	for _, p := range prices {
		if p.Day == "" || p.Day > cutoff {
			t.Errorf("price day %q after cutoff", p.Day)
		}
	}

	for _, kind := range []string{"Quarter", "Year", "R12"} {
		var rows []nedermanReport
		check(json.Unmarshal(evidence[kind], &rows))
		if len(rows) == 0 {
			t.Fatalf("no %s reports", kind)
		}
		newest := rows[0]
		for _, r := range rows {
			if r.Reported == "" || r.Reported > cutoff {
				t.Errorf("%s %d period %d reported %q after cutoff", kind, r.Year, r.Period, r.Reported)
			}
			if r.Year > newest.Year || r.Year == newest.Year && r.Period > newest.Period {
				newest = r
			}
		}
		if kind == "Quarter" && (newest.Year != 2026 || newest.Period != 2) {
			t.Errorf("newest quarter %d period %d, want 2026 period 2", newest.Year, newest.Period)
		}
	}

	// Without a bound Q3 exists, so the cutoff is what removed it.
	b, e := client.Call(ctx, "get_fundamentals", args{"series": args{"instrument": instrument, "limit": 4}, "kind": "Quarter"})
	check(e)
	var unbounded []nedermanReport
	check(json.Unmarshal(b, &unbounded))
	if !slices.Contains(unbounded, nedermanReport{Year: 2026, Period: 3, Reported: "2026-10-21"}) {
		t.Errorf("unbounded quarters %+v, want 2026 period 3 reported 2026-10-21", unbounded)
	}

	input := runner.inputs[0]
	t.Logf("model input: %d bytes", len(input))
	if len(input) > 96000 {
		t.Errorf("model input is %d bytes, want at most 96000", len(input))
	}
	data, ok := strings.CutPrefix(string(input), profile.Session)
	if !ok || !json.Valid([]byte(data)) {
		t.Fatalf("want the prompt followed by valid JSON, got %.300s", input)
	}
	var in map[string]any
	check(json.Unmarshal([]byte(data), &in))
	if in["cutoff"] != cutoff {
		t.Errorf("cutoff = %v, want %s", in["cutoff"], cutoff)
	}
	for _, field := range []string{"reports", "monthEndPrices", "latestPrice", "insiders"} {
		v, ok := in[field]
		if !ok || v == nil {
			t.Errorf("model input lacks %s", field)
			continue
		}
		found := map[string][]string{}
		dates(field, v, found)
		// Nederman has no insider rows.
		if len(found) == 0 && field != "insiders" {
			t.Errorf("no dates found in %s", field)
		}
		for path, ds := range found {
			if latest := slices.Max(ds); latest > cutoff {
				t.Errorf("%s has %s, after %s", path, latest, cutoff)
			}
		}
	}
	latest, _ := in["latestPrice"].(map[string]any)
	if latest["day"] != cutoff || latest["close"] != 124.6 {
		t.Errorf("latestPrice = %v, want %s close 124.6", latest, cutoff)
	}
}
