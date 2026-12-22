package source

import (
	"errors"
	"log/slog"
	"math"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
)

func TestEditorialDecision(t *testing.T) {
	// Freeze sample scores to test policy independently of future model changes.
	tests := []struct {
		name    string
		scores  qualityScores
		primary bool
		want    string
	}{
		{"Jag kan flyga", qualityScores{"article": .97, "depth": .54, "information_gain": .43, "evidence": .45, "originality": .25, "references": .11, "event_significance": .06}, false, ""},
		{"Tillämpad spelteori", qualityScores{"article": .86, "depth": .20, "information_gain": .28, "evidence": .30, "originality": .26, "references": .62, "event_significance": .12}, false, ""},
		{"small-cap comparison", qualityScores{"article": .97, "depth": .89, "information_gain": .85, "evidence": .56, "originality": .80}, false, "analysis"},
		{"income tax", qualityScores{"article": 0.98, "depth": 0.94, "information_gain": 0.92, "evidence": 0.75, "originality": 0.81}, false, "analysis"},
		{"energy dependence", qualityScores{"article": 0.98, "depth": 0.93, "information_gain": 0.75, "evidence": 0.36, "originality": 0.81}, false, "analysis"},
		{"household solvency", qualityScores{"article": 0.98, "depth": 0.94, "information_gain": 0.91, "evidence": 0.66, "originality": 0.91}, false, "analysis"},
		{"capital gains tax", qualityScores{"article": 0.99, "depth": 0.94, "information_gain": 0.86, "evidence": 0.71, "originality": 0.84}, false, "analysis"},
		{"equal weighting", qualityScores{"article": 0.98, "depth": 0.92, "information_gain": 0.84, "evidence": 0.49, "originality": 0.82}, false, "analysis"},
		{"housing and interest rates", qualityScores{"article": 0.98, "depth": 0.91, "information_gain": 0.84, "evidence": 0.56, "originality": 0.85}, false, "analysis"},
		{"Swedish capital flows", qualityScores{"article": 0.98, "depth": 0.92, "information_gain": 0.87, "evidence": 0.58, "originality": 0.83}, false, "analysis"},
		{"US earnings mean reversion", qualityScores{"article": .98, "depth": .93, "information_gain": .84, "evidence": .60, "originality": .76}, false, "analysis"},
		{"supported analysis", qualityScores{"article": .8, "depth": .75, "information_gain": .75, "evidence": .7}, false, "analysis"},
		{"thin but linked and urgent", qualityScores{"article": 1, "depth": .74, "information_gain": 1, "references": 1, "evidence": 1, "urgent": 1}, false, ""},
		{"strong reasoning below standard support", qualityScores{"article": 1, "depth": 1, "information_gain": 1, "evidence": .69, "originality": .79}, false, "analysis"},
		{"unsupported commentary", qualityScores{"article": 1, "depth": 1, "information_gain": 1, "evidence": .54, "originality": .79}, false, ""},
		{"obvious conclusion", qualityScores{"article": 1, "depth": 1, "evidence": 1, "information_gain": .74}, false, ""},
		{"short acquisition report", qualityScores{"article": .8, "event_significance": .8, "information_gain": .7, "evidence": .65}, false, "news"},
		{"unsubstantiated event", qualityScores{"article": 1, "event_significance": 1, "information_gain": 1, "evidence": .64}, false, ""},
		{"official decision", qualityScores{"article": .8, "material_information": .75}, true, "primary"},
		{"routine notice", qualityScores{"article": 1, "material_information": .74}, true, ""},
		{"unverified publisher", qualityScores{"article": 1, "material_information": 1}, false, ""},
		{"listing", qualityScores{"article": .79, "material_information": 1, "event_significance": 1, "information_gain": 1, "evidence": 1, "depth": 1}, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, reason := tt.scores.decide(tt.primary)
			if path != tt.want || (reason == "") != (tt.want != "") {
				t.Errorf("path %q reason %q, want %q", path, reason, tt.want)
			}
		})
	}
}

