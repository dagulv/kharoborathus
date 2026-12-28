package migrations_test

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"testing"

	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/migrations"
	"github.com/jackc/pgx/v5"
)

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func count(t *testing.T, db querier, q string, args ...any) int {
	t.Helper()

	var n int
	if err := db.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("err count %q: %v", q, err)
	}

	return n
}

func TestSeed(t *testing.T) {
	ctx := context.Background()
	db := dbtest.Seeded(t)

	if n := count(t, db, `SELECT count(*) FROM categories WHERE enabled`); n != 18 {
		t.Errorf("enabled categories = %d, want 18", n)
	}

	if n := count(t, db, `SELECT count(*) FROM categories`); n != 18 {
		t.Errorf("categories = %d, want 18", n)
	}

	if n := count(t, db, `SELECT count(*) FROM categories c WHERE (SELECT count(*) FROM category_terms t WHERE t.key = c.key AND t.lang = 'sv') <> 1 OR (SELECT count(*) FROM category_terms t WHERE t.key = c.key AND t.lang = 'en') <> 1`); n != 0 {
		t.Errorf("categories without exactly one sv and en term = %d, want 0", n)
	}

	if n := count(t, db, `SELECT count(*) FROM tags WHERE status = 'active' AND enabled AND type = 'quality'`); n != 137 {
		t.Errorf("active enabled quality tags = %d, want 137", n)
	}

	if n := count(t, db, `SELECT count(*) FROM tags`); n != 137 {
		t.Errorf("tags = %d, want 137", n)
	}

	if n := count(t, db, `SELECT count(*) FROM tags k WHERE (SELECT count(*) FROM tag_terms t WHERE t.key = k.key AND t.lang = 'sv') <> 1 OR (SELECT count(*) FROM tag_terms t WHERE t.key = k.key AND t.lang = 'en') <> 1`); n != 0 {
		t.Errorf("tags without exactly one sv and en term = %d, want 0", n)
	}

	if n := count(t, db, `SELECT count(*) FROM tags k WHERE NOT EXISTS (SELECT 1 FROM category_tags ct WHERE ct.tag = k.key)`); n != 0 {
		t.Errorf("tags without category = %d, want 0", n)
	}

	rows, err := db.Query(ctx, `SELECT category FROM category_tags WHERE tag = 'batteries' ORDER BY category`)
	if err != nil {
		t.Fatalf("err query batteries: %v", err)
	}

	batteries, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("err scan batteries: %v", err)
	}

	if got := len(batteries); got != 3 || batteries[0] != "automotive" || batteries[1] != "energy" || batteries[2] != "industry" {
		t.Errorf("batteries categories = %v, want [automotive energy industry]", batteries)
	}

	var term string
	if err := db.QueryRow(ctx, `SELECT term FROM category_terms WHERE key = 'healthcare' AND lang = 'sv'`).Scan(&term); err != nil {
		t.Fatalf("err get healthcare term: %v", err)
	}

	if term != "hälsa och life science" {
		t.Errorf("healthcare sv = %q", term)
	}
}

func TestSeedExistingTags(t *testing.T) {
	ctx := context.Background()
	connString := dbtest.Empty(t)
	l := slog.New(slog.DiscardHandler)

	if err := migrations.MigrateTo(ctx, connString, l, 2); err != nil {
		t.Fatalf("err migrate to 2: %v", err)
	}

	conn, err := pgx.Connect(ctx, connString)
	if err != nil {
		t.Fatalf("err connect: %v", err)
	}
	defer conn.Close(ctx)

	for _, q := range []string{
		`INSERT INTO tags (key, status, enabled) VALUES ('dividend', 'proposed', false)`,
		`INSERT INTO tags (key, status) VALUES ('acquisition_deal', 'proposed')`,
		`INSERT INTO tag_aliases (alias, key) VALUES ('acquisition', 'acquisition_deal')`,
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatalf("err exec %q: %v", q, err)
		}
	}

	if err := migrations.MigrateTo(ctx, connString, l, 3); err != nil {
		t.Fatalf("err migrate to 3: %v", err)
	}

	if n := count(t, conn, `SELECT count(*) FROM tags WHERE key = 'dividend' AND status = 'active' AND NOT enabled`); n != 1 {
		t.Errorf("dividend not active and disabled")
	}

	if n := count(t, conn, `SELECT count(*) FROM tags WHERE key = 'acquisition'`); n != 0 {
		t.Errorf("alias acquisition became a tag")
	}

	if n := count(t, conn, `SELECT count(*) FROM tags WHERE key = 'acquisition_deal' AND status = 'active'`); n != 1 {
		t.Errorf("acquisition_deal not active")
	}

	if n := count(t, conn, `SELECT count(*) FROM category_tags WHERE tag = 'acquisition_deal' AND category = 'deals'`); n != 1 {
		t.Errorf("acquisition_deal not in deals")
	}

	if n := count(t, conn, `SELECT count(*) FROM tag_terms WHERE key = 'acquisition_deal' AND lang = 'sv' AND term = 'förvärv'`); n != 1 {
		t.Errorf("acquisition_deal sv term missing")
	}
}

