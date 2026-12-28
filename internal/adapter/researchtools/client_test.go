package researchtools

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestListDecisions(t *testing.T) {
	const id, reply = "00000000-0000-4000-8000-000000000001", `[{"id":"00000000-0000-4000-8000-000000000002"}]`
	code := 200
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/research/decisions" || r.URL.Query().Get("instrument") != "910001" || r.URL.Query().Get("after") != id {
			t.Error(r.URL)
		}
		w.WriteHeader(code)
		w.Write([]byte(reply))
	}))
	defer core.Close()
	dir := t.TempDir()
	bin := filepath.Join(dir, "mcp")
	if b, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../../cmd/mcp").CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	c := &Client{Path: bin, API: core.URL, Duck: filepath.Join(dir, "fixture.duckdb"), Session: "test"}
	defer c.Close()
	in := map[string]any{"instrument": 910001, "after": id}
	if got, err := c.Call(t.Context(), "list_decisions", in); err != nil || string(got) != reply {
		t.Fatal(string(got), err)
	}
	code = 500
	if got, err := c.Call(t.Context(), "list_decisions", in); err == nil {
		t.Fatal(string(got))
	}
}
