package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	profile "github.com/dagulv/kharoborathus/agents/research"
)

// Exercise the pinned CLI with a local Messages API, never a provider key.
func TestHarnessMCP(t *testing.T) {
	t.Setenv("KHARO_DUCKDB", "")
	if os.Getenv("TEST_DSH") != "1" {
		t.Skip("requires dsh and kharo-mcp on PATH")
	}
	dsh, err := exec.LookPath("dsh")
	if err != nil {
		t.Fatal(err)
	}
	mcp, err := exec.LookPath("kharo-mcp")
	if err != nil {
		t.Fatal(err)
	}
	var called, verified atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/entities/cars" {
			called.Store(true)
			fmt.Fprint(w, `{"name":"Fixture Motors"}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var req struct{ Tools []struct{ Name string } }
		if err := json.Unmarshal(b, &req); err != nil {
			t.Error(err)
			return
		}
		for _, tool := range req.Tools {
			switch tool.Name {
			case "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource", "mcp__kharo__get_entity", "mcp__kharo__get_event", "mcp__kharo__get_post", "mcp__kharo__search_events", "mcp__kharo__search_posts", "mcp__kharo__search_entities", "mcp__kharo__list_categories", "mcp__kharo__get_edge", "mcp__kharo__list_changes":
			default:
				t.Errorf("unexpected tool %s", tool.Name)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(kind, fields string) {
			fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", kind, kind, fields)
		}
		emit("message_start", `,"message":{"id":"msg","type":"message","role":"assistant","model":"deepseek-flash","content":[],"usage":{"input_tokens":10,"output_tokens":0}}`)
		reason := "end_turn"
		if len(req.Tools) > 0 && !strings.Contains(string(b), "tool_result") {
			reason = "tool_use"
			emit("content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"abc","name":"mcp__kharo__get_entity","input":{}}`)
			emit("content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"id\":\"cars\"}"}`)
		} else {
			if strings.Contains(string(b), "Fixture Motors") {
				verified.Store(true)
			}
			emit("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
			emit("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"confirmed"}`)
		}
		emit("content_block_stop", `,"index":0`)
		emit("message_delta", `,"delta":{"stop_reason":"`+reason+`"},"usage":{"output_tokens":4}`)
		emit("message_stop", "")
	}))
	defer srv.Close()
	out, err := (Runner{DSH: dsh, MCP: mcp, API: srv.URL, Key: "mock"}).run(t.Context(), []byte("check cars"), srv.URL)
	if err != nil || !called.Load() || !verified.Load() || strings.TrimSpace(string(out)) != "confirmed" {
		t.Fatalf("called=%v verified=%v answer=%q err=%v", called.Load(), verified.Load(), out, err)
	}
}

func TestReadOnlyEnvironment(t *testing.T) {
	for _, name := range []string{"KHARO_DISCOVERY", "KHARO_LOCAL_CASES", "KHARO_ADMIN_SESSION", "MARKET_DATABASE_URL"} {
		t.Setenv(name, "private")
	}
	t.Setenv("KHARO_DUCKDB", "/fixture/market.duckdb")
	stub := t.TempDir() + "/dsh"
	if err := os.WriteFile(stub, []byte(`#!/bin/sh
set -e
test -z "$KHARO_DISCOVERY$KHARO_LOCAL_CASES$KHARO_ADMIN_SESSION$MARKET_DATABASE_URL"
test "$KHARO_DUCKDB" = /fixture/market.duckdb
test "$6" = read-only
cat
`), 0700); err != nil {
		t.Fatal(err)
	}
	out, err := (Runner{DSH: stub, MCP: "/fixture/mcp", API: "http://localhost", Key: "mock"}).Run(t.Context(), []byte("QBIM"))
	if err != nil || string(out) != "QBIM" {
		t.Fatal(string(out), err)
	}
}

func TestWorkerEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KHARO_ADMIN_SESSION", "private")
	t.Setenv("RESEARCH_TOKEN", "private")
	t.Setenv("MARKET_DATABASE_URL", "private")
	t.Setenv("RESEARCH_S3_ACCESS_KEY", "private")
	t.Setenv("KHARO_DUCKDB", "")
	write := func(name, body string) string {
		p := dir + "/" + name
		if err := os.WriteFile(p, []byte("#!/bin/sh\nset -e\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	child := write("fixture-mcp", `test -z "$DEEPSEEK_API_KEY$KHARO_ADMIN_SESSION$RESEARCH_TOKEN$MARKET_DATABASE_URL$RESEARCH_S3_ACCESS_KEY"
echo ok`)
	runner := Runner{Key: "fake", API: "http://127.0.0.1", MCP: child, DSH: write("fixture", `test -n "$DEEPSEEK_API_KEY"
test -z "$KHARO_ADMIN_SESSION$RESEARCH_TOKEN$MARKET_DATABASE_URL$RESEARCH_S3_ACCESS_KEY"
exec "$KHARO_MCP"`)}
	b, e := runner.Run(t.Context(), nil)
	if e != nil || string(b) != "ok\n" {
		t.Fatal(string(b), e)
	}
}

func TestHarnessNoTools(t *testing.T) {
	if os.Getenv("TEST_DSH") != "1" {
		t.Skip("requires dsh on PATH")
	}
	dsh, err := exec.LookPath("dsh")
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var req struct{ Tools []struct{ Name string } }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Tools) > 0 {
			t.Errorf("tools offered to model: %v", req.Tools)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(kind, fields string) {
			fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", kind, kind, fields)
		}
		emit("message_start", `,"message":{"id":"msg","type":"message","role":"assistant","model":"deepseek-flash","content":[],"usage":{"input_tokens":10,"output_tokens":0}}`)
		emit("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
		emit("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"confirmed"}`)
		emit("content_block_stop", `,"index":0`)
		emit("message_delta", `,"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}`)
		emit("message_stop", "")
	}))
	defer srv.Close()
	out, err := (Runner{DSH: dsh, Key: "mock", NoTools: true}).run(t.Context(), []byte("check cars"), srv.URL)
	if err != nil || requests.Load() == 0 || strings.TrimSpace(string(out)) != "confirmed" {
		t.Fatalf("requests=%d answer=%q err=%v", requests.Load(), out, err)
	}
}

