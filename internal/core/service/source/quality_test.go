package source

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/lib/pipeline"
	"github.com/dagulv/kharoborathus/internal/lib/schedule"
)

// scores answers each question id it is asked, so a test sets article and urgent apart.
type fakeClassifier struct {
	score     float64
	overrides map[string]float64
	omit      string
	urgent    float64
	err       error
	calls     int
	state     map[string]string
	questions map[string]port.NoulQuestion
	l         *slog.Logger
}

func (f *fakeClassifier) Noul(_ context.Context, l *slog.Logger, state any, questions map[string]port.NoulQuestion) (map[string]float64, error) {
	f.calls++
	f.l = l
	f.state = state.(map[string]string)
	f.questions = questions

	scores := map[string]float64{}

	for id := range questions {
		switch id {
		case "article":
			scores[id] = f.score
		case "urgent":
			scores[id] = f.urgent
		default:
			scores[id] = 0.9
		}
	}

	for k, v := range f.overrides {
		scores[k] = v
	}
	delete(scores, f.omit)
	return scores, f.err
}

func TestJudgeQuestions(t *testing.T) {
	f := &fakeClassifier{score: 0.9, urgent: 0.85}
	scores, err := judge(context.Background(), f, slog.New(slog.DiscardHandler), qualityState(domain.RawPost{Title: "Title", Content: "text"}))
	if err != nil || scores["article"] != 0.9 || scores["urgent"] != 0.85 || f.calls != 1 {
		t.Fatalf("scores %v calls %d err %v", scores, f.calls, err)
	}
	for _, key := range []string{"article", "depth", "causal_reasoning", "consequence_analysis", "decision_relevance", "analytical_synthesis", "transferable_insight", "evidence", "information_gain", "originality", "references", "event_significance", "material_information", "urgent"} {
		if q := f.questions[key]; q.Instructions == "" || q.Criteria == nil || q.Criteria.True == "" || q.Criteria.False == "" {
			t.Errorf("incomplete question %s", key)
		}
	}
	want := port.NoulQuestion{
		Instructions: "Is this news a reader would need within the hour: a new event, decision, result or announcement, published while it is still unfolding?",
		Criteria: &port.NoulCriteria{
			True:  "A fresh report of something that just happened or was just announced.",
			False: "Analysis, opinion, background, guides, features, or coverage of something days old.",
		},
	}

	got, ok := f.questions["urgent"]
	if !ok || got.Instructions != want.Instructions || got.Criteria == nil || *got.Criteria != *want.Criteria {
		t.Errorf("urgent question %+v, want %+v", got, want)
	}

	if q, ok := f.questions["article"]; !ok || q.Criteria == nil || q.Instructions == "" {
		t.Errorf("article question %+v", q)
	}
}

func TestJudgeRequest(t *testing.T) {
	c := &fakeClassifier{score: 1}

	if _, err := judge(context.Background(), c, slog.New(slog.DiscardHandler), qualityState(domain.RawPost{Title: "Title", Content: strings.Repeat("å", 70_000)})); err != nil {
		t.Fatal(err)
	}

	if c.state["title"] != "Title" || len([]rune(c.state["article"])) != 60_000 {
		t.Errorf("state title %q, article runes %d", c.state["title"], len([]rune(c.state["article"])))
	}

	if q, ok := c.questions["article"]; !ok || q.Criteria == nil || q.Instructions == "" {
		t.Errorf("questions %+v", c.questions)
	}
}

func TestJudgeError(t *testing.T) {
	for _, err := range []error{port.ErrUnavailable, port.ErrIncomplete} {
		c := &fakeClassifier{score: 0.9, urgent: 0.9, err: err}

		if _, got := judge(context.Background(), c, slog.New(slog.DiscardHandler), nil); !errors.Is(got, err) {
			t.Errorf("err %v, want %v", got, err)
		}
	}
}

func qualityService(t *testing.T, c port.Classifier) (*Service, domain.RawPost) {
	s, p, _ := qualityServiceDB(t, c)
	return s, p
}

func qualityServiceDB(t *testing.T, c port.Classifier) (*Service, domain.RawPost, *database.Database) {
	db := dbtest.New(t)
	ctx := context.Background()

	var p domain.RawPost

	if err := db.QueryRow(ctx, `INSERT INTO domains (base_url) VALUES ('https://a.example') RETURNING id`).Scan(&p.DomainID); err != nil {
		t.Fatal(err)
	}

	if err := db.QueryRow(ctx, `INSERT INTO sources (domain_id, adapter, url) VALUES ($1, 'rss', 'https://a.example/feed') RETURNING id`, p.DomainID).Scan(&p.SourceID); err != nil {
		t.Fatal(err)
	}

	sources := postgres.NewSourceStore(db)
	domains := postgres.NewStore(db)
	rawPosts := postgres.NewRawPostStore(db)
	s := NewService(&sources, &domains, &rawPosts, nil, c, nil, schedule.Always, nil, slog.New(slog.DiscardHandler))

	p.Lang = "sv"
	p.Title = "Volvo köper Northvolt"
	p.Content = article

	return &s, p, db
}