func TestQualitySignals(t *testing.T) {
	state := qualityState(domain.RawPost{URL: "https://own.example/story", Content: `[source](https://other.example/a.pdf?x=1) [copy](https://other.example/a.pdf?x=1#top)
[study](https://other.example/10.1234/abc) [own](https://own.example/page) ![image](https://third.example/png)

| a | b |
| --- | --- |
| 1 | 2 |`})
	for key, want := range map[string]string{"externalHosts": "1", "externalLinks": "2", "pdfLinks": "1", "doiMentions": "1", "paragraphs": "2", "hasTable": "true"} {
		if state[key] != want {
			t.Errorf("%s=%q want %q", key, state[key], want)
		}
	}
}

func TestInvalidQualityScores(t *testing.T) {
	for _, v := range []float64{math.NaN(), -0.1, 1.01} {
		c := &fakeClassifier{score: 1, overrides: qualityScores{"depth": v}}
		if _, err := judge(t.Context(), c, slog.New(slog.DiscardHandler), nil); !errors.Is(err, port.ErrIncomplete) {
			t.Errorf("score %v: %v", v, err)
		}
	}
}

func TestMissingQualityScoreRetries(t *testing.T) {
	c := &fakeClassifier{score: 1, omit: "references"}
	s, base := qualityService(t, c)
	p, err := insertAndCheck(t, s, base, "https://a.example/missing-score")
	if err == nil || p.Status != domain.StatusExtracted || p.Urgency != nil {
		t.Fatalf("status %s, urgency %v, error %v", p.Status, p.Urgency, err)
	}
}

func TestEditorialRejectionTrace(t *testing.T) {
	c := &fakeClassifier{score: .97, urgent: 1, overrides: qualityScores{"depth": .54, "information_gain": .43, "event_significance": .06}}
	s, base := qualityService(t, c)
	rec := newCapture()
	s.Calls = slog.New(rec)
	p, err := insertAndCheck(t, s, base, "https://a.example/flight")
	if err != nil || p.Status != domain.StatusRejected {
		t.Fatalf("%s %v", p.Status, err)
	}
	step := rec.last(p.ID)
	out := step.attrs["response"].(map[string]any)
	if out["scores"].(qualityScores)["depth"] != .54 || out["version"] != qualityVersion || out["path"] != "" || !strings.Contains(step.attrs["reason"].(string), "depth < 0.75") {
		t.Errorf("unexpected trace %v", step.attrs)
	}
}

func TestPrimaryRequiresReviewedFeed(t *testing.T) {
	s, p, db := qualityServiceDB(t, nil)
	ctx := t.Context()
	check := func(want bool) {
		t.Helper()
		got, err := s.verifiedPrimary(ctx, p)
		if err != nil || got != want {
			t.Fatalf("primary=%v want %v err=%v", got, want, err)
		}
	}
	p.URL = "https://www.riksbank.se/sv/decision"
	check(false)
	if _, err := db.Exec(ctx, "UPDATE sources SET enabled=true,url=$1 WHERE id=$2", primaryFeeds["https://riksbank.se"], p.SourceID); err != nil {
		t.Fatal(err)
	}
	check(true)
	p.DiscoveryPostID = "external"
	check(false)
	p.DiscoveryPostID = ""
	p.URL = "https://www.riksbank.se.example.org/decision"
	check(false)
	p.URL = "https://www.riksbank.se/sv/decision"
	if _, err := db.Exec(ctx, "UPDATE sources SET enabled=false WHERE id=$1", p.SourceID); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestStrongReasoningThresholds(t *testing.T) {
	q := qualityScores{"article": .80, "depth": .90, "information_gain": .80, "evidence": .55, "originality": .70}
	if path, reason := q.decide(false); path != "analysis" || q.analysisRule() != "strong_reasoning" {
		t.Fatalf("boundary: %s %s", path, reason)
	}
	for key, score := range q {
		q[key] = math.Nextafter(score, 0)
		if path, reason := q.decide(false); path != "" || reason == "" {
			t.Errorf("%s below threshold: %s %s", key, path, reason)
		}
		q[key] = score
	}
}
