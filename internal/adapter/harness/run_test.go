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
