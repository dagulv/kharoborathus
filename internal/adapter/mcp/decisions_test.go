package mcp

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestListDecisions(t *testing.T) {
	const id, reply = "00000000-0000-4000-8000-000000000001", `[{"id":"00000000-0000-4000-8000-000000000002"}]`
	code := 200
	var after []string
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/admin/research/decisions" || r.URL.Query().Get("instrument") != "910001" || r.Header.Get("Cookie") != "session=test" {
			t.Error(r.Method, r.URL)
		}
		after = append(after, r.URL.Query().Get("after"))
		w.WriteHeader(code)
		w.Write([]byte(reply))
	}))
	defer core.Close()
	c := connect(t, core.URL, Options{Worker: true, Session: "test", DuckDB: filepath.Join(t.TempDir(), "fixture.duckdb")})

	for args, want := range map[string]string{
		`{"instrument":910001}`:                      "",
		`{"instrument":910001,"after":""}`:           "",
		`{"instrument":910001,"after":"` + id + `"}`: id,
	} {
		after = nil
		if got := call(t, c, "list_decisions", args, false); got != reply || len(after) != 1 || after[0] != want {
			t.Error(args, got, after)
		}
	}

	after = nil
	for _, args := range []string{`{}`, `{"instrument":0}`, `{"instrument":-1}`, `{"instrument":"abc"}`} {
		call(t, c, "list_decisions", args, true)
	}
	if len(after) != 0 {
		t.Error("a bad instrument reached Core")
	}
	for _, code = range []int{400, 401, 500} {
		call(t, c, "list_decisions", `{"instrument":910001}`, true)
	}
}

func TestListDecisionsWorkerOnly(t *testing.T) {
	duck := filepath.Join(t.TempDir(), "fixture.duckdb")
	for name, o := range map[string]Options{
		"public":       {},
		"market":       {DuckDB: duck},
		"operator":     {Session: "test", DuckDB: duck, LocalCases: true, Discovery: true},
		"reviews":      {Session: "test", Reviews: true},
		"verification": {Session: "test", DuckDB: duck, Verification: true},
		"worker":       {Session: "test", DuckDB: duck, Worker: true},
	} {
		tools, err := connect(t, "http://127.0.0.1", o).ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tool := range tools.Tools {
			if tool.Name != "list_decisions" {
				continue
			}
			found = true
			if !tool.Annotations.ReadOnlyHint {
				t.Error("not marked as read-only")
			}
		}
		if found != o.Worker {
			t.Errorf("%s: registered %t", name, found)
		}
	}
}
