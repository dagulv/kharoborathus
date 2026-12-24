package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/lib/schedule"
	"github.com/invopop/jsonschema"
	"github.com/jackc/pgx/v5"
)

type fakeLLM struct {
	answer   any
	err      error
	schedule schedule.Schedule
	calls    int
	requests []port.Request
	prompt   string
	cancel   context.CancelFunc
	l        *slog.Logger
}

func (f *fakeLLM) Schedule() schedule.Schedule { return f.schedule }

func (f *fakeLLM) Prompt(context.Context, *slog.Logger, port.Request) (string, error) {
	return "", nil
}

func (f *fakeLLM) Unmarshal(_ context.Context, l *slog.Logger, req port.Request, out any) error {
	f.calls++
	if _, graph := out.(*answer); graph != strings.Contains(req.System, "relations:") {
		return errors.New("enrichment tool schema mismatch")
	}
	f.l = l
	f.requests = append(f.requests, req)
	f.prompt = req.Prompt

	if f.cancel != nil {
		f.cancel()
	}

	if f.err != nil {
		return f.err
	}

	b, err := json.Marshal(f.answer)
	if err != nil {
		return err
	}

	return json.Unmarshal(b, out)
}

var closed = schedule.Schedule{Closed: []schedule.Window{{
	Days: []time.Weekday{time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday},
	To:   24 * time.Hour,
}}}

const article = "Volvo Cars köper Northvolt. [Läs mer](https://news.example/a)"

var goodAnswer = ordinaryAnswer{
	Summary:  "Volvo Cars köper Northvolt.",
	Tags:     []postgres.Proposal{{Key: "New Factory", Term: "ny fabrik"}, {Key: "acquisition", Term: "förvärv"}},
	Events:   []discovery.Mention{{Entity: "Volvo Cars", Action: "takeover", Query: "Volvo Cars köper Northvolt"}},
	Entities: []postgres.ExtractedEntity{{Key: "Volvo Cars", Name: "Volvo Cars", Term: "volvo cars", Kind: "company"}},
}

type fixture struct {
	db  *database.Database
	s   *Service
	llm *fakeLLM
	jev *fakeClassifier

	rawPosts *postgres.RawPostStore
}

func setup(t *testing.T) fixture {
	db := dbtest.New(t)
	ctx := context.Background()

	for _, q := range []string{
		`INSERT INTO tags (key) VALUES ('acquisition')`,
		`INSERT INTO tag_terms (key, lang, term) VALUES ('acquisition', 'sv', 'förvärv')`,
		`INSERT INTO tag_aliases (alias, key) VALUES ('takeover', 'acquisition')`,
		`INSERT INTO categories (key) VALUES ('deals')`,
		`INSERT INTO category_tags (category, tag) VALUES ('deals', 'acquisition')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	rawPosts := postgres.NewRawPostStore(db)
	posts := postgres.NewPostStore(db)
	tags := postgres.NewTagStore(db)
	categories := postgres.NewCategoryStore(db)
	entities := postgres.NewEntityStore(db)

	f := fixture{
		db:  db,
		llm: &fakeLLM{answer: goodAnswer},
		jev: &fakeClassifier{scores: map[string]float64{"deals": 0.9, "acquisition": 0.9}},

		rawPosts: &rawPosts,
	}
	f.s = &Service{DB: db, RawPosts: &rawPosts, Posts: &posts, Tags: &tags, Categories: &categories, Entities: &entities, LLM: f.llm, Classifier: f.jev, Calls: slog.New(slog.DiscardHandler)}

	return f
}

// Events only search for active or focused entities.
func (f fixture) activeVolvo(t *testing.T) {
	t.Helper()

	if _, err := f.db.Exec(context.Background(), `INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active')`); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) rawPost(t *testing.T, trusted bool, url, status string, retries int) domain.RawPost {
	t.Helper()
	return f.rawPostBody(t, trusted, url, status, retries, article)
}

func (f fixture) rawPostBody(t *testing.T, trusted bool, url, status string, retries int, body string) domain.RawPost {
	t.Helper()

	ctx := context.Background()

	var domainID, sourceID string

	if err := f.db.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ('https://own.example') ON CONFLICT (base_url) DO UPDATE SET base_url = EXCLUDED.base_url RETURNING id`).Scan(&domainID); err != nil {
		t.Fatal(err)
	}

	if err := f.db.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url, enabled) VALUES ($1, 'rss', 'https://own.example/feed', $2) RETURNING id`, domainID, trusted).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}

	// Recent, since discovery starts no search for posts older than its window.
	posted := time.Now().UTC().Truncate(time.Hour)

	p, _, err := f.rawPosts.EnqueueRawPost(ctx, domain.RawPost{URL: url, SourceID: sourceID})
	if err != nil {
		t.Fatal(err)
	}

	p.SourceID, p.DomainID, p.Lang, p.Content, p.Title, p.Authors, p.PostedAt = sourceID, domainID, "sv", body, "Volvo köper", []string{"TT"}, &posted

	if _, err := f.rawPosts.SaveContent(ctx, p); err != nil {
		t.Fatal(err)
	}

	if _, err := f.db.Exec(ctx, `UPDATE raw_posts SET status = $2, retry_count = $3, next_attempt_at=now() WHERE id = $1`, p.ID, status, retries); err != nil {
		t.Fatal(err)
	}

	return p
}