func TestEntitiesBackfill(t *testing.T) {
	cases := map[string]struct {
		volvoPosts int
		volvo      string
	}{
		"two posts below the rule": {2, "proposed"},
		"three trusted domains":    {3, "active"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			connString := dbtest.Empty(t)
			l := slog.New(slog.DiscardHandler)

			if err := migrations.MigrateTo(ctx, connString, l, 3); err != nil {
				t.Fatalf("err migrate to 3: %v", err)
			}

			conn, err := pgx.Connect(ctx, connString)
			if err != nil {
				t.Fatalf("err connect: %v", err)
			}
			defer conn.Close(ctx)

			posts := make([]string, 3)
			for i := range posts {
				base := fmt.Sprintf("https://d%d.example", i)

				var domainID, sourceID string
				if err := conn.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ($1) RETURNING id`, base).Scan(&domainID); err != nil {
					t.Fatalf("err insert domain: %v", err)
				}

				if err := conn.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', $2, true) RETURNING id`, domainID, base+"/feed").Scan(&sourceID); err != nil {
					t.Fatalf("err insert source: %v", err)
				}

				if err := conn.QueryRow(ctx, `
					INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content)
					VALUES ($1, $2, 'sv', $3, 't', 's', 'c') RETURNING id
					`, sourceID, base+"/a", domainID).Scan(&posts[i]); err != nil {
					t.Fatalf("err insert post: %v", err)
				}
			}

			var volvo, ericsson string
			for _, q := range []struct {
				id     *string
				entity string
				query  string
			}{
				{&volvo, "volvo_cars", "Volvo Cars köper Northvolt"},
				{&ericsson, "ericsson", "Ericsson säljer enhet"},
			} {
				if err := conn.QueryRow(ctx, `INSERT INTO discovery_search_queries (normalized_entity, action, query) VALUES ($1, 'acquisition', $2) RETURNING id`, q.entity, q.query).Scan(q.id); err != nil {
					t.Fatalf("err insert query: %v", err)
				}
			}

			for i, post := range posts[:c.volvoPosts] {
				if _, err := conn.Exec(ctx, `INSERT INTO discovery_search_query_posts (query_id, post_id) VALUES ($1, $2)`, volvo, post); err != nil {
					t.Fatalf("err link volvo post %d: %v", i, err)
				}
			}

			if _, err := conn.Exec(ctx, `INSERT INTO discovery_search_query_posts (query_id, post_id) VALUES ($1, $2)`, ericsson, posts[0]); err != nil {
				t.Fatalf("err link ericsson post: %v", err)
			}

			if err := migrations.MigrateTo(ctx, connString, l, 4); err != nil {
				t.Fatalf("err migrate to 4: %v", err)
			}

			if n := count(t, conn, `SELECT count(*) FROM entities`); n != 2 {
				t.Errorf("entities = %d, want 2", n)
			}

			if n := count(t, conn, `SELECT count(*) FROM entities WHERE key = 'volvo_cars' AND name = 'Volvo Cars' AND kind = 'company' AND status = $1 AND enabled AND NOT focus`, c.volvo); n != 1 {
				t.Errorf("volvo_cars not company named Volvo Cars with status %s", c.volvo)
			}

			if n := count(t, conn, `SELECT count(*) FROM entities WHERE key = 'ericsson' AND name = 'Ericsson' AND status = 'proposed'`); n != 1 {
				t.Errorf("ericsson not proposed")
			}

			if n := count(t, conn, `SELECT count(*) FROM post_entities WHERE entity = 'volvo_cars'`); n != c.volvoPosts {
				t.Errorf("volvo_cars post_entities = %d, want %d", n, c.volvoPosts)
			}

			if n := count(t, conn, `SELECT count(*) FROM post_entities pe JOIN posts p ON p.id = pe.post_id WHERE pe.created_at = p.created_at`); n != c.volvoPosts+1 {
				t.Errorf("post_entities with post created_at = %d, want %d", n, c.volvoPosts+1)
			}

			if n := count(t, conn, `SELECT count(*) FROM entity_terms WHERE key = 'volvo_cars' AND lang = 'sv' AND term = 'Volvo Cars'`); n != 1 {
				t.Errorf("volvo_cars sv term missing")
			}

			if n := count(t, conn, `SELECT count(*) FROM entity_terms`); n != 2 {
				t.Errorf("entity_terms = %d, want 2", n)
			}
		})
	}
}

