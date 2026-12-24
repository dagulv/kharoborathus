package migrations_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/migrations"
	"github.com/jackc/pgx/v5"
)

func TestEdgesMigration(t *testing.T) {
	for _, start := range []int32{0, 11} {
		t.Run(map[int32]string{0: "fresh", 11: "upgrade"}[start], func(t *testing.T) {
			ctx := context.Background()
			dsn := dbtest.Empty(t)
			log := slog.New(slog.DiscardHandler)
			conn, err := pgx.Connect(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			exec := func(sql string) {
				t.Helper()
				if _, err := conn.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			seed := `INSERT INTO entities(key,name,kind) VALUES ('a','A','company'),('b','B','company');
 WITH d AS (INSERT INTO domains(base_url) VALUES('https://a.example') RETURNING id),
 s AS (INSERT INTO sources(domain_id,adapter,url) SELECT id,'rss','https://a.example/feed' FROM d RETURNING id,domain_id)
 INSERT INTO posts(source_id,domain_id,url,lang,title,short_content,content)
 SELECT id,domain_id,'https://a.example/article','en','t','s','c' FROM s`
			if start == 11 {
				if err := migrations.MigrateTo(ctx, dsn, log, start); err != nil {
					t.Fatal(err)
				}
				exec(seed)
			}
			if err := migrations.MigrateTo(ctx, dsn, log, 12); err != nil {
				t.Fatal(err)
			}
			if start == 0 {
				exec(seed)
			}
			exec(`INSERT INTO edges(from_entity,type,to_entity,relation_key,observed_at) VALUES
 ('a','sues','b','one',now()),('a','sues','b','two',now())`)
			exec(`INSERT INTO edge_assertions(edge_id,from_id,to_id,type,post_id,post_revision,body_digest,source_id,trusted,quote,statement,published_at,recorded_at)
 SELECT e.id,a.id,b.id,e.type,p.id,1,'digest',p.source_id,true,q,'assert',now(),now()
 FROM edges e JOIN entities a ON a.key=e.from_entity JOIN entities b ON b.key=e.to_entity
 CROSS JOIN posts p CROSS JOIN unnest(ARRAY['first','second']) q`)
			for _, sql := range []string{
				`UPDATE edges SET relation_key='one'`,
				`UPDATE edges SET from_entity=to_entity`,
				`UPDATE edges SET valid_from='2026-02-01', valid_to='2026-01-01'`,
				`UPDATE edge_assertions SET from_id=to_id`,
				`UPDATE edge_assertions SET superseded_at=recorded_at-interval '1 second'`,
				`INSERT INTO entity_identifiers(entity,scheme,value,source,valid_from,valid_to) VALUES('a','qid','Q1','registry',current_date,current_date)`,
			} {
				if _, err := conn.Exec(ctx, sql); err == nil {
					t.Errorf("accepted %s", sql)
				}
			}
			exec(`UPDATE edge_assertions SET superseded_at=now(),reason='withdrawn'; DELETE FROM edges; DELETE FROM entities WHERE key='a'`)
			if n := count(t, conn, `SELECT count(*) FROM edge_assertions WHERE edge_id IS NOT NULL AND superseded_at IS NOT NULL`); n != 4 {
				t.Fatalf("history count %d", n)
			}
		})
	}
}