func (f fixture) post(t *testing.T, url string) (p domain.Post, found bool) {
	t.Helper()

	err := f.db.QueryRow(context.Background(), `SELECT id, title, short_content, content, tags, authors, posted_at FROM posts WHERE url = $1`, url).
		Scan(&p.ID, &p.Title, &p.ShortContent, &p.Content, &p.Tags, &p.Authors, &p.PostedAt)
	if err != nil {
		return p, false
	}

	return p, true
}

func (f fixture) raw(t *testing.T, id string) domain.RawPost {
	t.Helper()

	p, err := f.rawPosts.GetRawPost(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}

	return p
}

func enrich(f fixture) error {
	ctx := context.Background()
	_, err := f.s.worker().Next(ctx, slog.New(slog.DiscardHandler))
	if errors.Is(err, port.ErrPeakHours) {
		return nil
	}
	return err
}

func (f fixture) discover(t *testing.T) {
	t.Helper()
	store := discovery.NewStore(f.db)
	events := postgres.NewEventStore(f.db)
	if ok, err := store.DiscoverNext(context.Background(), slog.Default(), f.s.Calls, events.Join); err != nil || !ok {
		t.Fatalf("discover %v %v", ok, err)
	}
}

func (f fixture) replace(t *testing.T, raw domain.RawPost) {
	t.Helper()
	ctx := context.Background()
	p, ok, err := f.rawPosts.Reclaim(ctx, raw.ID, false)
	if err != nil || !ok {
		t.Fatal("reclaim", err)
	}
	p.Title, p.Content = raw.Title, raw.Content
	p, err = f.rawPosts.SaveContent(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	p.Status = domain.StatusAccepted
	if _, err = f.rawPosts.FinishQuality(ctx, p); err != nil {
		t.Fatal(err)
	}
}

func TestEnrich(t *testing.T) {
	f := setup(t)
	f.activeVolvo(t)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	p, ok := f.post(t, raw.URL)
	if !ok {
		t.Fatal("no post")
	}

	if p.Title != "Volvo köper" || p.ShortContent != goodAnswer.Summary || p.Content != article || !slices.Equal(p.Authors, []string{"TT"}) || p.PostedAt == nil {
		t.Errorf("post %+v", p)
	}

	if want := []string{"acquisition", "new_factory"}; !slices.Equal(p.Tags, want) {
		t.Errorf("tags %v", p.Tags)
	}

	var queries, links int
	check := func(want int) {
		if err := f.db.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM discovery_search_queries),(SELECT count(*) FROM discovery_posts)`).Scan(&queries, &links); err != nil || queries != want || links != want {
			t.Fatalf("queries %d links %d %v", queries, links, err)
		}
	}
	check(0)
	f.discover(t)
	check(1)
}

func TestEnrichJoinsEvents(t *testing.T) {
	f := setup(t)
	f.activeVolvo(t)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}
	f.discover(t)

	var n int
	if err := f.db.QueryRow(context.Background(), `
		SELECT count(*) FROM event_posts ep
		JOIN posts p ON p.id = ep.post_id
		JOIN events ev ON ev.id = ep.event_id
		WHERE p.url = $1 AND ev.entity = 'volvo_cars' AND ev.action = 'acquisition'
		`, raw.URL).Scan(&n); err != nil {
		t.Fatal(err)
	}

	if n != 1 {
		t.Errorf("event memberships %d, want 1", n)
	}
}

func TestEnrichCategoryMiss(t *testing.T) {
	f := setup(t)
	f.jev.scores["deals"] = 0
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if p, _ := f.post(t, raw.URL); !slices.Equal(p.Tags, []string{"new_factory"}) {
		t.Errorf("tags %v", p.Tags)
	}

	if len(f.jev.requests) != 1 {
		t.Errorf("jev requests %d", len(f.jev.requests))
	}
}

func TestEnrichPromotes(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	if _, err := f.db.Exec(ctx, `INSERT INTO tags (key, status) VALUES ('wind', 'proposed')`); err != nil {
		t.Fatal(err)
	}

	for i := range 4 {
		if _, err := f.db.Exec(ctx, `
			WITH d AS (
				INSERT INTO domains (base_url) VALUES ($1) ON CONFLICT (base_url) DO UPDATE SET base_url = EXCLUDED.base_url RETURNING id
			), s AS (
				INSERT INTO sources (domain_id, adapter, url, enabled) SELECT id, 'rss', $1 || '/feed', true FROM d RETURNING id, domain_id
			)
			INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, tags)
			SELECT id, $2, 'sv', domain_id, 't', 's', 'c', '{wind}' FROM s
			`, fmt.Sprintf("https://seed%d.example", i%3), fmt.Sprintf("https://seed.example/%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	f.jev.scores["wind"] = 0.9
	f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	var status string

	if err := f.db.QueryRow(ctx, `SELECT status FROM tags WHERE key = 'wind'`).Scan(&status); err != nil || status != domain.StatusActive {
		t.Errorf("status %q, %v", status, err)
	}
}

func TestEnrichProposedQualityTagNotAnEventAction(t *testing.T) {
	f := setup(t)

	if _, err := f.db.Exec(context.Background(), `INSERT INTO tags (key, status) VALUES ('rumor', 'proposed')`); err != nil {
		t.Fatal(err)
	}

	f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(f.llm.prompt, "- Quality tag keys: acquisition\n") {
		t.Errorf("prompt %q", f.llm.prompt)
	}
}

func TestEnrichEmptySummary(t *testing.T) {
	f := setup(t)
	f.llm.answer = ordinaryAnswer{}
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if p, _ := f.post(t, raw.URL); p.ShortContent != "Volvo Cars köper Northvolt. Läs mer" {
		t.Errorf("short content %q", p.ShortContent)
	}
}

func TestEnrichUntrusted(t *testing.T) {
	f := setup(t)
	raw := f.rawPost(t, false, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if p, _ := f.post(t, raw.URL); !slices.Equal(p.Tags, []string{"acquisition"}) {
		t.Errorf("tags %v", p.Tags)
	}

	var n int
	if err := f.db.QueryRow(context.Background(), `SELECT count(*) FROM tags WHERE key = 'new_factory'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("untrusted post created %d tags, %v", n, err)
	}

	if err := f.db.QueryRow(context.Background(), `SELECT count(*) FROM entities`).Scan(&n); err != nil || n != 0 {
		t.Errorf("untrusted post created %d entities, %v", n, err)
	}
}

