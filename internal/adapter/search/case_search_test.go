package discovery

import (
	"context"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"log/slog"
	"testing"
	"time"
)

type caseFake struct{ calls int }

func (f *caseFake) Search(c context.Context, l *slog.Logger, q Query) ([]SearchResult, error) {
	f.calls++
	return []SearchResult{{URL: "https://other.example/report"}}, nil
}
func TestCaseReserve(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	p := seedPost(t, db, seed{Trusted: true})
	exec(t, db, "UPDATE ingestion_control SET paused=false;UPDATE provider_limits SET daily_limit=99,budget_micros=1000000;INSERT INTO entities(key,name,kind,status) VALUES('acme','Acme','company','active')")
	exec(t, db, "INSERT INTO post_entities(post_id,entity) VALUES($1,'acme')", p.ID)
	st := NewStore(db)
	fake := new(caseFake)
	cs := CaseSearch{Store: &st, Brave: fake, Now: time.Now}
	var r domain.CaseRun
	r.Generation = 1
	r.Round = 1
	r.Request.MaxQueries = 1
	task := domain.CaseTask{Key: "challenge", Lang: "sv", Window: "py"}
	for _, key := range []string{"a", "b"} {
		if err := db.QueryRow(ctx, `INSERT INTO case_runs(idem,fingerprint,company,request,policy,status,created_at,due,deadline,lease,generation,round) SELECT $1,'x',id,'{}','x','searching',now(),now(),now()+interval '10 minutes',now()+interval '2 minutes',1,1 FROM entities WHERE key='acme' RETURNING id,company`, key).Scan(&r.ID, &r.CompanyID); err != nil {
			t.Fatal(err)
		}
		if _, err := cs.Search(ctx, r, task); err != nil {
			t.Fatal(err)
		}
	}
	cs.Classifier = &fakeClassifier{scores: map[string]float64{"": 1}}
	for range 2 {
		if _, e := cs.Intake(ctx, r); e != nil {
			t.Fatal(e)
		}
	}
	var queued int
	if e := db.QueryRow(ctx, "SELECT count(*) FROM discovery_posts").Scan(&queued); e != nil || queued != 1 {
		t.Fatal(queued, e)
	}
	if n, e := st.SearchesLastDay(ctx); e != nil || n != 1 || fake.calls != 1 {
		t.Fatal(n, e, fake.calls)
	}
}
