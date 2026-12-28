package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestHistoryOffset(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000001"
	var offsets []string
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/discovery/"+id+"/history" {
			t.Error("path", r.URL.Path)
		}
		offsets = append(offsets, r.URL.Query().Get("offset"))
		fmt.Fprint(w, `{"documents":[],"total":0}`)
	}))
	defer core.Close()
	c := connect(t, core.URL, Options{Session: "test"})

	for _, tc := range []struct {
		args string
		// Accepted query values. No offset and zero mean the same.
		want []string
	}{
		{`{"id":"` + id + `"}`, []string{"", "0"}},
		{`{"id":"` + id + `","offset":0}`, []string{"", "0"}},
		{`{"id":"` + id + `","offset":10}`, []string{"10"}},
		{`{"id":"` + id + `","offset":1000}`, []string{"1000"}},
	} {
		offsets = nil
		call(t, c, "get_history", tc.args, false)
		if len(offsets) != 1 || !slices.Contains(tc.want, offsets[0]) {
			t.Errorf("%s: Core got offsets %q, want %q", tc.args, offsets, tc.want)
		}
	}

	offsets = nil
	for _, offset := range []string{`-1`, `1001`, `1.5`, `"abc"`} {
		call(t, c, "get_history", `{"id":"`+id+`","offset":`+offset+`}`, true)
	}
	if len(offsets) != 0 {
		t.Errorf("a bad offset reached Core: %q", offsets)
	}
}