func TestEnrichEntities(t *testing.T) {
	f := setup(t)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	var key, status string

	err := f.db.QueryRow(context.Background(), `
		SELECT pe.entity, e.status FROM post_entities pe
		JOIN entities e ON e.key = pe.entity
		JOIN posts p ON p.id = pe.post_id
		WHERE p.url = $1
		`, raw.URL).Scan(&key, &status)
	if err != nil || key != "volvo_cars" || status != domain.StatusProposed {
		t.Errorf("entity %q %q, %v", key, status, err)
	}
}

func TestEnrichStoresEntityScores(t *testing.T) {
	f := setup(t)
	relevance, sentiment := 85, 0.5
	f.llm.answer = ordinaryAnswer{
		Summary:  goodAnswer.Summary,
		Entities: []postgres.ExtractedEntity{{Key: "Volvo Cars", Name: "Volvo Cars", Term: "volvo cars", Kind: "company", Relevance: &relevance, Sentiment: &sentiment}},
	}
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	var gotRelevance *int
	var gotSentiment *float64

	err := f.db.QueryRow(context.Background(), `
		SELECT pe.relevance, pe.sentiment FROM post_entities pe
		JOIN posts p ON p.id = pe.post_id
		WHERE p.url = $1 AND pe.entity = 'volvo_cars'
		`, raw.URL).Scan(&gotRelevance, &gotSentiment)
	if err != nil {
		t.Fatalf("err get link scores: %v", err)
	}

	if gotRelevance == nil || *gotRelevance != 85 || gotSentiment == nil || *gotSentiment != 0.5 {
		t.Errorf("link relevance, sentiment = %v, %v, want 85, 0.5", gotRelevance, gotSentiment)
	}
}

