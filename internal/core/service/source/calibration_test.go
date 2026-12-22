package source

import (
	"encoding/json"
	"log/slog"
	"os"
	"testing"

	adapter "github.com/dagulv/kharoborathus/internal/adapter/robot"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/config"
)

// Explicit opt-in only. This sends one paid Jev request per labeled example, outside production.
func TestQualityCalibration(t *testing.T) {
	file := os.Getenv("JEV_QUALITY_SAMPLE")
	if file == "" {
		t.Skip("set JEV_QUALITY_SAMPLE to a labeled JSON file to run live calibration")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var examples []struct {
		Title, URL, HTML, Content string
		Primary                   bool
		WantPath                  string
		Accept                    *bool
	}
	if err := json.Unmarshal(data, &examples); err != nil {
		t.Fatal(err)
	}
	if len(examples) == 0 {
		t.Fatal("empty sample")
	}
	for i, e := range examples {
		if e.Accept == nil || (e.HTML == "") == (e.Content == "") {
			t.Fatalf("example %d needs accept and exactly one of html or content", i)
		}
	}
	env, err := config.Load(true)
	if err != nil {
		t.Fatal(err)
	}
	l := slog.New(slog.DiscardHandler)
	c, err := adapter.NewJev(env, l, nil)
	if err != nil {
		t.Fatal(err)
	}
	var falseAccept, falseReject, articleOnlyErrors int
	for _, e := range examples {
		p := domain.RawPost{Title: e.Title, URL: e.URL, Content: e.Content}
		if e.HTML != "" {
			p.Content = e.HTML
			setMarkdown(l, &p)
		}
		state := qualityState(p)
		scores, err := judge(t.Context(), c, l, state)
		if err != nil {
			t.Fatal(err)
		}
		path, reason := scores.decide(e.Primary)
		if (scores["article"] >= articleThreshold) != *e.Accept {
			articleOnlyErrors++
		}
		t.Logf("%s words=%s expected=%t path=%s %s %v", e.Title, state["words"], *e.Accept, path, reason, scores)
		if e.WantPath != "" && path != e.WantPath {
			t.Errorf("%s: expected %s, got %q", e.Title, e.WantPath, path)
		}
		if path != "" && !*e.Accept {
			falseAccept++
		}
		if path == "" && *e.Accept {
			falseReject++
		}
	}
	t.Logf("n=%d article-only errors=%d false accepts=%d false rejects=%d", len(examples), articleOnlyErrors, falseAccept, falseReject)
	if falseAccept+falseReject > 0 {
		t.Fail()
	}
}
