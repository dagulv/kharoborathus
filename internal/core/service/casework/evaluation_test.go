package casework

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/migrations"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

func evaluate(t *testing.T, s *Service, key string, r domain.CaseRequest) *domain.CaseSnapshot {
	t.Helper()
	ctx := t.Context()
	id, e := s.Enqueue(ctx, key, r)
	if e != nil {
		t.Fatal(e)
	}
	if ok, e := s.Next(ctx); !ok || e != nil {
		t.Fatal(ok, e)
	}
	got, e := s.Read(ctx, id)
	if e != nil || got.Status != "finished" || got.Result == nil {
		t.Fatal(e, got)
	}
	return got.Result
}
func TestCaseEvaluation(t *testing.T) {
	t.Run("fresh", func(t *testing.T) { evaluateCase(t, local(t)) })
	t.Run("upgrade", func(t *testing.T) {
		ctx := t.Context()
		dsn := dbtest.Empty(t)
		logger := slog.New(slog.DiscardHandler)
		if err := migrations.MigrateTo(ctx, dsn, logger, 12); err != nil {
			t.Fatal(err)
		}
		db, err := database.NewDatabase(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		s := localOn(t, db)
		if err = migrations.Migrate(ctx, dsn, logger); err != nil {
			t.Fatal(err)
		}
		evaluateCase(t, s)
	})
}
func evaluateCase(t *testing.T, s *Service) {
	ctx := t.Context()
	db := s.Store.DB
	req, _ := Parse(north(t), s.Now())
	exec := func(sql string, args ...any) {
		if _, e := db.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`UPDATE sources SET enabled=true;
 INSERT INTO entities(key,name,kind,status) VALUES('buyer','Buyer','company','active'),('parent','Parent','company','active'),('chief','Chief','person','active');
 UPDATE posts SET content='North Mill and Buyer confirmed a supply agreement.';
 INSERT INTO posts(source_id,domain_id,url,lang,title,short_content,content)
 SELECT p.source_id,p.domain_id,'https://copy.example/'||x,CASE WHEN x='D' THEN 'sv' ELSE 'en' END,'t','',
 CASE WHEN x='D' THEN 'Buyer förnekar att bolaget har avtal med North Mill.' ELSE p.content END
 FROM posts p CROSS JOIN unnest(ARRAY['C1','C2','D']) x;
 INSERT INTO post_entities(post_id,entity) SELECT id,'north_mill' FROM posts ON CONFLICT DO NOTHING`)
	var release, denial string
	if e := db.QueryRow(ctx, `SELECT (SELECT id FROM posts WHERE url LIKE '%/p'),(SELECT id FROM posts WHERE lang='sv')`).Scan(&release, &denial); e != nil {
		t.Fatal(e)
	}
	for post, g := range map[string]string{release: "issuer", denial: "customer"} {
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return postgres.SetCaseOrigin(ctx, tx, "post", post, g, g, "dated original") }); err != nil {
			t.Fatal(err)
		}
	}
	gold := map[string]bool{release: true, denial: true}
	score := func(snap *domain.CaseSnapshot) int {
		found := map[string]bool{}
		for _, q := range snap.Questions {
			if q.Key == "contracts" {
				for _, e := range snap.Evidence {
					if slices.Contains(q.EvidenceIDs, e.ID) && gold[e.PostID] {
						found[e.PostID] = true
					}
				}
			}
		}
		return len(found)
	}
	start := time.Now()
	baseline := evaluate(t, s, "text", req)
	elapsed := time.Since(start)
	exec(`INSERT INTO edge_assertions(from_id,to_id,type,post_id,post_revision,body_digest,source_id,trusted,quote,statement,published_at,recorded_at)
 SELECT a.id,b.id,'supplies',p.id,p.raw_revision,encode(sha256(convert_to(content,'UTF8')),'hex'),source_id,true,content,
 CASE WHEN lang='sv' THEN 'deny' ELSE 'assert' END,now(),now() FROM posts p CROSS JOIN entities a CROSS JOIN entities b
 WHERE a.key='north_mill' AND b.key='buyer'`)
	start = time.Now()
	graph := evaluate(t, s, "graph", req)
	t.Logf("text recall@10 %d/2 (%s), graph %d/2 (%s), limits=%v", score(baseline), elapsed, score(graph), time.Since(start), graph.Limits)
	if score(baseline) != 2 || score(graph) != 2 || len(graph.Paths) != 0 || len(graph.Limits) > 0 {
		t.Fatal("retrieval")
	}
	for _, q := range graph.Questions {
		if q.Key == "contracts" && (q.Status != "contested" || q.SupportOrigins != 1 || q.ChallengeOrigins != 1 || len(q.Conflicts) != 4) {
			t.Fatal(q)
		}
	}
	replay := evaluate(t, s, "again", req)
	if graph.Fingerprint != replay.Fingerprint {
		t.Fatal("replay changed")
	}
	exec("UPDATE edge_assertions SET superseded_at=clock_timestamp() WHERE statement='deny'")
	revised := evaluate(t, s, "resolved", req)
	if len(revised.Paths) != 1 {
		t.Fatal(revised.Paths)
	}
}
func TestEffectiveMatrix(t *testing.T) {
	date := func(v string) time.Time { d, _ := time.Parse(time.DateOnly, "2026-"+v); return d }
	jan, mar, apr := date("01-01"), date("03-01"), date("04-01")
	f := family("a", "b", "owns", jan)
	j := f.Facts[0]
	j.ValidFrom = &jan
	j.Props = map[string]any{"percent": 40.0}
	m := j
	m.ID = "m"
	m.Statement = "change"
	m.RecordedAt = mar
	m.PublishedAt = mar
	m.ValidFrom = &mar
	m.SupersededAt = &apr
	m.Props = map[string]any{"percent": 55.0}
	a := m
	a.ID = "a"
	a.SupersededAt = nil
	a.RecordedAt = apr
	a.Props = map[string]any{"percent": 52.0}
	f.Facts = []domain.Assertion{j, m, a}
	for i, tc := range []struct {
		k    time.Time
		v    string
		want float64
	}{{mar, "02-28", 40}, {mar, "03-01", 55}, {apr, "03-01", 52}} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			snap := domain.CaseSnapshot{KnownAt: tc.k, ValidAt: "2026-" + tc.v}
			snap.Evidence = project(f, &snap)
			if err := Verify(&snap); err != nil {
				t.Fatal(err)
			}
			for _, e := range snap.Evidence {
				if e.Kind == "occurrence" && e.Props["percent"] == tc.want {
					return
				}
			}
			t.Fatal(snap.Evidence)
		})
	}
}