func TestEnrichNoClassifier(t *testing.T) {
	f := setup(t)
	f.s.Classifier = nil
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if p, _ := f.post(t, raw.URL); !slices.Equal(p.Tags, []string{"new_factory"}) {
		t.Errorf("tags %v", p.Tags)
	}
}

func TestEnrichFailures(t *testing.T) {
	cases := map[string]func(f fixture){
		"jev":        func(f fixture) { f.jev.err = errors.New("jev 500") },
		"llm":        func(f fixture) { f.llm.err = port.ErrUnavailable },
		"bad answer": func(f fixture) { f.llm.answer = "not an object" },
	}

	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			breakIt(f)
			raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

			if err := enrich(f); err == nil {
				t.Error("no error")
			}

			want := 1
			if name == "llm" {
				want = 0
			}
			if got := f.raw(t, raw.ID); got.Status != domain.StatusAccepted || got.RetryCount != want {
				t.Errorf("status %q, retries %d", got.Status, got.RetryCount)
			}

			if _, ok := f.post(t, raw.URL); ok {
				t.Error("post created")
			}

			if name == "jev" && f.llm.calls != 0 {
				t.Error("deepseek called after jev failed")
			}
		})
	}
}

func TestEnrichClosedSchedule(t *testing.T) {
	f := setup(t)
	f.llm.schedule = closed
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if got := f.raw(t, raw.ID); got.Status != domain.StatusAccepted || got.RetryCount != 0 || len(f.jev.requests) != 0 {
		t.Errorf("status %q, retries %d, jev requests %d", got.Status, got.RetryCount, len(f.jev.requests))
	}
}

func TestEnrichCancelled(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.llm.cancel = cancel
	f.llm.err = context.Canceled
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	f.s.Enrich(ctx, slog.New(slog.DiscardHandler), f.raw(t, raw.ID))

	if got := f.raw(t, raw.ID); got.Status != domain.StatusAccepted || got.RetryCount != 0 {
		t.Errorf("status %q, retries %d", got.Status, got.RetryCount)
	}
}

func TestEnrichExistingPost(t *testing.T) {
	f := setup(t)
	f.activeVolvo(t)
	f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	f.discover(t)
	calls := f.llm.calls

	if err := enrich(f); err != nil || f.llm.calls != calls {
		t.Errorf("err %v, llm calls %d", err, f.llm.calls-calls)
	}
}

// A resync saves new content after the post, so enrich writes the post again in place.
func TestEnrichResyncedPost(t *testing.T) {
	f := setup(t)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	before, _ := f.post(t, raw.URL)

	raw.Title = "Volvo köper igen"
	f.replace(t, raw)
	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	after, _ := f.post(t, raw.URL)
	if after.ID != before.ID || after.Title != "Volvo köper igen" {
		t.Errorf("post %s %q, want %s with the new title", after.ID, after.Title, before.ID)
	}
}

func TestEnrichRetries(t *testing.T) {
	f := setup(t)
	exhausted := f.rawPost(t, true, "https://own.example/1", domain.StatusFailed, 10)
	retried := f.rawPost(t, true, "https://own.example/2", domain.StatusAccepted, 2)
	rejected := f.rawPost(t, true, "https://own.example/3", domain.StatusRejected, 0)

	for range 3 {
		if err := enrich(f); err != nil {
			t.Fatal(err)
		}
	}

	if _, ok := f.post(t, exhausted.URL); ok {
		t.Error("exhausted post enriched")
	}

	if _, ok := f.post(t, retried.URL); !ok {
		t.Error("retried post not enriched")
	}

	if _, ok := f.post(t, rejected.URL); ok {
		t.Error("rejected post enriched")
	}
}

func TestEnrichPeakHours(t *testing.T) {
	f := setup(t)
	f.llm.err = fmt.Errorf("%w: %w: deepseek until later", port.ErrUnavailable, port.ErrPeakHours)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Errorf("err %v", err)
	}

	if got := f.raw(t, raw.ID); got.Status != domain.StatusAccepted || got.RetryCount != 0 {
		t.Errorf("status %q, retries %d", got.Status, got.RetryCount)
	}
}

