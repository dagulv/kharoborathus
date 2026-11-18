package html

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReadFields(t *testing.T) {
	doc, err := parse([]byte(site{body: "article-body"}.article(4)))
	if err != nil {
		t.Fatal(err)
	}

	if got := readAuthors(doc, FieldRule{Selector: str(".byline a")}); !slices.Equal(got, []string{"Anna Svensson"}) {
		t.Errorf("authors %v", got)
	}

	if got := readPostedAt(doc, FieldRule{Selector: str("time[datetime]")}, ""); got.Day() != 5 {
		t.Errorf("posted at %v", got)
	}

	if got := readTitle(doc, FieldRule{Selector: str("h1.headline")}); got != "Rubrik nummer 4 om inflationen" {
		t.Errorf("title %q", got)
	}

	if got := readTitle(doc, FieldRule{Selector: str("h2.none")}); got != "Rubrik nummer 4 om inflationen" {
		t.Errorf("title without a match should fall back to h1, got %q", got)
	}

	if got := readAuthors(doc, FieldRule{}); got != nil {
		t.Errorf("abstained authors without meta: %v", got)
	}
}

// Only the first credited pages keep the byline class.
func credited(s site, from, n, keep int) []sample {
	out := pages(s, from, n)

	for i := keep; i < n; i++ {
		out[i].Data = []byte(strings.Replace(string(out[i].Data), `class="byline"`, `class="credit"`, 1))
	}

	return out
}

func TestValidateField(t *testing.T) {
	s := site{body: "article-body"}
	heldOut := pages(s, 10, 5)

	for f, sel := range map[field]string{fieldTitle: "h1.headline", fieldAuthors: ".byline a", fieldPostedAt: "time[datetime]"} {
		if err := validateField(f, FieldRule{Selector: str(sel)}, heldOut); err != nil {
			t.Errorf("%s %q: %v", f, sel, err)
		}
	}

	if err := validateField(fieldAuthors, FieldRule{Selector: str(".byline a")}, credited(s, 10, 5, 3)); err != nil {
		t.Errorf("authors on 3 of 5 pages: %v", err)
	}

	if err := validateField(fieldAuthors, FieldRule{Selector: str(".byline a")}, credited(s, 10, 5, 2)); err == nil {
		t.Error("authors on 2 of 5 pages passed")
	}

	if err := validateField(fieldTitle, FieldRule{Selector: str("h1.headline a")}, heldOut); err == nil {
		t.Error("title matching nothing passed")
	}

	future := pages(s, 10, 5)
	for i := range future {
		future[i].Data = []byte(strings.ReplaceAll(string(future[i].Data), "2026-09-", "2099-09-"))
	}

	if err := validateField(fieldPostedAt, FieldRule{Selector: str("time[datetime]")}, future); err == nil || !strings.Contains(err.Error(), "future") {
		t.Errorf("future posted at: %v", err)
	}
}

func TestGenerateField(t *testing.T) {
	s := site{body: "article-body"}
	good := FieldRule{Selector: str(".byline a"), Reasoning: "byline link"}
	invented := FieldRule{Selector: str(".writer a")}
	abstain := FieldRule{Reasoning: "no authors shown"}

	llm := &fakeLLM{answers: []any{abstain, good}}

	rule, err := newExtractor(llm, nil, nil, nil, slog.New(slog.DiscardHandler)).generateField(context.Background(), slog.New(slog.DiscardHandler), fieldAuthors, pages(s, 0, 8))
	if err != nil || rule.Abstained() || *rule.Selector != *good.Selector {
		t.Fatalf("rule %+v, %v", rule, err)
	}

	if !strings.Contains(llm.systems[0], "author names") {
		t.Errorf("system prompt should name the field:\n%s", llm.systems[0])
	}

	llm = &fakeLLM{answers: []any{abstain, invented}}

	rule, err = newExtractor(llm, nil, nil, nil, slog.New(slog.DiscardHandler)).generateField(context.Background(), slog.New(slog.DiscardHandler), fieldAuthors, pages(s, 0, 8))
	if err != nil || !rule.Abstained() || rule.Reasoning != abstain.Reasoning {
		t.Errorf("abstain should be a stored answer: %+v, %v", rule, err)
	}

	llm = &fakeLLM{answers: []any{invented}}

	if _, err := newExtractor(llm, nil, nil, nil, slog.New(slog.DiscardHandler)).generateField(context.Background(), slog.New(slog.DiscardHandler), fieldAuthors, pages(s, 0, 8)); !errors.Is(err, ErrNoRule) || !errors.Is(err, ErrSelectorUngrounded) {
		t.Errorf("no usable candidate: %v", err)
	}
}

