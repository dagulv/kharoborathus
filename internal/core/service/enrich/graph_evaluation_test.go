package enrich

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	robot "github.com/dagulv/kharoborathus/internal/adapter/robot"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/config"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

func TestGraphEvaluationReplay(t *testing.T) {
	if path := os.Getenv("GRAPH_EVAL_REPLAY"); path != "" {
		evaluateGraph(t, path, nil)
		return
	}
	r := evaluateGraph(t, "testdata/graph.json", nil)
	if r.Gold != 6 || r.Extracted != 12 || r.RawMatched != 6 || r.Accepted != 5 || r.Matched != 5 || r.Projected != 4 ||
		r.Values != 5 || r.Drops["quote"] != 5 || r.Drops["cap"] != 1 || r.Drops["person_cap"] != 1 || r.PersonOverflow != 1 || r.RelationOverflow != 1 || r.Leaks != 0 || r.Unsupported != 0 {
		t.Fatalf("unexpected replay: %+v", r)
	}
}

func TestGraphEvaluationLive(t *testing.T) {
	if os.Getenv("GRAPH_EVAL_LIVE") != "1" {
		t.Skip("requires explicit consent to send the sample to DeepSeek")
	}
	f, err := os.OpenFile(os.Getenv("GRAPH_EVAL_OUTPUT"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	evaluateGraph(t, os.Getenv("GRAPH_EVAL_INPUT"), json.NewEncoder(f))
}

type evaluationSample struct {
	Lang, Title, Content string
	Published            time.Time
	Gold                 []domain.ExtractedRelation
	Replay               *answer
}

type evaluationUsage struct {
	Model                                                 string
	InputTokens, CachedTokens, OutputTokens, Milliseconds int64
	EstimatedMicroUSD                                     int64
}

type evaluationResult struct {
	Index           int
	Baseline, Graph evaluationUsage
	Ordinary        ordinaryAnswer
	Prediction      answer
	Claims          []domain.ValidatedAssertion
}

type evaluationTotals struct {
	Gold, Extracted, RawMatched, Accepted, Matched, Projected    int
	PersonOverflow, RelationOverflow, Leaks, Values, Unsupported int
	DateErrors, IdentityErrors, ValueErrors                      int
	Drops                                                        map[string]int
}

func evalCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func evaluationCall(ctx context.Context, env *config.Environment, p domain.Post, graph bool, out any) (evaluationUsage, error) {
	var usage evaluationUsage
	var log bytes.Buffer
	l := slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	llm, err := robot.NewDeepSeek(env, l, nil)
	if err != nil {
		return usage, err
	}
	system, prompt, err := promptsFor(p, nil, nil, nil, nil, graph)
	if err != nil {
		return usage, err
	}
	temp := 0.2
	start := time.Now()
	err = llm.Unmarshal(ctx, slog.New(slog.DiscardHandler), port.Request{System: system, Prompt: prompt, Temperature: &temp, Peak: true}, out)
	if err != nil {
		return usage, err
	}
	usage.Milliseconds = time.Since(start).Milliseconds()
	err = json.Unmarshal(log.Bytes(), &usage)
	// Match postgres.charge peak rates for reported usage. The adapter
	// reports cache reads but does not expose cache creation tokens.
	usage.EstimatedMicroUSD = (3*(usage.InputTokens+usage.CachedTokens) + 12*usage.OutputTokens + 9) / 10
	return usage, err
}

func evaluateGraph(t *testing.T, path string, out *json.Encoder) evaluationTotals {
	t.Helper()
	t.Setenv("TEST_POSTGRES_CONN", "")
	db := dbtest.New(t)
	data, err := os.ReadFile(path)
	evalCheck(t, err)
	var samples []evaluationSample
	evalCheck(t, json.Unmarshal(data, &samples))
	if len(samples) == 0 {
		t.Fatal("empty sample")
	}
	posts := make([]domain.Post, len(samples))
	results := make([]evaluationResult, len(samples))
	for i, s := range samples {
		if s.Published.IsZero() || s.Content == "" || s.Gold == nil || (s.Lang != "sv" && s.Lang != "en") {
			t.Fatalf("incomplete sample %d", i)
		}
		posts[i] = domain.Post{Lang: s.Lang, Title: s.Title, Content: s.Content, FetchedAt: s.Published}
		results[i].Index = i
		if out == nil {
			if s.Replay == nil {
				t.Fatalf("missing replay for sample %d", i)
			}
			results[i].Prediction = *s.Replay
		}
	}
	t.Logf("articles=%d baseline=%x graph=%x", len(samples), sha256.Sum256([]byte(systemPrompt)), sha256.Sum256([]byte(graphSystemPrompt)))
	var env *config.Environment
	if out != nil {
		env, err = config.Load(true)
		evalCheck(t, err)
		if env.DeepseekAPIKey == "" {
			t.Fatal("missing DeepSeek API key")
		}
	}
	totals := evaluationTotals{Drops: map[string]int{}}
	// Probe one pair before spending on the rest. Persist each batch, and
	// stop submitting after a whole batch fails.
	for start, width := 0, 1; start < len(posts); width = 4 {
		end := min(start+width, len(posts))
		failures := make([]error, end-start)
		var calls sync.WaitGroup
		if out != nil {
			for i := start; i < end; i++ {
				calls.Go(func() {
					r := &results[i]
					var err error
					r.Baseline, err = evaluationCall(t.Context(), env, posts[i], false, &r.Ordinary)
					if err == nil {
						r.Graph, err = evaluationCall(t.Context(), env, posts[i], true, &r.Prediction)
					}
					failures[i-start] = err
				})
			}
			calls.Wait()
		}
		completed := 0
		for i := start; i < end; i++ {
			if err := failures[i-start]; err != nil {
				t.Errorf("pair %d failed (%T)", i, err)
				continue
			}
			completed++
			r := &results[i]
			r.Claims = projectSample(t, db, posts[i], r.Prediction, &totals)
			if out != nil {
				evalCheck(t, out.Encode(r))
			}
			scoreSample(samples[i], *r, &totals)
		}
		if completed == 0 {
			break
		}
		start = end
	}
	t.Logf("raw precision=%d/%d recall=%d/%d", totals.RawMatched, totals.Extracted, totals.RawMatched, totals.Gold)
	t.Logf("%+v precision=%d/%d recall=%d/%d", totals, totals.Matched, totals.Accepted, totals.Matched, totals.Gold)
	var dirty bool
	evalCheck(t, db.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM posts) OR EXISTS(SELECT FROM changes)
 OR EXISTS(SELECT FROM entities) OR EXISTS(SELECT FROM edges) OR EXISTS(SELECT FROM edge_assertions)
 OR EXISTS(SELECT FROM discovery_posts) OR EXISTS(SELECT FROM discovery_search_queries)`).Scan(&dirty))
	if dirty {
		t.Fatal("evaluation wrote outside rollback")
	}
	if totals.Leaks+totals.Unsupported > 0 {
		t.Error("rollout blocked by privacy or projection support failure")
	}
	return totals
}

func projectSample(t *testing.T, db *database.Database, p domain.Post, a answer, r *evaluationTotals) []domain.ValidatedAssertion {
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	evalCheck(t, err)
	defer tx.Rollback(ctx)
	evalCheck(t, tx.QueryRow(ctx, `WITH d AS (INSERT INTO domains(base_url) VALUES ('https://eval.invalid') RETURNING id),
 s AS (INSERT INTO sources(domain_id,adapter,url,enabled) SELECT id,'rss','https://eval.invalid/feed',true FROM d RETURNING id,domain_id)
 INSERT INTO posts(source_id,domain_id,url,lang,title,short_content,content,fetched_at,raw_revision)
 SELECT id,domain_id,'https://eval.invalid/post',$1,$2,'',$3,$4,1 FROM s RETURNING id,source_id`, p.Lang, p.Title, p.Content, p.FetchedAt).Scan(&p.ID, &p.SourceID))
	store := postgres.NewEntityStore(db)
	linked, claims, err := store.LinkGraph(ctx, tx, p, true, p.Content, a.Entities, a.Relations)
	evalCheck(t, err)
	evalCheck(t, postgres.WriteEdges(ctx, tx, p, 1, true, claims))
	_, err = tx.Exec(ctx, "SET CONSTRAINTS ALL IMMEDIATE")
	evalCheck(t, err)
	var keys []string
	for _, e := range linked {
		keys = append(keys, e.Key)
	}
	var leaks, edges, values, bad int
	evalCheck(t, tx.QueryRow(ctx, `WITH private AS (SELECT id,key FROM entities WHERE kind='person'),
 refs AS (SELECT id::text ref FROM private UNION SELECT id::text FROM edges WHERE from_entity IN (SELECT key FROM private) OR to_entity IN (SELECT key FROM private)
 UNION SELECT id::text FROM edge_assertions WHERE from_id IN (SELECT id FROM private) OR to_id IN (SELECT id FROM private))
 SELECT (SELECT count(*) FROM changes c JOIN refs ON refs.ref=ANY(string_to_array(c.ref,':'))) +
 (SELECT count(*) FROM private WHERE key=ANY($1::text[])), (SELECT count(*) FROM edges)`, keys).Scan(&leaks, &edges))
	evalCheck(t, tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE a.id IS NULL OR position(a.quote in $1)=0 OR
 (a.props || jsonb_build_object('valid_from',a.valid_from,'valid_to',a.valid_to) ||
 CASE WHEN a.valid_to IS NULL AND (a.statement='end' OR a.props->>'stage'='cancelled'
 OR (a.props->>'stage'='completed' AND a.type IN ('acquires','invests_in')))
 THEN jsonb_build_object('valid_to',(a.published_at AT TIME ZONE 'UTC')::date,'to_precision','day')
 ELSE '{}'::jsonb END)->v.key IS DISTINCT FROM v.value)
 FROM edges e CROSS JOIN LATERAL jsonb_each(e.props || jsonb_strip_nulls(jsonb_build_object('valid_from',e.valid_from,'valid_to',e.valid_to))) v
 LEFT JOIN edge_assertions a ON a.id::text=e.support->>v.key AND a.edge_id=e.id AND a.superseded_at IS NULL`, p.Content).Scan(&values, &bad))
	r.Leaks += leaks
	r.Projected += edges
	r.Values += values
	r.Unsupported += bad
	return claims
}