func TestEnrichProposalLimits(t *testing.T) {
	f := setup(t)
	f.llm.answer = ordinaryAnswer{Summary: "s", Tags: []postgres.Proposal{
		{Key: ""}, {Key: " - "}, {Key: "p1"}, {Key: "p2"}, {Key: "p3"}, {Key: "p4"}, {Key: "p5"}, {Key: "p6"},
	}}
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if p, _ := f.post(t, raw.URL); !slices.Equal(p.Tags, []string{"acquisition", "p1", "p2", "p3", "p4", "p5"}) {
		t.Errorf("tags %v", p.Tags)
	}

	var n int
	if err := f.db.QueryRow(context.Background(), `SELECT count(*) FROM tags WHERE key IN ('', '_', 'p6')`).Scan(&n); err != nil || n != 0 {
		t.Errorf("bad proposals saved: %d, %v", n, err)
	}
}

func TestEnrichSteps(t *testing.T) {
	f := setup(t)
	rec := newCapture()
	f.s.Calls = slog.New(rec)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if got := rec.stepLine(raw.ID); got != "enrich:passed" {
		t.Fatal(got)
	}
	f.discover(t)
	if got := rec.stepLine(raw.ID); got != "enrich:passed discover:passed" {
		t.Fatalf("steps %q", got)
	}

	p, _ := f.post(t, raw.URL)

	if out, _ := rec.steps(raw.ID)[0].attrs["response"].(map[string]any); out["postId"] != p.ID {
		t.Errorf("enrich output %v, post %s", out, p.ID)
	}

	if err := enrich(f); err != nil || rec.stepLine(raw.ID) != "enrich:passed discover:passed" {
		t.Errorf("existing post: %v, steps %q", err, rec.stepLine(raw.ID))
	}
}

func TestEnrichStepsFailure(t *testing.T) {
	f := setup(t)
	rec := newCapture()
	f.s.Calls = slog.New(rec)
	f.llm.err = errors.New("deepseek: 500")
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	enrich(f)
	if _, err := f.db.Exec(context.Background(), `UPDATE raw_posts SET next_attempt_at=now() WHERE id=$1`, raw.ID); err != nil {
		t.Fatal(err)
	}
	enrich(f)

	if got := rec.stepLine(raw.ID); got != "enrich:error enrich:error" {
		t.Errorf("steps %q", got)
	}

	if reason, _ := rec.last(raw.ID).attrs["reason"].(string); reason == "" {
		t.Error("error step without a reason")
	}
}

func TestEnrichCallsCarryRawPostID(t *testing.T) {
	f := setup(t)
	rec := newCapture()
	f.s.Calls = slog.New(rec)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	for name, l := range map[string]*slog.Logger{"llm": f.llm.l, "jev": f.jev.l} {
		l.Info("probe")

		got := (*rec.records)[len(*rec.records)-1]

		if got.msg != "probe" || got.attrs["raw_post_id"] != raw.ID || got.attrs["step"] != domain.StepEnrich {
			t.Errorf("%s: record %+v", name, got)
		}
	}
}

func TestEnrichProposalCategories(t *testing.T) {
	f := setup(t)

	if _, err := f.db.Exec(context.Background(), `INSERT INTO categories (key) VALUES ('energy'), ('real_estate')`); err != nil {
		t.Fatal(err)
	}

	f.llm.answer = ordinaryAnswer{Summary: "s", Tags: []postgres.Proposal{{Key: "solar_park", Term: "solpark", Categories: []string{"Energy ", "real estate", " - "}}}}
	f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	rows, err := f.db.Query(context.Background(), `SELECT category FROM category_tags WHERE tag = 'solar_park' ORDER BY category`)
	if err != nil {
		t.Fatal(err)
	}

	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"energy", "real_estate"}; !slices.Equal(got, want) {
		t.Errorf("categories %v", got)
	}

	if want := "Categories: deals, energy, real_estate"; !strings.Contains(f.llm.prompt, want) {
		t.Errorf("prompt misses %q", want)
	}
}

func TestEnrichCarriesFetchedAt(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	first := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	if _, err := f.db.Exec(ctx, `UPDATE raw_posts SET fetched_at = $2 WHERE id = $1`, raw.ID, first); err != nil {
		t.Fatal(err)
	}

	fetchedAt := func() (at time.Time) {
		t.Helper()

		if err := f.db.QueryRow(ctx, `SELECT fetched_at FROM posts WHERE url = $1`, raw.URL).Scan(&at); err != nil {
			t.Fatal(err)
		}

		return at
	}

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if got := fetchedAt(); !got.Equal(first) {
		t.Fatalf("post fetchedAt %v want the raw post's %v", got, first)
	}

	raw.Title = "Volvo köper igen"
	f.replace(t, raw)
	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if got := fetchedAt(); !got.Equal(first) {
		t.Errorf("fetchedAt after resync %v want %v", got, first)
	}
}

