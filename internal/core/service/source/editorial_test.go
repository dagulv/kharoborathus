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
		{"small-cap comparison", qualityScores{"causal_reasoning": .75, "article": .97, "depth": .89, "information_gain": .85, "evidence": .56, "originality": .80}, false, "analysis"},
		{"income tax", qualityScores{"article": 0.98, "depth": 0.95, "information_gain": 0.92, "evidence": 0.74, "originality": 0.81, "causal_reasoning": 0.88, "consequence_analysis": 0.89, "decision_relevance": 0.48}, false, "analysis"},
		{"energy dependence", qualityScores{"article": 0.98, "depth": 0.93, "information_gain": 0.75, "evidence": 0.37, "originality": 0.81, "causal_reasoning": 0.9, "consequence_analysis": 0.89, "decision_relevance": 0.59}, false, "analysis"},
		{"household solvency", qualityScores{"article": 0.98, "depth": 0.94, "information_gain": 0.9, "evidence": 0.67, "originality": 0.91, "causal_reasoning": 0.86, "consequence_analysis": 0.81, "decision_relevance": 0.62}, false, "analysis"},
		{"capital gains tax", qualityScores{"article": 0.98, "depth": 0.94, "information_gain": 0.86, "evidence": 0.71, "originality": 0.84, "causal_reasoning": 0.87, "consequence_analysis": 0.84, "decision_relevance": 0.68}, false, "analysis"},
		{"equal weighting", qualityScores{"article": 0.98, "depth": 0.92, "information_gain": 0.84, "evidence": 0.48, "originality": 0.83, "causal_reasoning": 0.83, "consequence_analysis": 0.8, "decision_relevance": 0.74}, false, "analysis"},
		{"housing and interest rates", qualityScores{"article": 0.98, "depth": 0.91, "information_gain": 0.85, "evidence": 0.56, "originality": 0.87, "causal_reasoning": 0.89, "consequence_analysis": 0.79, "decision_relevance": 0.68}, false, "analysis"},
		{"Swedish capital flows", qualityScores{"article": 0.98, "depth": 0.92, "information_gain": 0.88, "evidence": 0.57, "originality": 0.83, "causal_reasoning": 0.86, "consequence_analysis": 0.85, "decision_relevance": 0.67}, false, "analysis"},
		{"US earnings mean reversion", qualityScores{"article": 0.98, "depth": 0.92, "information_gain": 0.83, "evidence": 0.62, "originality": 0.76, "causal_reasoning": 0.85, "consequence_analysis": 0.78, "decision_relevance": 0.76}, false, "analysis"},
		{"supported analysis", qualityScores{"causal_reasoning": .75, "article": .8, "depth": .75, "information_gain": .75, "evidence": .7}, false, "analysis"},
		{"thin but linked and urgent", qualityScores{"article": 1, "depth": .74, "information_gain": 1, "references": 1, "evidence": 1, "urgent": 1}, false, ""},
		{"strong reasoning below standard support", qualityScores{"causal_reasoning": .75, "article": 1, "depth": 1, "information_gain": 1, "evidence": .69, "originality": .79}, false, "analysis"},
		{"unsupported commentary", qualityScores{"causal_reasoning": 1, "article": 1, "depth": 1, "information_gain": 1, "evidence": .54, "originality": .79}, false, ""},
		{"obvious conclusion", qualityScores{"causal_reasoning": 1, "article": 1, "depth": 1, "evidence": 1, "information_gain": .74}, false, ""},
		{"short acquisition report", qualityScores{"consequence_analysis": .75, "article": .8, "event_significance": .8, "information_gain": .7, "evidence": .65}, false, "news"},
		{"binding rate change", qualityScores{"article": 1, "event_significance": 1, "information_gain": 1, "evidence": 1, "decision_relevance": .75}, false, "news"},
		{"causal news without implications", qualityScores{"article": 1, "event_significance": 1, "information_gain": 1, "evidence": 1, "causal_reasoning": 1, "decision_relevance": .749, "consequence_analysis": .749}, false, ""},
		{"high depth without explanation", qualityScores{"article": 1, "depth": 1, "information_gain": 1, "evidence": 1, "originality": 1}, false, ""},
		{"unsubstantiated event", qualityScores{"decision_relevance": 1, "article": 1, "event_significance": 1, "information_gain": 1, "evidence": .64}, false, ""},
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
	q := qualityScores{"causal_reasoning": .75, "article": .80, "depth": .90, "information_gain": .80, "evidence": .55, "originality": .70}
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

// https://www.dagensps.se/bors-finans/naringsministern-investerade-bolag-gick-i-konkurs/
func TestDagensPSBankruptciesRejected(t *testing.T) {
	q := qualityScores{"article": .97, "causal_reasoning": .09, "consequence_analysis": .14, "decision_relevance": .14, "depth": .11, "event_significance": .90, "evidence": .61, "information_gain": .89, "material_information": .04, "originality": .16, "references": .61, "urgent": .39}
	for _, evidence := range []float64{.61, 1} {
		q["evidence"] = evidence
		if path, reason := q.decide(false); path != "" || !strings.Contains(reason, "consequence analysis and decision relevance both") {
			t.Fatalf("evidence %v: %s %s", evidence, path, reason)
		}
	}
}

func TestAnalyticalSynthesis(t *testing.T) {
	for name, q := range map[string]qualityScores{
		"AI and economic policy": {"article": .98, "depth": .92, "causal_reasoning": .83, "consequence_analysis": .86, "information_gain": .58, "originality": .71, "references": .59, "evidence": .40},
		"Global debt crisis":     {"article": .98, "depth": .85, "causal_reasoning": .76, "consequence_analysis": .82, "information_gain": .65, "originality": .59, "references": .66, "evidence": .34},
		"boundary":               {"article": .80, "depth": .85, "causal_reasoning": .70, "consequence_analysis": .80, "information_gain": .55, "originality": .55, "references": .55, "evidence": .30},
	} {
		if path, reason := q.decide(false); path != "analysis" || q.analysisRule() != "analytical_synthesis" {
			t.Errorf("%s: %s %s", name, path, reason)
		}
		if name != "boundary" {
			continue
		}
		q["transferable_insight"], q["analytical_synthesis"] = 1, 1
		for k, v := range q {
			if k == "transferable_insight" || k == "analytical_synthesis" {
				continue
			}
			q[k] = math.Nextafter(v, 0)
			if path, _ := q.decide(false); path != "" {
				t.Errorf("%s below threshold: %s", k, path)
			}
			q[k] = v
		}
	}
}

func TestSynthesisReferenceFloor(t *testing.T) {
	q := qualityScores{"article": .98, "depth": .90, "causal_reasoning": .83, "consequence_analysis": .86, "information_gain": .58, "originality": .70, "references": .50, "evidence": .41}
	if q.analysisRule() != "analytical_synthesis" {
		t.Fatal("strong synthesis rejected")
	}
	for _, key := range []string{"depth", "originality", "references"} {
		v := q[key]
		q[key] = math.Nextafter(v, 0)
		if path, _ := q.decide(false); path != "" {
			t.Errorf("%s below floor accepted", key)
		}
		q[key] = v
	}
}