func scoreSample(s evaluationSample, result evaluationResult, r *evaluationTotals) {
	a := result.Prediction
	r.Gold += len(s.Gold)
	r.Extracted += len(a.Relations)
	r.Accepted += len(result.Claims)
	people := 0
	cappedPeople := map[string]bool{}
	names := map[string]string{}
	for _, e := range a.Entities {
		key := discovery.TagKey(e.Key)
		if strings.EqualFold(strings.TrimSpace(e.Kind), "person") {
			people++
			if _, seen := cappedPeople[key]; !seen {
				cappedPeople[key] = people > 3
			}
		}
		for _, n := range []string{e.Name, e.Term, e.Key} {
			names[discovery.TagKey(n)] = key
		}
	}
	resolve := func(n string) string {
		k := discovery.TagKey(n)
		if names[k] != "" {
			return names[k]
		}
		return k
	}
	r.PersonOverflow += max(0, people-3)
	r.RelationOverflow += max(0, len(a.Relations)-8)
	// Classify observable rejection symptoms. LinkGraph returns only survivors.
	remaining := slices.Clone(result.Claims)
	// A fact may have several equally valid quotes. Score fields separately
	// from evidence, with one-to-one matching even for duplicate predictions.
	normalize := func(c domain.ExtractedRelation) domain.ExtractedRelation {
		c.From, c.To = domain.SortTwoWay(c.Type, resolve(c.From), resolve(c.To))
		c.Quote = ""
		if len(c.Props) == 0 {
			c.Props = nil
		}
		return c
	}
	rawGold := slices.Clone(s.Gold)
	for i, c := range rawGold {
		rawGold[i] = normalize(c)
	}
	for i, c := range a.Relations {
		candidate := normalize(c)
		if j := slices.IndexFunc(rawGold, func(g domain.ExtractedRelation) bool { return reflect.DeepEqual(g, candidate) }); j >= 0 {
			r.RawMatched++
			rawGold = slices.Delete(rawGold, j, j+1)
		}
		switch {
		case i >= 8:
			r.Drops["cap"]++
		case domain.EdgeTypes[c.Type].From == nil:
			r.Drops["type"]++
		case names[discovery.TagKey(c.From)] == "" || names[discovery.TagKey(c.To)] == "":
			r.Drops["endpoint"]++
		default:
			j := slices.IndexFunc(remaining, func(v domain.ValidatedAssertion) bool {
				return v.Type == c.Type && v.Statement == c.Statement && strings.EqualFold(strings.Join(strings.Fields(v.Quote), " "), strings.Join(strings.Fields(c.Quote), " "))
			})
			if j >= 0 {
				remaining = slices.Delete(remaining, j, j+1)
			} else if cappedPeople[resolve(c.From)] || cappedPeople[resolve(c.To)] {
				r.Drops["person_cap"]++
			} else if !strings.Contains(s.Content, c.Quote) {
				r.Drops["quote"]++
			} else {
				r.Drops["validation_or_resolution"]++
			}
		}
	}
	gold := slices.Clone(s.Gold)
	for _, v := range result.Claims {
		identity, date, value := false, false, false
		for i, g := range gold {
			if g.Type != v.Type {
				continue
			}
			f, to := domain.SortTwoWay(g.Type, resolve(g.From), resolve(g.To))
			if f != v.From || to != v.To {
				identity = true
				continue
			}
			if g.Statement != v.Statement || g.Qualifier != v.Qualifier {
				continue
			}
			props := domain.CleanProps(g.Type, g.Props)
			sameDate := func(raw, key string, got *time.Time) bool {
				if raw == "" {
					return got == nil
				}
				d, precision, ok := domain.ParseEdgeDate(raw)
				props[key] = precision
				return ok && got != nil && got.Equal(d) && v.Props[key] == precision
			}
			if !sameDate(g.FromDate, "from_precision", v.ValidFrom) || !sameDate(g.ToDate, "to_precision", v.ValidTo) {
				date = true
				continue
			}
			if !reflect.DeepEqual(props, v.Props) {
				value = true
				continue
			}
			r.Matched++
			gold = slices.Delete(gold, i, i+1)
			identity, date, value = false, false, false
			break
		}
		if value {
			r.ValueErrors++
		} else if date {
			r.DateErrors++
		} else if identity {
			r.IdentityErrors++
		}
	}
}

func TestGraphEvaluationScoring(t *testing.T) {
	g := domain.ExtractedRelation{From: "A", To: "B", Type: "owns", Statement: "assert", Quote: "A owns 40% of B since 2024.", FromDate: "2024", Props: map[string]any{"percent": 40.0}}
	at, _, _ := domain.ParseEdgeDate("2025")
	c, ok := g.Validate("a", "company", "b", "company", at)
	if !ok {
		t.Fatal("invalid scoring test claim")
	}
	wrongDate, wrongTarget, wrongValue := c, c, c
	wrongDate.ValidFrom = &at
	wrongTarget.To = "other"
	wrongValue.Props = map[string]any{"percent": 41.0, "from_precision": "year"}
	r := evaluationTotals{Drops: map[string]int{}}
	scoreSample(evaluationSample{Gold: []domain.ExtractedRelation{g}}, evaluationResult{Claims: []domain.ValidatedAssertion{wrongDate, wrongTarget, wrongValue, c, c}}, &r)
	if r.Matched != 1 || r.DateErrors != 1 || r.IdentityErrors != 1 || r.ValueErrors != 1 {
		t.Fatalf("incorrect score: %+v", r)
	}
}
