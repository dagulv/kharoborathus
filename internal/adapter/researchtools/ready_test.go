package researchtools

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const session = "Zq-session-value"

// readyClient has a real worker child and an empty market file.
func readyClient(t *testing.T) *Client {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "mcp")
	if b, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../../cmd/mcp").CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	duck := filepath.Join(dir, "fixture.duckdb")
	if err := os.WriteFile(duck, nil, 0600); err != nil {
		t.Fatal(err)
	}
	return &Client{Path: bin, Duck: duck, Session: session}
}

func reply(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		w.Write([]byte("[]"))
	}
}

func TestReadySession(t *testing.T) {
	c := readyClient(t)
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer other.Close()
	stop := make(chan struct{})
	defer close(stop)
	wait := func(r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}
	for _, tc := range []struct {
		name    string
		core    http.HandlerFunc
		suffix  string
		down    bool
		busy    bool
		expired bool
	}{
		{name: "valid", core: reply(200)},
		{name: "expired", core: reply(401), expired: true},
		{name: "forbidden", core: reply(403), expired: true},
		{name: "expired, address ends in a slash", core: reply(401), suffix: "/", expired: true},
		{name: "server error", core: reply(500)},
		{name: "unavailable", core: reply(503)},
		{name: "missing route", core: reply(404)},
		{name: "redirect to another host", core: func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/login", 302) }},
		{name: "redirect to the same host", core: func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/login", 307) }},
		{name: "down", core: reply(401), down: true},
		{name: "hangs", core: func(_ http.ResponseWriter, r *http.Request) { wait(r) }},
		{name: "hangs in the body", core: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			wait(r)
		}},
		{name: "busy, valid", core: reply(200), busy: true},
		{name: "busy, expired", core: reply(401), busy: true, expired: true},
		{name: "busy, down", core: reply(401), busy: true, down: true},
		{name: "busy, hangs", core: func(_ http.ResponseWriter, r *http.Request) { wait(r) }, busy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var visits atomic.Int32
			core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				visits.Add(1)
				if r.Method != "GET" || r.URL.Path != "/admin/categories" || r.Header.Get("Cookie") != "session="+session {
					t.Errorf("unexpected Core request %s %s, has cookie %t", r.Method, r.URL.Path, r.Header.Get("Cookie") != "")
					w.WriteHeader(404)
					return
				}
				tc.core(w, r)
			}))
			defer core.Close()
			if tc.down {
				core.Close()
			}
			// A new client per case, so no case sees an earlier answer.
			client := &Client{Path: c.Path, Duck: c.Duck, Session: session, API: core.URL + tc.suffix}
			defer client.Close()
			// The child starts first, so only the check itself is timed.
			if err := client.Connect(t.Context()); err != nil {
				t.Fatal(err)
			}
			if tc.busy {
				client.mu.Lock()
			}
			start := time.Now()
			err := client.Ready(t.Context())
			took := time.Since(start)
			if tc.busy {
				client.mu.Unlock()
			}
			if took > 3*time.Second {
				t.Errorf("took %s, want at most two seconds for the check", took)
			}
			if !tc.down && visits.Load() != 1 {
				t.Errorf("Core got %d requests, want 1", visits.Load())
			}
			if !tc.expired {
				if err != nil {
					t.Errorf("got %v, want ready", err)
				}
				return
			}
			if err == nil {
				t.Fatal("an expired session is ready")
			}
			if !strings.Contains(strings.ToLower(err.Error()), "session") || strings.Contains(err.Error(), session) {
				t.Errorf("the error must name the session and not its value: %q", strings.ReplaceAll(err.Error(), session, "<value>"))
			}
		})
	}
	if leaked.Load() != 0 {
		t.Error("followed a redirect to another host")
	}
}

// A Core that answers, or is down, must not hide the other reasons for not being ready.
func TestReadyStillChecksTheWorker(t *testing.T) {
	c := readyClient(t)
	core := httptest.NewServer(reply(200))
	defer core.Close()
	down := httptest.NewServer(reply(200))
	down.Close()
	for _, api := range []string{core.URL, down.URL} {
		noFile := &Client{Path: c.Path, Duck: c.Duck + ".missing", Session: session, API: api}
		if err := noFile.Ready(t.Context()); err == nil {
			t.Error("ready without the market file")
		}
		noWorker := &Client{Path: c.Path + ".missing", Duck: c.Duck, Session: session, API: api}
		if err := noWorker.Ready(t.Context()); err == nil {
			t.Error("ready without the worker program")
		}
		noFile.Close()
		noWorker.Close()
	}
}