func TestFilesListsMigrations(t *testing.T) {
	files := migrations.Files()

	got, err := fs.Glob(files, "*.sql")
	if err != nil {
		t.Fatalf("err glob: %v", err)
	}

	want := []string{"001_init.sql", "002_post_trace.sql", "003_categories.sql", "004_entities.sql", "005_changes.sql", "006_urgency.sql", "007_relevance.sql", "008_events.sql", "009_article_flow.sql", "010_operations.sql", "011_editorial_review.sql", "012_edges.sql", "013_case_research.sql", "014_query_origin.sql", "015_research_documents.sql", "016_verified_research.sql", "017_research_decisions.sql", "018_known_releases.sql"}
	if !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}

	b, err := fs.ReadFile(files, "001_init.sql")
	if err != nil {
		t.Fatalf("err read 001_init.sql: %v", err)
	}

	if len(b) == 0 {
		t.Errorf("001_init.sql is empty")
	}
}

func TestFetchedAtBackfill(t *testing.T) {
	ctx := context.Background()
	connString := dbtest.Empty(t)
	l := slog.New(slog.DiscardHandler)

	if err := migrations.MigrateTo(ctx, connString, l, 4); err != nil {
		t.Fatalf("err migrate to 4: %v", err)
	}

	conn, err := pgx.Connect(ctx, connString)
	if err != nil {
		t.Fatalf("err connect: %v", err)
	}
	defer conn.Close(ctx)

	var domainID, sourceID string
	if err := conn.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ('https://f.example') RETURNING id`).Scan(&domainID); err != nil {
		t.Fatalf("err insert domain: %v", err)
	}

	if err := conn.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', 'https://f.example/feed', true) RETURNING id`, domainID).Scan(&sourceID); err != nil {
		t.Fatalf("err insert source: %v", err)
	}

	for _, q := range []struct {
		name  string
		query string
	}{
		{"raw post with content", `INSERT INTO raw_posts (source_id, url, lang, domain_id, content, created_at) VALUES ($1, 'https://f.example/fetched', 'sv', $2, '{"content": "c"}', '2026-01-02T00:00:00Z')`},
		{"post of it", `INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, created_at) VALUES ($1, 'https://f.example/fetched', 'sv', $2, 't', 's', 'c', '2026-01-03T00:00:00Z')`},
		{"raw post without content", `INSERT INTO raw_posts (source_id, url, lang, domain_id, created_at) VALUES ($1, 'https://f.example/empty', 'sv', $2, '2026-01-02T00:00:00Z')`},
		{"resynced raw post", `INSERT INTO raw_posts (source_id, url, lang, domain_id, content, created_at) VALUES ($1, 'https://f.example/resynced', 'sv', $2, '{"content": "c"}', '2026-01-09T00:00:00Z')`},
		{"post of the resynced one", `INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, created_at) VALUES ($1, 'https://f.example/resynced', 'sv', $2, 't', 's', 'c', '2026-01-04T00:00:00Z')`},
		{"post without raw post", `INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, created_at) VALUES ($1, 'https://f.example/orphan', 'sv', $2, 't', 's', 'c', '2026-01-05T00:00:00Z')`},
	} {
		if _, err := conn.Exec(ctx, q.query, sourceID, domainID); err != nil {
			t.Fatalf("err insert %s: %v", q.name, err)
		}
	}

	if _, err := conn.Exec(ctx, `INSERT INTO entities (key, name, kind) VALUES ('volvo_cars', 'Volvo Cars', 'company'), ('ericsson', 'Ericsson', 'company')`); err != nil {
		t.Fatalf("err insert entities: %v", err)
	}

	if err := migrations.MigrateTo(ctx, connString, l, 5); err != nil {
		t.Fatalf("err migrate to 5: %v", err)
	}

	cases := map[string]struct {
		query string
		want  int
	}{
		"post fetched at its raw post's content": {`SELECT count(*) FROM posts WHERE url = 'https://f.example/fetched' AND fetched_at = '2026-01-02T00:00:00Z'`, 1},
		"raw post fetched at its created_at":     {`SELECT count(*) FROM raw_posts WHERE url = 'https://f.example/fetched' AND fetched_at = '2026-01-02T00:00:00Z'`, 1},
		"raw post without content not fetched":   {`SELECT count(*) FROM raw_posts WHERE url = 'https://f.example/empty' AND fetched_at IS NULL`, 1},
		"resynced post keeps its earlier post":   {`SELECT count(*) FROM posts WHERE url = 'https://f.example/resynced' AND fetched_at = '2026-01-04T00:00:00Z'`, 1},
		"post without raw post keeps created_at": {`SELECT count(*) FROM posts WHERE url = 'https://f.example/orphan' AND fetched_at = '2026-01-05T00:00:00Z'`, 1},
		"every entity has an id":                 {`SELECT count(DISTINCT id) FROM entities`, 2},
	}

	for name, c := range cases {
		if n := count(t, conn, c.query); n != c.want {
			t.Errorf("%s: count = %d, want %d", name, n, c.want)
		}
	}
}

