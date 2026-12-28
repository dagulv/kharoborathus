package researchserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/market"
)

var seriesCutoff = time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)

func daysBefore(n int) string { return seriesCutoff.AddDate(0, 0, -n).Format(time.DateOnly) }

// stubPage mirrors the MCP series read. Rows must already be newest first.
func stubPage(rows []args, date string, q args, maxRows int) ([]args, error) {
	limit, _ := q["limit"].(float64)
	offset, _ := q["offset"].(float64)
	if q["instrument"] != float64(1) || limit < 0 || int(limit) > maxRows || offset < 0 || offset > 10000 {
		return nil, fmt.Errorf("invalid series %v", q)
	}
	if limit == 0 {
		limit = 10
	}
	through, _ := q["through"].(string)
	out := []args{}
	for _, r := range rows {
		d, _ := r[date].(string)
		if through == "" || d != "" && d <= through {
			out = append(out, r)
		}
	}
	from := min(int(offset), len(out))
	return out[from:min(from+int(limit), len(out))], nil
}

func marketStub(prices, insiders []args, reports map[string][]args) stubTools {
	return stubTools{
		"get_entity": func(args) (any, error) {
			return domain.PublicEntity{VerifiedIssuers: []domain.RegistryIssuer{{Instrument: 1, Ticker: "T", ISIN: "SE0000000001"}}}, nil
		},
		"get_prices":   func(q args) (any, error) { return stubPage(prices, "day", q, 100) },
		"get_insiders": func(q args) (any, error) { return stubPage(insiders, "verification_date", q, 50) },
		"get_fundamentals": func(a args) (any, error) {
			kind, _ := a["kind"].(string)
			if !slices.Contains([]string{"Quarter", "Year", "R12"}, kind) {
				return nil, fmt.Errorf("invalid kind %q", kind)
			}
			rows := reports[kind]
			if undated, _ := a["undated"].(bool); undated {
				rows = slices.DeleteFunc(slices.Clone(rows), func(r args) bool { return r["reported_on"] != nil })
			}
			q, _ := a["series"].(args)
			return stubPage(rows, "reported_on", q, 20)
		},
	}
}

func seriesWork(t *testing.T, tools Tools) *work {
	return &work{
		Server: &Server{Tools: tools},
		ctx:    t.Context(),
		j:      market.Session{Phase: "series", Created: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)},
		p:      Profile{Company: "t", Ticker: "T", ISIN: "SE0000000001", Instrument: 1},
		r:      Request{Cutoff: seriesCutoff.Format(time.DateOnly)},
		x:      progress{Evidence: map[string]json.RawMessage{}},
	}
}

var errPage = errors.New("page unavailable")

// runSeries restarts from the saved session and progress after every call.
func runSeries(t *testing.T, tools stubTools) *work {
	t.Helper()
	pages := 0
	counted := stubTools{}
	for op, f := range tools {
		counted[op] = f
		if op == "get_prices" || op == "get_insiders" {
			counted[op] = func(q args) (any, error) {
				pages++
				return f(q)
			}
		}
	}
	w := seriesWork(t, counted)
	for call := range 40 {
		if w.j.Phase != "series" {
			if w.j.Phase != "draft" {
				t.Fatalf("phase after series = %q, want draft", w.j.Phase)
			}
			return w
		}
		pages = 0
		if err := w.series(); err != nil && !errors.Is(err, errPage) {
			t.Fatal(err)
		}
		if pages > 1 {
			t.Fatalf("call %d read %d pages, want at most one", call, pages)
		}
		b, err := json.Marshal(w.x)
		if err != nil {
			t.Fatal(err)
		}
		next := seriesWork(t, counted)
		next.j = w.j
		next.x = progress{}
		if err = json.Unmarshal(b, &next.x); err != nil {
			t.Fatal(err)
		}
		if next.x.Evidence == nil {
			next.x.Evidence = map[string]json.RawMessage{}
		}
		w = next
	}
	t.Fatal("series did not finish")
	return nil
}

func savedDates(t *testing.T, w *work, prefix, field string) []string {
	t.Helper()
	var out []string
	for _, b := range w.rows(prefix) {
		var r map[string]any
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		d, _ := r[field].(string)
		out = append(out, d)
	}
	return out
}

