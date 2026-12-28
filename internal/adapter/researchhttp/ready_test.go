package researchhttp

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

	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	"github.com/dagulv/kharoborathus/internal/adapter/researchtools"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/market"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
)

func TestReadyFollowsTheCoreSession(t *testing.T) {
	ctx := t.Context()
	db, err := market.Open(ctx, dbtest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := t.TempDir()
	store, err := researchstore.New(researchstore.Config{Backend: "fs", Root: filepath.Join(dir, "objects")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bin, duck := filepath.Join(dir, "mcp"), filepath.Join(dir, "fixture.duckdb")
	if b, err := exec.CommandContext(ctx, "go", "build", "-o", bin, "../../../cmd/mcp").CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	if err := os.WriteFile(duck, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Zero hangs until the client gives up.
	var code atomic.Int32
	stop := make(chan struct{})
	defer close(stop)
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c := int(code.Load()); c != 0 {
			w.WriteHeader(c)
			return
		}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer core.Close()
	tools := &researchtools.Client{Path: bin, API: core.URL, Duck: duck, Session: "test"}
	defer tools.Close()
	if err := tools.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	h := API{Server: &rs.Server{Queue: market.Sessions{DB: db}, Store: store, Tools: tools}, Token: strings.Repeat("X", 32)}.Handler()
	ready := func(name string, want int) {
		t.Helper()
		start := time.Now()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))
		if took := time.Since(start); w.Code != want || took >= 5*time.Second {
			t.Errorf("%s: got %d after %s, want %d within five seconds", name, w.Code, took, want)
		}
	}
	code.Store(200)
	ready("valid session", 204)
	code.Store(401)
	ready("expired session", 503)
	code.Store(200)
	ready("renewed session", 204)
	code.Store(0)
	ready("Core hangs", 204)
	core.Close()
	ready("Core is down", 204)
}
