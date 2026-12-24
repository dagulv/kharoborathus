package enrich

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func TestSystemPrompt(t *testing.T) {
	for _, s := range []string{"summary", "tags", "events:", "categories:", "quarterly_report", "entities:", "strategy", "No people"} {
		if !strings.Contains(systemPrompt, s) {
			t.Errorf("system prompt misses %q", s)
		}
	}

	if strings.Contains(systemPrompt, "earnings_report") {
		t.Error("system prompt still has earnings_report")
	}
}

func TestPromptEntityScores(t *testing.T) {
	for _, s := range []string{
		"At most five entities",
		"90 to 100", "60 to 89", "20 to 59", "0 to 19",
		"relevance", "sentiment", "-1 to 1",
		"No sentiment or market direction",
	} {
		if !strings.Contains(systemPrompt, s) {
			t.Errorf("system prompt misses %q", s)
		}
	}

	for _, s := range []string{"never ones mentioned in passing", "At most eight entities"} {
		if strings.Contains(systemPrompt, s) {
			t.Errorf("system prompt still has %q", s)
		}
	}
}

func TestUserPrompt(t *testing.T) {
	keys := make([]string, 400)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%d", i)
	}

	_, p, err := promptsFor(domain.Post{Lang: "sv", Title: "Volvo köper", Authors: []string{"TT", "Anna Berg"}, Content: strings.Repeat("å", 25_000)}, keys, []string{"acquisition"}, []string{"energy", "finance"}, []string{"volvo_cars", "northvolt"}, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range []string{"Language: sv", "k299", "Quality tag keys: acquisition", "Categories: energy, finance", "Title: Volvo köper", "Authors: TT, Anna Berg", "Existing entity keys: volvo_cars, northvolt"} {
		if !strings.Contains(p, s) {
			t.Errorf("user prompt misses %q", s)
		}
	}

	if strings.Contains(p, "k300") || strings.Count(p, "å") != 20_000 {
		t.Errorf("caps not applied: k300 %v, runes %d", strings.Contains(p, "k300"), strings.Count(p, "å"))
	}
}

func TestUserPromptNoCategories(t *testing.T) {
	_, p, err := promptsFor(domain.Post{Lang: "sv", Content: "text"}, nil, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range []string{"Categories: none", "Authors: unknown", "Existing entity keys: none"} {
		if !strings.Contains(p, s) {
			t.Errorf("user prompt misses %q", s)
		}
	}
}

func TestGraphPrompts(t *testing.T) {
	fetch := time.Date(2026, 12, 24, 17, 0, 0, 0, time.FixedZone("CET", 3600))
	future := fetch.Add(time.Hour)
	post := domain.Post{FetchedAt: fetch, PostedAt: &future}
	system, user, err := promptsFor(post, nil, nil, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"No company, person, product or place names", "three people", "five non-people", "eight relations", "quote", "qualifier", "from_date", "to_date", "deny", "change", "end", "assert", "conditions", "expected", "YYYY-Q1", "subject to approval", "denies", "asset seller", "Markdown", "future exit"} {
		if !strings.Contains(system, s) {
			t.Errorf("missing %q", s)
		}
	}
	for typ, rule := range domain.EdgeTypes {
		for _, s := range append([]string{typ}, rule.Props...) {
			if !strings.Contains(system, s) {
				t.Errorf("missing %q", s)
			}
		}
	}
	if strings.Contains(system, "No people") || strings.Contains(system, "At most five entities") || !strings.Contains(user, "2026-12-24T16:00:00Z") {
		t.Fatalf("graph prompt conflict %s", user)
	}
	base, user, err := promptsFor(post, nil, nil, nil, nil, false)
	if err != nil || base != systemPrompt || strings.Contains(base+user, "relations:") || strings.Contains(user, "2026-") {
		t.Fatal("graph instructions leaked", err)
	}
}
