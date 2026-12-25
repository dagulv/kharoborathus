package researchstore

import (
	"github.com/google/uuid"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestStores(t *testing.T) {
	for _, backend := range []string{"fs", "s3"} {
		t.Run(backend, func(t *testing.T) {
			cfg := Config{Backend: backend, Root: t.TempDir() + "/objects"}
			if backend == "s3" {
				var mu sync.Mutex
				data := map[string][]byte{}
				srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					if !strings.HasPrefix(r.URL.Path, "/fixture/test/") || r.Header.Get("Authorization") == "" {
						t.Error("wrong scope")
					}
					if r.Method == "PUT" {
						data[r.URL.Path], _ = io.ReadAll(r.Body)
						return
					}
					b, ok := data[r.URL.Path]
					if !ok {
						w.WriteHeader(404)
						return
					}
					w.Write(b)
				}))
				defer srv.Close()
				cfg = Config{Backend: "s3", Endpoint: srv.URL, Region: "test", Bucket: "fixture", Prefix: "test", Access: "fixture", Secret: "fixture", HTTPClient: srv.Client()}
			}
			st, e := New(cfg)
			if e != nil {
				t.Fatal(e)
			}
			defer st.Close()
			b := []byte("sample")
			k := Key(uuid.NewString(), "draft", Hash(b))
			for range 2 {
				if e = st.Put(t.Context(), k, b); e != nil {
					t.Fatal(e)
				}
			}
			if st.Put(t.Context(), k, []byte("other")) == nil || st.Put(t.Context(), "../"+k, b) == nil {
				t.Fatal("unsafe put")
			}
			if got, e := st.Open(t.Context(), k); e != nil || string(got) != "sample" {
				t.Fatal(string(got), e)
			}
		})
	}
}

func TestIntegrity(t *testing.T) {
	dir := t.TempDir()
	st, e := New(Config{Backend: "fs", Root: dir + "/store"})
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	b := []byte("expected")
	id := uuid.NewString()
	k := Key(id, "manifest", Hash(b))
	ctx := t.Context()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := st.Put(ctx, k, b); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if e = st.root.WriteFile(k, []byte("corrupt"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = st.Open(ctx, k); e == nil {
		t.Fatal("served corrupt object")
	}
	if e = st.Put(ctx, k, b); e == nil {
		t.Fatal("silently overwrote corruption")
	}
	if e = st.Put(ctx, k, make([]byte, Limit+1)); e == nil {
		t.Fatal("oversized object")
	}
	escaped := uuid.NewString()
	if e = st.root.Symlink(dir, "v1/sessions/"+escaped); e != nil {
		t.Fatal(e)
	}
	if st.Put(ctx, Key(escaped, "manifest", Hash(b)), b) == nil {
		t.Fatal("symlink escape")
	}
	if _, e = New(Config{Backend: "s3", Endpoint: "http://example.test"}); e == nil {
		t.Fatal("plaintext object store")
	}
}
