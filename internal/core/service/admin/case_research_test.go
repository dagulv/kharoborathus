package admin

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/auth"
	"github.com/dagulv/kharoborathus/internal/core/service/casework"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

func TestCaseRoutes(t *testing.T) {
	db := dbtest.New(t)
	ctx := t.Context()
	if _, e := db.Exec(ctx, "INSERT INTO entities(key,name,kind) VALUES('north_mill','North Mill','company')"); e != nil {
		t.Fatal(e)
	}
	s := &casework.Service{Now: time.Now, Store: postgres.CaseStore{DB: db}}
	mux := http.NewServeMux()
	Routes(mux, nil, Stores{Cases: s}, slog.Default())
	const base = "/admin/case-research"
	for _, path := range []string{"", "/a", "/a/paths", "/a/cancel"} {
		method := "GET"
		if path == "" || path == "/a/cancel" {
			method = "POST"
		}
		if do(auth.RequireSession(nil, slog.Default(), mux), method, base+path, "").Code != 401 {
			t.Fatal(path)
		}
	}
	req := httptest.NewRequest("POST", base, strings.NewReader(`{"company":"north_mill","debate":"d","driver":"x","countercase":"c","falsifier":"f"}`))
	req.Header.Set("Idempotency-Key", "sample")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	var got struct{ ID string }
	if e := json.Unmarshal(w.Body.Bytes(), &got); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Next(ctx); e != nil {
		t.Fatal(e)
	}
	w = do(mux, "GET", base+"/"+got.ID, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "finished") || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatal(w.Code, w.Body)
	}
	if do(mux, "GET", base+"/"+got.ID+"?cursor=fake", "").Code != 400 {
		t.Fatal("cursor")
	}
}
func TestCasePages(t *testing.T) {
	snap := domain.CaseSnapshot{Evidence: make([]domain.CaseEvidence, 26)}
	page := snap
	token, err := casePage("a", "", &page)
	if err != nil || token == "" || len(page.Evidence) != 25 {
		t.Fatal(token, err)
	}
	if _, err = casePage("b", token, &snap); err == nil {
		t.Fatal("cross-run cursor")
	}
	if token, err = casePage("a", token, &snap); err != nil || token != "" || len(snap.Evidence) != 1 {
		t.Fatal(token, err)
	}
}