func insertAndCheck(t *testing.T, s *Service, p domain.RawPost, url string) (domain.RawPost, error) {
	t.Helper()

	ctx := context.Background()
	l := slog.New(slog.DiscardHandler)

	p.URL = url

	p, err := s.claim(ctx, p)
	if err != nil {
		t.Fatalf("err claim: %v", err)
	}

	setSimhash(&p)
	if p, err = s.RawPostStore.SaveContent(ctx, p); err != nil {
		t.Fatalf("err save content: %v", err)
	}

	_, err = s.workers()[1].Next(ctx, l)
	got, loadErr := s.RawPostStore.GetRawPost(ctx, p.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	return got, err
}

func TestCheckQuality(t *testing.T) {
	c := &fakeClassifier{score: 0.9}
	s, base := qualityService(t, c)

	p, err := insertAndCheck(t, s, base, "https://a.example/1")
	if err != nil || p.Status != domain.StatusAccepted {
		t.Errorf("first: status %q, %v", p.Status, err)
	}

	p, err = insertAndCheck(t, s, base, "https://a.example/copy")
	if err != nil || p.Status != domain.StatusDuplicate {
		t.Errorf("copy: status %q, %v", p.Status, err)
	}

	c.score = 0.2
	base.Content = otherArticle

	p, err = insertAndCheck(t, s, base, "https://a.example/junk")
	if err != nil || p.Status != domain.StatusRejected {
		t.Errorf("junk: status %q, %v", p.Status, err)
	}
}

func TestCheckQualityJevError(t *testing.T) {
	s, base := qualityService(t, &fakeClassifier{err: errors.New("jev 500")})

	if p, err := insertAndCheck(t, s, base, "https://a.example/1"); err == nil || p.Status != domain.StatusExtracted {
		t.Errorf("status %q, %v", p.Status, err)
	}
}

func TestCheckQualityMissingUrgency(t *testing.T) {
	s, base := qualityService(t, &fakeClassifier{score: 0.9, urgent: 0.9, err: port.ErrIncomplete})

	p, err := insertAndCheck(t, s, base, "https://a.example/1")
	if !errors.Is(err, port.ErrIncomplete) || p.Status != domain.StatusExtracted || p.RetryCount != 1 {
		t.Errorf("status %q, %v", p.Status, err)
	}

	if p.Urgency != nil {
		t.Errorf("urgency %v, want nil", *p.Urgency)
	}
}

func TestCheckQualitySetsUrgency(t *testing.T) {
	cases := []struct {
		name            string
		article, urgent float64
		status          string
	}{
		{"accepted", 0.9, 0.85, domain.StatusAccepted},
		{"rejected still scored", 0.5, 0.95, domain.StatusRejected},
	}

	for _, c := range cases {
		s, base := qualityService(t, &fakeClassifier{score: c.article, urgent: c.urgent})
		ctx := context.Background()

		p, err := insertAndCheck(t, s, base, "https://a.example/1")
		if err != nil || p.Status != c.status {
			t.Fatalf("%s: status %q, %v", c.name, p.Status, err)
		}

		if p.Urgency == nil || math.Abs(*p.Urgency-c.urgent) > 1e-6 {
			t.Errorf("%s: returned urgency %v, want %v", c.name, p.Urgency, c.urgent)
		}

		stored, err := s.RawPostStore.GetRawPost(ctx, p.ID)
		if err != nil {
			t.Fatalf("%s: err get raw post: %v", c.name, err)
		}

		if stored.Status != c.status || stored.Urgency == nil || math.Abs(*stored.Urgency-c.urgent) > 1e-6 {
			t.Errorf("%s: stored status %q, urgency %v, want %v", c.name, stored.Status, stored.Urgency, c.urgent)
		}
	}
}

func TestCheckQualityNoClassifier(t *testing.T) {
	s, base := qualityService(t, nil)

	p, err := insertAndCheck(t, s, base, "https://a.example/1")
	if err != nil || p.Status != domain.StatusAccepted {
		t.Errorf("status %q, %v", p.Status, err)
	}

	if p.Urgency != nil {
		t.Errorf("urgency %v, want nil", *p.Urgency)
	}
}

func TestQualityStepOutputHasUrgency(t *testing.T) {
	s, base := qualityService(t, &fakeClassifier{score: 0.9, urgent: 0.85})
	rec := newCapture()
	s.Calls = slog.New(rec)

	p, _ := insertAndCheck(t, s, base, "https://a.example/1")

	out, _ := rec.last(p.ID).attrs["response"].(map[string]any)
	if out["urgency"] != 0.85 {
		t.Errorf("quality step output %v, want urgency 0.85", out)
	}
}

func TestClaimExisting(t *testing.T) {
	s, base := qualityService(t, nil)
	ctx := context.Background()

	base.URL = "https://a.example/1"

	if _, err := s.claim(ctx, base); err != nil {
		t.Fatal(err)
	}

	if _, err := s.claim(ctx, base); !errors.Is(err, pipeline.ErrSkip) {
		t.Errorf("err %v", err)
	}
}

func TestRejectedCopyDoesNotSuppressArticle(t *testing.T) {
	c := &fakeClassifier{score: 0}
	s, base := qualityService(t, c)
	if p, err := insertAndCheck(t, s, base, "https://a.example/rejected"); err != nil || p.Status != domain.StatusRejected {
		t.Fatal(p.Status, err)
	}
	c.score = 1
	if p, err := insertAndCheck(t, s, base, "https://a.example/good"); err != nil || p.Status != domain.StatusAccepted {
		t.Fatal(p.Status, err)
	}
}

func TestQualitySteps(t *testing.T) {
	cases := []struct {
		name       string
		classifier *fakeClassifier
		status     string
		outcome    string
		reason     string
	}{
		{"rejected", &fakeClassifier{score: 0.12}, domain.StatusRejected, domain.OutcomeStopped, "score 0.12, needs 0.80"},
		{"accepted", &fakeClassifier{score: 0.9}, domain.StatusAccepted, domain.OutcomePassed, ""},
		{"jev down", &fakeClassifier{err: port.ErrUnavailable}, domain.StatusExtracted, domain.OutcomeError, ""},
		{"no classifier", nil, domain.StatusAccepted, domain.OutcomePassed, "quality check off"},
	}

	for _, c := range cases {
		var classifier port.Classifier
		if c.classifier != nil {
			classifier = c.classifier
		}

		s, base := qualityService(t, classifier)
		rec := newCapture()
		s.Calls = slog.New(rec)

		p, _ := insertAndCheck(t, s, base, "https://a.example/1")

		if p.Status != c.status {
			t.Errorf("%s: status %q", c.name, p.Status)
		}

		if got, want := rec.stepLine(p.ID), "duplicate_check:passed quality_check:"+c.outcome; got != want {
			t.Errorf("%s: steps %q, want %q", c.name, got, want)
		}

		last := rec.last(p.ID)

		if c.reason != "" && last.attrs["reason"] != c.reason {
			t.Errorf("%s: reason %q", c.name, last.attrs["reason"])
		}

		if c.outcome == domain.OutcomeError && last.attrs["reason"] == "" {
			t.Errorf("%s: error step without a reason", c.name)
		}
	}
}

func TestQualityStepsDuplicate(t *testing.T) {
	s, base := qualityService(t, &fakeClassifier{score: 0.9})
	rec := newCapture()
	s.Calls = slog.New(rec)

	first, _ := insertAndCheck(t, s, base, "https://a.example/1")
	p, _ := insertAndCheck(t, s, base, "https://a.example/copy")

	if p.Status != domain.StatusDuplicate || rec.stepLine(p.ID) != "duplicate_check:stopped" {
		t.Errorf("status %q, steps %q", p.Status, rec.stepLine(p.ID))
	}

	out, _ := rec.last(p.ID).attrs["response"].(map[string]any)
	if got, _ := out["duplicateOf"].(*string); got == nil || *got != first.ID {
		t.Errorf("duplicate_check output %v, want duplicateOf %s", out, first.ID)
	}

	stored, err := s.RawPostStore.GetRawPost(context.Background(), p.ID)
	if err != nil || stored.DuplicateOf == nil || *stored.DuplicateOf != first.ID {
		t.Errorf("stored duplicateOf %v, %v, want %s", stored.DuplicateOf, err, first.ID)
	}
}

func TestQualityCallsCarryRawPostID(t *testing.T) {
	c := &fakeClassifier{score: 0.9}
	s, base := qualityService(t, c)
	rec := newCapture()
	s.Calls = slog.New(rec)

	p, _ := insertAndCheck(t, s, base, "https://a.example/1")

	c.l.Info("probe")

	got := (*rec.records)[len(*rec.records)-1]

	if got.msg != "probe" || got.attrs["raw_post_id"] != p.ID || got.attrs["step"] != domain.StepQualityCheck {
		t.Errorf("record %+v", got)
	}
}

func TestStepWriteFailureKeepsOutcome(t *testing.T) {
	s, base := qualityService(t, &fakeClassifier{score: 0.9})
	s.Calls = slog.New(failing{})

	if p, err := insertAndCheck(t, s, base, "https://a.example/1"); err != nil || p.Status != domain.StatusAccepted {
		t.Errorf("status %q, %v", p.Status, err)
	}
}
