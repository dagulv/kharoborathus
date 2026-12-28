package coreapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestListDecisions(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	code, reply, calls := 200, `[{"id":"`+id+`"}]`, 0
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/admin/research/decisions" || q.Get("instrument") != "910001" || q.Get("after") != id || r.Header.Get("Cookie") != "session=test" {
			t.Error(r.Method, r.URL, r.Header)
		}
		w.WriteHeader(code)
		w.Write([]byte(reply))
	}))
	defer core.Close()
	api, err := New(core.URL)
	if err != nil {
		t.Fatal(err)
	}
	read := func(session string) (string, error) {
		c, err := api.Research(session)
		if err != nil {
			t.Fatal(err)
		}
		b, err := c.Call(t.Context(), "list_decisions", "", url.Values{"instrument": {"910001"}, "after": {id}}, nil, "")
		return string(b), err
	}

	if got, err := read("test"); err != nil || got != reply {
		t.Fatal(got, err)
	}
	if got, err := read(""); err == nil || calls != 1 {
		t.Fatal("without a session", got, calls)
	}
	for _, code = range []int{400, 401, 500} {
		if got, err := read("test"); err == nil {
			t.Error(code, got)
		}
	}
	code, reply = 200, `["`+strings.Repeat("x", 128<<10)+`"]`
	if _, err := read("test"); err == nil {
		t.Error("oversized reply")
	}
}