func TestSeriesPages(t *testing.T) {
	prices := []args{{"day": "2026-10-05"}}
	var want []string
	for i := range 1300 {
		// Trading-day density: index 1256 is the day after the bound, 1257 the bound itself.
		n := i * 1453 / 1000
		if i == 1256 {
			n = 1825
		}
		prices = append(prices, args{"day": daysBefore(n)})
		if i < 1257 {
			want = append(want, daysBefore(n))
		}
	}
	tools := marketStub(prices, nil, nil)
	read := tools["get_prices"]
	calls, failed := 0, false
	tools["get_prices"] = func(q args) (any, error) {
		if q["offset"] == float64(100) && !failed {
			failed = true
			return nil, errPage
		}
		calls++
		return read(q)
	}
	w := runSeries(t, tools)

	got := savedDates(t, w, "get_prices", "day")
	if !slices.Equal(got, want) {
		t.Errorf("saved %d prices, want %d from %s back to %s", len(got), len(want), want[0], want[len(want)-1])
		if len(got) > 0 {
			t.Errorf("got %s back to %s", got[0], got[len(got)-1])
		}
	}
	if !failed {
		t.Error("the second page never failed")
	}
	// The 13th page is full and crosses the bound, so no 14th is needed.
	if calls != 13 {
		t.Errorf("price pages read = %d, want 13", calls)
	}
	for _, k := range []string{"get_prices-0000", "get_prices-0001", "get_prices-0012"} {
		if w.x.Evidence[k] == nil {
			t.Errorf("missing evidence %s", k)
		}
	}
}

func TestSeriesInsiders(t *testing.T) {
	var trades []args
	trade := func(n int) {
		trades = append(trades, args{"transaction_date": daysBefore(n), "verification_date": daysBefore(n)})
	}
	for i := range 74 {
		trade(i * 4)
	}
	trade(364)
	for _, n := range []int{365, 400, 500, 600, 700} {
		trade(n)
	}
	w := runSeries(t, marketStub(nil, trades, nil))

	got := savedDates(t, w, "get_insiders", "verification_date")
	if len(got) != 75 {
		t.Fatalf("saved %d trades, want 75", len(got))
	}
	if got[0] != "2026-10-02" || got[74] != "2025-10-03" {
		t.Errorf("saved trades from %s back to %s, want 2026-10-02 back to 2025-10-03", got[0], got[74])
	}
}

func TestSeriesGaps(t *testing.T) {
	report := func(n int) []args {
		var out []args
		for i := range n {
			out = append(out, args{"reported_on": daysBefore(i * 30)})
		}
		return out
	}
	quarter := report(40)
	for range 3 {
		quarter = append(quarter, args{"reported_on": nil})
	}
	// Exactly one full page of insiders.
	var trades []args
	for i := range 50 {
		trades = append(trades, args{"verification_date": daysBefore(i)})
	}
	w := runSeries(t, marketStub(nil, trades, map[string][]args{"Quarter": quarter, "Year": report(20)}))

	if n := len(w.rows("get_insiders")); n != 50 {
		t.Errorf("saved %d trades, want 50", n)
	}
	for _, g := range []string{"Quarter_older_rows_omitted", "R12_missing", "undated_reports_Quarter_3", "get_prices_missing"} {
		if !slices.Contains(w.x.Gaps, g) {
			t.Errorf("missing gap %s in %v", g, w.x.Gaps)
		}
	}
	for _, g := range w.x.Gaps {
		if g == "Year_older_rows_omitted" || g == "get_insiders_missing" || strings.HasSuffix(g, "_possibly_truncated") ||
			strings.HasPrefix(g, "undated_reports_") && g != "undated_reports_Quarter_3" {
			t.Errorf("unexpected gap %s", g)
		}
	}
	for _, kind := range []string{"Quarter", "Year"} {
		var rows []json.RawMessage
		if err := json.Unmarshal(w.x.Evidence[kind], &rows); err != nil || len(rows) != 20 {
			t.Errorf("evidence %s: %d rows, want 20 (%v)", kind, len(rows), err)
		}
	}
}
