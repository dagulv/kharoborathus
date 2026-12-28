package admin

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

func TestHistoryOffset(t *testing.T) {
	db := dbtest.New(t)
	ds := discovery.NewStore(db)
	mux := http.NewServeMux()
	Routes(mux, nil, Stores{Discovery: &ds}, slog.New(slog.DiscardHandler))

	job, err := ds.QueueResearch(t.Context(), discovery.Approval{Instrument: 2592, Company: "qbim", Lang: "sv", Query: "QBIM"})
	if err != nil {
		t.Fatal(err)
	}
	// Eleven documents, so the second page holds one.
	for _, q := range []string{
		`INSERT INTO domains(base_url) VALUES('https://tradevenue.se') ON CONFLICT DO NOTHING`,
		`UPDATE discovery_search_queries SET result=jsonb_build_object('urls',(SELECT jsonb_agg('https://tradevenue.se/'||i) FROM generate_series(1,11) i))`,
		`WITH d AS (INSERT INTO discovery_posts(url,discovery_search_query_id)
  SELECT 'https://tradevenue.se/'||i,q.id FROM discovery_search_queries q, generate_series(1,11) i RETURNING id,url,discovery_search_query_id),
 r AS (INSERT INTO raw_posts(url,domain_id,lang,status,discovery_post_id)
  SELECT d.url,o.id,'sv','rejected',d.id FROM domains o, d WHERE o.base_url='https://tradevenue.se' RETURNING id,revision,url,domain_id,discovery_post_id)
 INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,d.discovery_search_query_id,r.domain_id,r.url,'QBIM',now()-interval '30 days','QBIM',repeat('a',64),'{}' FROM r JOIN d ON d.id=r.discovery_post_id`,
	} {
		if _, err := db.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	path := "/admin/discovery/" + job + "/history"

	for query, want := range map[string]int{"": 10, "?offset=0": 10, "?offset=1": 10, "?offset=10": 1, "?offset=11": 0, "?offset=1000": 0} {
		res := do(mux, "GET", path+query, "")
		var page struct {
			Total     int
			Documents []json.RawMessage
		}
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &page) != nil {
			t.Errorf("%q: status %d, body %.200s", query, res.Code, res.Body)
			continue
		}
		if len(page.Documents) != want || page.Total != 11 {
			t.Errorf("%q: %d documents, total %d, want %d and 11", query, len(page.Documents), page.Total, want)
		}
	}

	for _, offset := range []string{"-1", "1001", "abc", "1.5", "1e3", "10abc", "99999999999999999999"} {
		if got := do(mux, "GET", path+"?offset="+offset, "").Code; got != http.StatusBadRequest {
			t.Errorf("offset %s: status %d, want 400", offset, got)
		}
	}

	unknown := "/admin/discovery/00000000-0000-0000-0000-000000000000/history?offset=10"
	if got := do(mux, "GET", unknown, "").Code; got != http.StatusNotFound {
		t.Errorf("unknown job: status %d, want 404", got)
	}
}