func (f fixture) score(t *testing.T, id string, urgency *float64, fetchedAgo string) {
	t.Helper()

	if _, err := f.db.Exec(context.Background(), `UPDATE raw_posts SET urgency = $2, fetched_at = now() - $3::interval WHERE id = $1`, id, urgency, fetchedAgo); err != nil {
		t.Fatal(err)
	}
}

func TestEnrichUrgentAtPeak(t *testing.T) {
	f := setup(t)
	f.llm.schedule = closed
	rec := newCapture()
	f.s.Calls = slog.New(rec)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	f.score(t, raw.ID, new(0.9), "10 minutes")

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if _, ok := f.post(t, raw.URL); !ok {
		t.Error("post not created")
	}

	if len(f.llm.requests) != 1 || !f.llm.requests[0].Peak {
		t.Errorf("llm requests %+v, want one with Peak", f.llm.requests)
	}

	if f.raw(t, raw.ID).RushedAt == nil {
		t.Error("rushed_at not set")
	}

	var out map[string]any

	if steps := rec.steps(raw.ID); len(steps) > 0 {
		out, _ = steps[0].attrs["response"].(map[string]any)
	}

	if out["peak"] != true || out["urgency"] == nil {
		t.Errorf("enrich output %v, want peak true and urgency", out)
	}
}

func TestEnrichNotUrgentAtPeak(t *testing.T) {
	cases := map[string]*float64{"low": new(0.5), "unscored": nil}

	for name, urgency := range cases {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.llm.schedule = closed
			raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
			f.score(t, raw.ID, urgency, "10 minutes")

			if err := enrich(f); err != nil {
				t.Fatal(err)
			}

			if _, ok := f.post(t, raw.URL); ok || f.llm.calls != 0 {
				t.Errorf("post created %v, llm calls %d", ok, f.llm.calls)
			}

			if got := f.raw(t, raw.ID); got.RushedAt != nil || got.Status != domain.StatusAccepted || got.RetryCount != 0 {
				t.Errorf("rushedAt %v, status %q, retries %d", got.RushedAt, got.Status, got.RetryCount)
			}
		})
	}
}

func TestEnrichUrgentTooOld(t *testing.T) {
	f := setup(t)
	f.llm.schedule = closed
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	f.score(t, raw.ID, new(0.9), "7 hours")

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if _, ok := f.post(t, raw.URL); ok || f.llm.calls != 0 {
		t.Errorf("post created %v, llm calls %d", ok, f.llm.calls)
	}

	if f.raw(t, raw.ID).RushedAt != nil {
		t.Error("rushed_at set")
	}
}

func TestEnrichCapReached(t *testing.T) {
	f := setup(t)
	f.llm.schedule = closed
	rec := newCapture()
	f.s.Calls = slog.New(rec)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	f.score(t, raw.ID, new(0.9), "10 minutes")

	if _, err := f.db.Exec(context.Background(), `
		INSERT INTO raw_posts (source_id, url, lang, domain_id, raw_content, content, status, rushed_at)
		SELECT source_id, 'https://own.example/rushed-' || g, lang, domain_id, raw_content, content, 'rejected', now()
		FROM raw_posts, generate_series(1, 200) g WHERE id = $1
		`, raw.ID); err != nil {
		t.Fatal(err)
	}

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if _, ok := f.post(t, raw.URL); ok || f.llm.calls != 0 {
		t.Errorf("post created %v, llm calls %d", ok, f.llm.calls)
	}

	if got := f.raw(t, raw.ID); got.RushedAt != nil || got.Status != domain.StatusAccepted || got.RetryCount != 0 {
		t.Errorf("rushedAt %v, status %q, retries %d", got.RushedAt, got.Status, got.RetryCount)
	}

	if len(rec.steps(raw.ID)) != 0 || len(f.jev.requests) != 0 {
		t.Error("capped article was processed")
	}
}

func TestEnrichJevFailsAtPeak(t *testing.T) {
	f := setup(t)
	f.llm.schedule = closed
	f.jev.err = errors.New("jev 500")
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	f.score(t, raw.ID, new(0.9), "10 minutes")

	if err := enrich(f); err == nil {
		t.Error("enrich returned no error after jev failed")
	}

	if f.llm.calls != 0 {
		t.Errorf("deepseek called %d times after jev failed", f.llm.calls)
	}

	if got := f.raw(t, raw.ID); got.RushedAt != nil || got.Status != domain.StatusAccepted || got.RetryCount != 1 {
		t.Errorf("rushedAt %v, status %q, want no slot and one retry", got.RushedAt, got.Status)
	}
}

