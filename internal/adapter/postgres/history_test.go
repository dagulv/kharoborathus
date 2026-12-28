package postgres_test

import (
	"slices"
	"testing"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

func TestResearchTarget(t *testing.T) {
	const (
		origin = "https://mfn.se/beq/a/qbim"
		site   = "https://qbim.example/press"
	)
	ctx := t.Context()
	db := dbtest.New(t)
	s := postgres.NewRawPostStore(db)
	ds := discovery.NewStore(db)

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := func(sql string, args ...any) (out string) {
		t.Helper()
		if err := db.QueryRow(ctx, sql, args...).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	domainID := id(`INSERT INTO domains (base_url) VALUES ('https://a.example') RETURNING id`)
	sourceID := id(`INSERT INTO sources (domain_id, adapter, url) VALUES ($1, 'rss', 'https://a.example/feed') RETURNING id`, domainID)
	parent := id(`INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content)
 VALUES ($1, 'https://a.example/from', 'sv', $2, 't', 's', 'c') RETURNING id`, sourceID, domainID)

	// A discovery post kept by an approved job, optionally found in a post.
	link := func(company string, instrument int64, query, url, fromPost string) string {
		t.Helper()
		job, err := ds.QueueResearch(ctx, discovery.Approval{Company: company, Instrument: instrument, Lang: "sv", Query: query})
		if err != nil {
			t.Fatal(err)
		}
		if err := ds.SaveResults(ctx, job, []discovery.SearchResult{{URL: url}}); err != nil {
			t.Fatal(err)
		}
		if _, err := ds.SaveKept(ctx, discovery.SearchItem{ID: job, FromPostID: fromPost}, []int{0}, []string{url}); err != nil {
			t.Fatal(err)
		}
		return id(`SELECT id FROM discovery_posts WHERE url=$1`, url)
	}

	check := func(t *testing.T, discoveryID, company string, list bool, origins ...string) {
		t.Helper()
		got, err := s.ResearchTarget(ctx, discoveryID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Company != company || got.List != list || !slices.Equal(got.Origins, origins) {
			t.Errorf("got %+v, want company %q list %v origins %v", got, company, list, origins)
		}
	}

	list := link("qbim", 2592, origin, origin+"/release", "")
	ordinary := link("qbim", 2592, "QBIM AB nyemission", "https://b.example/news", "")
	unlisted := link("third", 3, "Third AB", "https://b.example/third", "")
	otherInstrument := link("qbim", 1, "QBIM AB rapport", "https://b.example/instrument", "")
	child := link("qbim", 2592, "QBIM AB emission", "https://b.example/child", parent)

	// A query without a research key is not operator approved, even with an address.
	unapproved := id(`INSERT INTO discovery_search_queries(normalized_entity,action,query)
 VALUES ('qbim','depth','https://mfn.se/beq/a/qbim/unapproved') RETURNING id`)
	unapprovedLink := id(`INSERT INTO discovery_posts (url, discovery_search_query_id) VALUES ('https://b.example/unapproved', $1) RETURNING id`, unapproved)

	t.Run("no registry", func(t *testing.T) {
		check(t, list, "qbim", true)
		check(t, ordinary, "qbim", false)
	})

	exec(`INSERT INTO research_registry(digest,snapshot,expires_at) VALUES('fixture',
 '{"Observed":"2026-12-01T00:00:00Z","MaxAgeDays":30,"Issuers":[
 {"company":"qbim","name":"QBIM AB","ticker":"QBIM","instrument":2592,"Origins":["https://mfn.se/beq/a/qbim","https://qbim.example/press"]},
 {"company":"other","name":"Other AB","ticker":"OTHR","instrument":1,"Origins":["https://mfn.se/beq/a/other"]}]}',
 now()+interval '1 day')`)

	t.Run("list job", func(t *testing.T) { check(t, list, "qbim", true, origin, site) })
	t.Run("ordinary search", func(t *testing.T) { check(t, ordinary, "qbim", false, origin, site) })
	t.Run("company not in registry", func(t *testing.T) { check(t, unlisted, "third", false) })
	t.Run("other issuer's instrument", func(t *testing.T) { check(t, otherInstrument, "qbim", false) })
	t.Run("post with a parent", func(t *testing.T) { check(t, child, "", false) })
	t.Run("unapproved query", func(t *testing.T) { check(t, unapprovedLink, "", false) })
	t.Run("unknown post", func(t *testing.T) { check(t, "00000000-0000-0000-0000-000000000000", "", false) })

	t.Run("inactive registry", func(t *testing.T) {
		exec(`UPDATE research_registry SET active=false`)
		check(t, list, "qbim", true)
		exec(`UPDATE research_registry SET active=true`)
	})

	t.Run("expired registry", func(t *testing.T) {
		exec(`UPDATE research_registry SET expires_at=now()-interval '1 second'`)
		check(t, list, "qbim", true)
		exec(`UPDATE research_registry SET expires_at=now()+interval '1 day'`)
	})

	t.Run("blocked company", func(t *testing.T) {
		exec(`INSERT INTO entities(key,name,kind,status,enabled) VALUES ('qbim','QBIM','company','active',false)`)
		// Still a list, so it is never published. Nothing else is supplied.
		check(t, list, "", true)
		check(t, ordinary, "", false)
		check(t, child, "", false)
	})
}