func TestReadPostedAtJSONLD(t *testing.T) {
	want := time.Date(2026, 11, 17, 7, 30, 0, 0, time.UTC)

	tests := map[string]string{
		"graph": `<script type="application/ld+json">{broken</script>
			<script type="application/ld+json">{"@graph":[{"@type":"WebPage"},{"@type":"NewsArticle","datePublished":"2026-11-17T08:30:00+01:00"}]}</script>`,
		"array":      `<script type="application/ld+json">[{"@type":"WebPage"},{"@type":"NewsArticle","datePublished":"2026-11-17T08:30:00+01:00"}]</script>`,
		"object":     `<script type="application/ld+json">{"@type":"NewsArticle","datePublished":"2026-11-17T08:30:00+01:00"}</script>`,
		"media type": `<script type="Application/LD+JSON; charset=utf-8">{"datePublished":"2026-11-17T08:30:00+01:00"}</script>`,
	}

	pages := map[string]func(ld string) string{
		"head": func(ld string) string { return `<html><head>` + ld + `</head><body><p>x</p></body></html>` },
		"body": func(ld string) string { return `<html><head></head><body><p>x</p>` + ld + `</body></html>` },
	}

	for name, ld := range tests {
		for where, page := range pages {
			t.Run(name+"/"+where, func(t *testing.T) {
				doc, err := parse([]byte(page(ld)))
				if err != nil {
					t.Fatal(err)
				}

				if got := readPostedAt(doc, FieldRule{}, ""); !got.Equal(want) {
					t.Errorf("got %v, want %v", got, want)
				}
			})
		}
	}
}

func TestURLDate(t *testing.T) {
	now := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	day := func(m, d int) time.Time { return time.Date(2026, time.Month(m), d, 0, 0, 0, 0, time.UTC) }

	tests := []struct {
		url  string
		want time.Time
	}{
		{"https://www.placera.se/telegram/x-20261117", day(11, 17)},
		{"https://x.se/2026/11/17/a", day(11, 17)},
		{"https://x.se/2026/11/a", now},
		{"https://x.se/2026/10/a", time.Date(2026, 10, 31, 23, 59, 59, 0, time.UTC)},
		{"https://x.se/2026/10", time.Date(2026, 10, 31, 23, 59, 59, 0, time.UTC)},
		{"https://x.se/2024/05/12345", time.Time{}},
		{"https://x.se/2026/12/a", time.Time{}},
		{"https://x.se/a/2026-11-17-b", day(11, 17)},
		{"https://x.se/news/2026-11-17/slug", day(11, 17)},
		{"https://x.se/2026/11/25/a", time.Time{}},
		{"https://x.se/2026/12/01/a", time.Time{}},
		{"https://x.se/1999/01/01/a", time.Time{}},
		{"https://x.se/a/12345678", time.Time{}},
		{"https://x.se/a/12026-11-17", time.Time{}},
		{"https://x.se/a/2026-11-170", time.Time{}},
	}

	for _, tt := range tests {
		if got := urlDate(tt.url, now); !got.Equal(tt.want) {
			t.Errorf("%s: got %v, want %v", tt.url, got, tt.want)
		}
	}
}

func TestReadPostedAtURL(t *testing.T) {
	doc, err := parse([]byte(`<html><head><title>x</title></head><body><p>x</p></body></html>`))
	if err != nil {
		t.Fatal(err)
	}

	want := time.Date(2024, 5, 17, 0, 0, 0, 0, time.UTC)
	if got := readPostedAt(doc, FieldRule{}, "https://x.se/2024/05/17/a"); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestReadPostedAtOrder(t *testing.T) {
	doc, err := parse([]byte(`<html><head>
		<meta property="article:published_time" content="2026-11-10T10:00:00Z">
		<script type="application/ld+json">{"datePublished":"2026-11-17T08:30:00Z"}</script>
		</head><body><p>x</p></body></html>`))
	if err != nil {
		t.Fatal(err)
	}

	want := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	if got := readPostedAt(doc, FieldRule{}, "https://x.se/2026/11/17/a"); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