func TestEnrichWindowOpensDuringJev(t *testing.T) {
	f := setup(t)

	opened := false
	f.llm.schedule = schedule.Schedule{Closed: closed.Closed, Open: func(time.Time) bool { return opened }}
	f.jev.onNoul = func() { opened = true }

	rec := newCapture()
	f.s.Calls = slog.New(rec)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	f.score(t, raw.ID, new(0.9), "10 minutes")

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if len(f.jev.requests) == 0 {
		t.Fatal("jev not called, so the window never opened")
	}

	if _, ok := f.post(t, raw.URL); !ok {
		t.Error("post not created")
	}

	if len(f.llm.requests) != 1 || f.llm.requests[0].Peak {
		t.Errorf("llm requests %+v, want one without Peak", f.llm.requests)
	}

	if f.raw(t, raw.ID).RushedAt != nil {
		t.Error("slot claimed after the window opened")
	}

	steps := rec.steps(raw.ID)
	if len(steps) == 0 {
		t.Fatal("no steps")
	}

	if out, _ := steps[0].attrs["response"].(map[string]any); out["peak"] != nil {
		t.Errorf("enrich output %v has peak after the window opened", out)
	}
}

func TestEnrichOpenSchedule(t *testing.T) {
	f := setup(t)
	rec := newCapture()
	f.s.Calls = slog.New(rec)
	raw := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	f.score(t, raw.ID, new(0.9), "10 minutes")

	if err := enrich(f); err != nil {
		t.Fatal(err)
	}

	if len(f.llm.requests) != 1 || f.llm.requests[0].Peak {
		t.Errorf("llm requests %+v, want one without Peak", f.llm.requests)
	}

	if f.raw(t, raw.ID).RushedAt != nil {
		t.Error("rushed_at set while open")
	}

	steps := rec.steps(raw.ID)
	if len(steps) == 0 {
		t.Fatal("no steps")
	}

	if out, _ := steps[0].attrs["response"].(map[string]any); out["peak"] != nil {
		t.Errorf("enrich output %v has peak while open", out)
	}
}

func graphFixture(t *testing.T) (fixture, domain.RawPost, answer) {
	t.Helper()
	f := setup(t)
	f.s.GraphExtraction = true
	const role = "Anna Berg är vd för Volvo Cars."
	raw := f.rawPostBody(t, true, "https://own.example/graph", domain.StatusAccepted, 0, role+" "+article)
	a := answer{ordinaryAnswer: goodAnswer}
	a.Entities = []postgres.ExtractedEntity{
		{Key: "volvo_cars", Name: "Volvo Cars", Term: "Volvo Cars", Kind: "company"},
		{Key: "northvolt", Name: "Northvolt", Term: "Northvolt", Kind: "company"},
		{Key: "anna_berg", Name: "Anna Berg", Term: "Anna Berg", Kind: "person"},
	}
	a.Relations = []domain.ExtractedRelation{
		{From: "anna_berg", To: "volvo_cars", Type: "employed_by", Quote: role, Statement: "assert", Props: map[string]any{"title": "vd"}},
		{From: "volvo_cars", To: "northvolt", Type: "acquires", Quote: goodAnswer.Summary, Statement: "assert"},
	}
	f.llm.answer = a
	return f, raw, a
}

func (f fixture) countRows(t *testing.T, table string, want int) {
	t.Helper()
	var got int
	if err := f.db.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&got); err != nil || got != want {
		t.Fatalf("%s got %d want %d err %v", table, got, want, err)
	}
}

func TestGraphPublication(t *testing.T) {
	f, raw, a := graphFixture(t)
	if err := enrich(f); err != nil || f.llm.calls != 1 {
		t.Fatal(err, f.llm.calls)
	}
	f.countRows(t, "edges", 2)
	f.countRows(t, "edges WHERE type='employed_by' AND props->>'title'='vd'", 1)
	f.countRows(t, "post_entities", 3)
	f.countRows(t, "entities WHERE kind='person'", 1)
	f.countRows(t, "post_discovery WHERE linked::text LIKE '%volvo_cars%'", 1)
	f.countRows(t, "post_discovery WHERE linked::text LIKE '%anna_berg%'", 0)
	a.Relations = nil
	f.llm.answer = a
	f.replace(t, raw)
	if err := enrich(f); err != nil {
		t.Fatal(err)
	}
	f.countRows(t, "edge_assertions WHERE superseded_at IS NULL", 2)
	f.s.GraphExtraction = false
	raw.Content += " Rättelse: Uppgifterna var felaktiga."
	f.replace(t, raw)
	if err := enrich(f); err != nil {
		t.Fatal(err)
	}
	f.countRows(t, "edges", 0)
	f.countRows(t, "edge_assertions WHERE superseded_at IS NOT NULL", 2)
}