func TestArticleFlowUpgrade(t *testing.T) {
	ctx := context.Background()
	url := dbtest.Empty(t)
	l := slog.New(slog.DiscardHandler)
	if err := migrations.MigrateTo(ctx, url, l, 5); err != nil {
		t.Fatal(err)
	}
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err = c.Exec(ctx, `
 WITH d AS (INSERT INTO domains(base_url) VALUES('https://a.example') RETURNING id),
 s AS (INSERT INTO sources(domain_id,adapter,url) SELECT id,'rss','https://a.example/feed' FROM d RETURNING id,domain_id)
 INSERT INTO raw_posts(source_id,domain_id,url,status,content,retry_count)
 SELECT s.id,s.domain_id,u,st,'{}',n FROM s CROSS JOIN (VALUES
 ('current','failed',2),('retry','failed',1),('done','failed',10),('check','pending',0),('stale','accepted',0)) AS a(u,st,n);
 INSERT INTO posts(source_id,domain_id,url,lang,title,short_content,content,updated_at)
 SELECT source_id,domain_id,url,'sv','t','s','body',created_at+CASE WHEN url='current' THEN interval '1 minute' ELSE interval '-1 minute' END
 FROM raw_posts WHERE url IN ('current','stale')`); err != nil {
		t.Fatal(err)
	}
	if err = migrations.Migrate(ctx, url, l); err != nil {
		t.Fatal(err)
	}
	if n := count(t, c, `SELECT count(*) FROM raw_posts WHERE (url,status,retry_count) IN (('current','published',0),('retry','accepted',1),('done','failed',10),('check','extracted',0),('stale','accepted',0))`); n != 5 {
		t.Fatal("migrated statuses", n)
	}
	if n := count(t, c, `SELECT count(*) FROM posts WHERE (url,raw_revision) IN (('current',1),('stale',0))`); n != 2 {
		t.Fatal("post revisions", n)
	}
}