func stubDSH(t *testing.T, body string) string {
	t.Helper()
	p := t.TempDir() + "/dsh"
	if err := os.WriteFile(p, []byte("#!/bin/sh\nset -e\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNoTools(t *testing.T) {
	for _, name := range []string{"KHARO_MCP", "KHARO_API"} {
		t.Setenv(name, "private")
	}
	t.Setenv("KHARO_DUCKDB", "/fixture/market.duckdb")
	stub := stubDSH(t, `if /usr/bin/env | grep -q '^KHARO_'; then exit 1; fi
test ! -e public-mcp
cat "$4"
`)
	for name, runner := range map[string]Runner{
		"without MCP and API":    {DSH: stub, Key: "mock", NoTools: true},
		"MCP and API are unused": {DSH: stub, Key: "mock", NoTools: true, MCP: "/fixture/mcp", API: "http://localhost"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := runner.Run(t.Context(), nil)
			if err != nil || strings.Contains(string(out), "dsh-mcp-client") || !strings.Contains(string(out), "id: tool-web") {
				t.Fatal(string(out), err)
			}
			if string(out) != string(profile.SessionPatch) {
				t.Fatalf("patch is not the session patch:\n%s", out)
			}
		})
	}
	if _, err := (Runner{DSH: stub, Key: "mock"}).Run(t.Context(), nil); err == nil {
		t.Fatal("tool mode accepted without MCP")
	}
}

// Every disabled tool in the tool profile must stay disabled here.
func TestSessionPatch(t *testing.T) {
	before, rest, inserted := strings.Cut(string(profile.Patch), "- insert:\n")
	_, after, disabled := strings.Cut(rest, "- id: tool-bash\n")
	if !inserted || !disabled {
		t.Fatal("unexpected tool profile layout")
	}
	if want := before + "- id: tool-bash\n" + after; string(profile.SessionPatch) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", profile.SessionPatch, want)
	}
}

func TestNoToolsProcess(t *testing.T) {
	for _, name := range []string{"KHARO_ADMIN_SESSION", "RESEARCH_TOKEN", "MARKET_DATABASE_URL"} {
		t.Setenv(name, "private")
	}
	stub := stubDSH(t, `test -z "$KHARO_ADMIN_SESSION$RESEARCH_TOKEN$MARKET_DATABASE_URL"
test "$DEEPSEEK_API_KEY" = mock
test "$6" = read-only
test "$8" = never
cat
`)
	for name, input := range map[string]string{"input": "QBIM", "empty input": ""} {
		t.Run(name, func(t *testing.T) {
			out, err := (Runner{DSH: stub, Key: "mock", NoTools: true}).Run(t.Context(), []byte(input))
			if err != nil || string(out) != input {
				t.Fatal(string(out), err)
			}
		})
	}
}

func TestNoToolsConfiguration(t *testing.T) {
	stub := stubDSH(t, "echo launched\n")
	for name, runner := range map[string]Runner{
		"missing key":  {DSH: stub, NoTools: true},
		"missing dsh":  {Key: "mock", NoTools: true},
		"relative dsh": {DSH: "dsh", Key: "mock", NoTools: true},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := runner.Run(t.Context(), nil)
			if err == nil || err.Error() != "missing Harness configuration" || len(out) != 0 {
				t.Fatal(string(out), err)
			}
		})
	}
}

func TestNoToolsFailures(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		size int
		ok   bool
	}{
		"output at limit":   {body: "head -c 65536 /dev/zero\n", size: 65536, ok: true},
		"output over limit": {body: "head -c 65537 /dev/zero\n"},
		"failed session":    {body: "echo partial\nexit 1\n"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := (Runner{DSH: stubDSH(t, c.body), Key: "mock", NoTools: true}).Run(t.Context(), nil)
			if (err == nil) != c.ok || len(out) != c.size {
				t.Fatal(len(out), err)
			}
		})
	}
}