func TestGraphSuppressed(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		f, raw, a := graphFixture(t)
		f.s.GraphExtraction = enabled
		if enabled {
			for i := range a.Relations {
				a.Relations[i].Quote = "Made up."
			}
		}
		if err := enrich(f); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.post(t, raw.URL); !ok {
			t.Fatal("missing post")
		}
		f.countRows(t, "edges", 0)
		f.countRows(t, "entities WHERE kind='person'", 0)
		f.countRows(t, "post_entities", 2)
	}
}

func TestGraphWriteFailure(t *testing.T) {
	f, raw, _ := graphFixture(t)
	if _, err := f.db.Exec(context.Background(), `ALTER TABLE edge_assertions ADD CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	if err := enrich(f); err == nil || f.llm.calls != 1 {
		t.Fatal(err, f.llm.calls)
	}
	for _, table := range []string{"posts", "entities", "edges", "edge_assertions", "tags WHERE key='new_factory'"} {
		f.countRows(t, table, 0)
	}
	if f.raw(t, raw.ID).Status == domain.StatusPublished {
		t.Fatal("published despite failure")
	}
}

func TestGraphClaimAndRevisionGuards(t *testing.T) {
	f, raw, _ := graphFixture(t)
	ctx := context.Background()
	p := f.raw(t, raw.ID)
	p.ClaimID++
	if err := f.s.Enrich(ctx, slog.Default(), p); err != nil {
		t.Fatal(err)
	}
	f.countRows(t, "posts", 0)
	f.countRows(t, "entities", 0)
	if err := enrich(f); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(ctx, `UPDATE raw_posts SET status='accepted' WHERE id=$1`, raw.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Enrich(ctx, slog.Default(), f.raw(t, raw.ID)); err == nil || !strings.Contains(err.Error(), "already stored") {
		t.Fatalf("expected rejection, got %v", err)
	}
	f.countRows(t, "edge_assertions", 2)
	f.countRows(t, "edges", 2)
	f.countRows(t, "raw_posts WHERE status='accepted'", 1)
}

func TestGraphCorrectionKeepsOtherSource(t *testing.T) {
	f, raw, a := graphFixture(t)
	if err := enrich(f); err != nil {
		t.Fatal(err)
	}
	second := f.rawPost(t, true, "https://own.example/second", domain.StatusAccepted, 0)
	if err := enrich(f); err != nil {
		t.Fatal(err)
	}
	f.countRows(t, "edge_assertions WHERE type='acquires' AND superseded_at IS NULL", 2)
	a.Relations = a.Relations[:1]
	f.llm.answer = a
	raw.Content = a.Relations[0].Quote
	f.replace(t, raw)
	if err := enrich(f); err != nil {
		t.Fatal(err)
	}
	f.countRows(t, "edges", 2)
	f.countRows(t, "edge_assertions WHERE type='acquires' AND superseded_at IS NOT NULL", 1)
	var url string
	if err := f.db.QueryRow(context.Background(), `SELECT p.url FROM edge_assertions a JOIN posts p ON p.id=a.post_id WHERE a.type='acquires' AND a.superseded_at IS NULL`).Scan(&url); err != nil || url != second.URL {
		t.Fatalf("surviving source %q %v", url, err)
	}
}

func TestGraphToolSchema(t *testing.T) {
	reflector := jsonschema.Reflector{Anonymous: true, DoNotReference: true, ExpandedStruct: true}
	if _, ok := reflector.Reflect(&ordinaryAnswer{}).Properties.Get("relations"); ok {
		t.Fatal("baseline tool requests relations")
	}
	graph := reflector.Reflect(&answer{})
	for _, key := range []string{"summary", "tags", "events", "entities", "relations"} {
		if _, ok := graph.Properties.Get(key); !ok {
			t.Errorf("graph tool missing %s", key)
		}
	}
	relations, ok := graph.Properties.Get("relations")
	if !ok || relations.Items == nil {
		t.Fatal("missing relation item schema")
	}
	for _, key := range []string{"qualifier", "from_date", "to_date", "props"} {
		if _, ok := relations.Items.Properties.Get(key); !ok || slices.Contains(relations.Items.Required, key) {
			t.Errorf("expected optional field %s", key)
		}
	}
}
