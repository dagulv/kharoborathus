package researchhttp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/market"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
)

func TestAPI(t *testing.T) {
	ctx := t.Context()
	db, e := market.Open(ctx, dbtest.Empty(t))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	p := rs.Profile{Company: "qbim", Ticker: "QBIM", Instrument: 2592, ISIN: "SE0025667009"}
	profiles, e := rs.Profiles([]rs.Profile{p})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = rs.Profiles([]rs.Profile{p, p}); e == nil {
		t.Fatal("ambiguous profile")
	}
	s := &rs.Server{Profiles: profiles, Queue: market.Sessions{DB: db}}
	token := strings.Repeat("X", 32)
	old := strings.Repeat("O", 32)
	h := API{Server: s, Token: token, Previous: old}.Handler()
	request := func(method, path, key, body string, code int) {
		t.Helper()
		r := httptest.NewRequest(method, root+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %d expected %d %s", path, w.Code, code, w.Body.String())
		}
	}
	request("POST", "", "", "{}", 401)
	request("POST", "", token, `{"company":"qbim","idempotencyKey":"q","extra":1}`, 400)
	request("POST", "", token, `{"company":"qbim","idempotencyKey":"q","draft":true}`, 403)
	request("POST", "", token, strings.Repeat(" ", 17000)+"{}", 400)
	request("POST", "", old, `{"company":"qbim","idempotencyKey":"q"}`, 202)
	j, e := s.Submit(ctx, rs.Request{Company: "qbim", Key: "q"})
	if e != nil {
		t.Fatal(e)
	}
	request("GET", "/"+j.ID+"/result", token, "", 409)
	request("GET", "/"+j.ID+"/artifacts/manifest", "bad", "", 401)
	request("POST", "/"+j.ID+"/cancel", token, "", 200)
	request("POST", "/"+j.ID+"/resume", token, "", 409)
	request("GET", "/bad", token, "", 400)
	metrics := httptest.NewRequest("GET", "/metrics", nil)
	metrics.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, metrics)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "scratchFreeBytes") {
		t.Fatal(w.Code, w.Body.String())
	}
	unknown := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, metrics)
		var got struct{ Unknown int }
		if e := json.Unmarshal(w.Body.Bytes(), &got); e != nil || got.Unknown != want {
			t.Errorf("unknown = %d, want %d: %v %s", got.Unknown, want, e, w.Body.String())
		}
	}
	unlaunched, e := s.Submit(ctx, rs.Request{Company: "qbim", Key: "unlaunched"})
	if e != nil {
		t.Fatal(e)
	}
	// A draft input that is too large leaves the gap without a launch.
	if _, e = db.Exec(ctx, `UPDATE research_sessions SET launched=(id=$1), progress='{"gaps":["draft_unavailable"]}'`, j.ID); e != nil {
		t.Fatal(e)
	}
	unknown(1)
	// Sessions blocked before the gap existed still count.
	if _, e = db.Exec(ctx, "UPDATE research_sessions SET reason='launch_unknown' WHERE id=$1", unlaunched.ID); e != nil {
		t.Fatal(e)
	}
	unknown(2)
	var visits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { visits++; http.Redirect(w, r, "/other", 302) }))
	defer srv.Close()
	c := Client{Base: srv.URL, Token: token}
	if _, e = c.Call(ctx, "status", Target{ID: j.ID}, nil); e == nil || visits != 1 {
		t.Fatal(e, visits)
	}
}
