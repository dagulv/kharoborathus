package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/auth"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

const decisionsPath = "/admin/research/decisions"

func TestDecisionRoute(t *testing.T) {
	mux, db := newMux(t)
	ctx := t.Context()
	entities := postgres.NewEntityStore(db)
	if err := entities.ImportRegistry(ctx, []byte(`{"observed":"`+time.Now().UTC().Format(time.RFC3339)+`","maxAgeDays":7,"issuers":[{"company":"lyktexempel","name":"Lyktexempel AB","ticker":"LYKT","instrument":910001,"isin":"SE0000001018","orgnr":"559900-0014","registryUrl":"https://registry.example/lykt"}]}`)); err != nil {
		t.Fatal(err)
	}
	const issuer = `{"company":"lyktexempel","instrument":910001,"isin":"SE0000001018","ticker":"LYKT","source":"fixture"}`
	read := func(method, path, body string, to any) {
		t.Helper()
		w := do(mux, method, path, body)
		if w.Code != 200 {
			t.Fatal(path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), to); err != nil {
			t.Fatal(path, err, w.Body)
		}
	}

	var identity []domain.Decision
	read("POST", "/admin/research/evaluate_company", issuer, &identity)
	if len(identity) != 1 || identity[0].Outcome != "verified" {
		t.Fatal(identity)
	}
	for _, q := range []string{
		`INSERT INTO domains(base_url) VALUES('https://d1.example')`,
		`INSERT INTO discovery_search_queries(normalized_entity,action,query,research_key,instrument_id,research_lang) VALUES('lyktexempel','depth','LYKT','fixture',910001,'sv')`,
		`INSERT INTO raw_posts(url,domain_id,lang,status) SELECT 'https://d1.example/release',id,'sv','rejected' FROM domains`,
		`INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,q.id,r.domain_id,r.url,'Release',now()-interval '1 day','LYKT',repeat('a',64),
 jsonb_build_object('relations',(SELECT jsonb_agg(jsonb_build_object('from','LYKT','to','Partner '||n,'type','partners_with','quote','LYKT samarbetar med Partner '||n)) FROM generate_series(1,3) n))
 FROM raw_posts r CROSS JOIN discovery_search_queries q`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, reused := range []int{0, 3} {
		var got map[string]int
		read("POST", "/admin/research/evaluate_relations", issuer, &got)
		if !maps.Equal(got, map[string]int{"total": 3, "reused": reused}) {
			t.Fatal(got)
		}
	}

	var all, rest []domain.Decision
	read("GET", decisionsPath+"?instrument=910001", "", &all)
	if len(all) != 3 {
		t.Fatal(all)
	}
	read("GET", decisionsPath+"?instrument=910001&after="+all[0].ID, "", &rest)
	if len(rest) != 2 || rest[0] != all[1] || rest[1] != all[2] {
		t.Fatal(rest)
	}
	for _, query := range []string{"?instrument=910001&after=" + all[2].ID, "?instrument=910002"} {
		w := do(mux, "GET", decisionsPath+query, "")
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal(query, w.Code, w.Body, w.Header())
		}
	}
}

// The reply hides why an evaluation failed, so the log has to say it.
func TestEvaluationFailureLogged(t *testing.T) {
	const (
		cookie   = "session-cookie-marker"
		key      = "bearer-key-marker"
		document = "document-text-marker"
	)
	for name, c := range map[string]struct{ company, breaks string }{
		"refused":        {"not a company key", `SELECT 1`},
		"database error": {"lyktexempel", `ALTER TABLE research_registry RENAME TO research_registry_gone`},
	} {
		in := domain.Evaluation{Company: c.company, DirectoryIdentity: domain.DirectoryIdentity{Instrument: 910001, ISIN: "SE0000001018", Ticker: "LYKT", Source: "fixture"}}
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range []string{"evaluate_company", "evaluate_relations"} {
			t.Run(name+"/"+op, func(t *testing.T) {
				db := dbtest.New(t)
				for _, q := range []string{
					`INSERT INTO domains(base_url) VALUES('https://d1.example')`,
					`INSERT INTO discovery_search_queries(normalized_entity,action,query,research_key,instrument_id,research_lang) VALUES('lyktexempel','depth','LYKT','fixture',910001,'sv')`,
					`INSERT INTO raw_posts(url,domain_id,lang,status) SELECT 'https://d1.example/release',id,'sv','rejected' FROM domains`,
					`INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,q.id,r.domain_id,r.url,'` + document + `',now()-interval '1 day','` + document + `',repeat('a',64),
 '{"relations":[{"from":"LYKT","to":"Partner 1","type":"partners_with","quote":"` + document + `"}]}' FROM raw_posts r CROSS JOIN discovery_search_queries q`,
					c.breaks,
				} {
					if _, err := db.Exec(t.Context(), q); err != nil {
						t.Fatal(err)
					}
				}
				entities := postgres.NewEntityStore(db)
				_, cause := entities.Evaluate(t.Context(), in, domain.RegistryIssuer{}, false)
				if op == "evaluate_relations" {
					_, cause = entities.EvaluateRelations(t.Context(), in, domain.RegistryIssuer{})
				}
				if cause == nil {
					t.Fatal("the evaluation works")
				}

				var logs bytes.Buffer
				mux := http.NewServeMux()
				evaluationRoutes(mux, Stores{Entities: &entities}, slog.New(slog.NewJSONHandler(&logs, nil)))
				req := httptest.NewRequest("POST", "/admin/research/"+op, bytes.NewReader(body))
				req.AddCookie(&http.Cookie{Name: "session", Value: cookie})
				req.Header.Set("Authorization", "Bearer "+key)
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)

				if w.Code != 409 || w.Body.String() != "evaluation unavailable\n" {
					t.Errorf("reply %d %q", w.Code, w.Body)
				}
				lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
				if len(lines) != 1 || lines[0] == "" {
					t.Fatalf("logged %q, want one line", logs.String())
				}
				var record map[string]any
				if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
					t.Fatal(err)
				}
				if record["level"] != "ERROR" {
					t.Errorf("level %v, want ERROR", record["level"])
				}
				for _, want := range []string{op, "910001", cause.Error()} {
					found := false
					for _, v := range record {
						if n, ok := v.(float64); ok {
							v = strconv.FormatFloat(n, 'f', -1, 64)
						}
						found = found || strings.Contains(fmt.Sprint(v), want)
					}
					if !found {
						t.Errorf("logged %s, want %q", lines[0], want)
					}
				}
				for _, private := range []string{cookie, key, document} {
					if strings.Contains(logs.String(), private) {
						t.Errorf("the log holds %q: %s", private, lines[0])
					}
				}
			})
		}
	}
}

func TestDecisionRouteRefuses(t *testing.T) {
	mux, _ := newMux(t)
	const id = "00000000-0000-4000-8000-000000000001"
	if w := do(auth.RequireSession(nil, slog.New(slog.DiscardHandler), mux), "GET", decisionsPath+"?instrument=910001", ""); w.Code != 401 {
		t.Error("without a session", w.Code)
	}
	for _, query := range []string{
		"", "?instrument=", "?instrument=abc", "?instrument=1.5", "?instrument=0", "?instrument=-1", "?instrument=99999999999999999999", "?after=" + id,
		"?instrument=910001&after=abc", "?instrument=910001&after=" + id[1:], "?instrument=910001&after=" + id + "0", "?instrument=910001&after=urn:uuid:" + id,
	} {
		if w := do(mux, "GET", decisionsPath+query, ""); w.Code != 400 {
			t.Errorf("%q: %d %s", query, w.Code, w.Body)
		}
	}
}
