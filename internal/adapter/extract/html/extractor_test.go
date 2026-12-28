package html

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func TestExtractorFields(t *testing.T) {
	ctx := context.Background()
	s := site{body: "article-body", updated: "x"}
	page := []byte(s.article(4))

	rules := map[field]any{
		fieldContent:  goodRule(),
		fieldTitle:    FieldRule{Selector: str("h1.headline")},
		fieldAuthors:  FieldRule{Selector: str(".byline a")},
		fieldPostedAt: FieldRule{Selector: str("time[datetime]")},
	}

	d := domain.Domain{ID: "ruled", Metadata: domain.Metadata{Extract: make(map[string]json.RawMessage)}}
	for f, r := range rules {
		d.Metadata.Extract[string(f)], _ = json.Marshal(r)
	}

	tr := newExtractor(&idleLLM{}, nil, nil, nil, discard)

	content, err := tr.Content(ctx, discard, d, s.url(4), page)
	if err != nil || strings.Contains(content, "Läs också") || !strings.Contains(content, "Artikel 4") {
		t.Errorf("content %v: %s", err, content)
	}

	title, _ := tr.Title(ctx, discard, d, s.url(4), page)
	authors, _ := tr.Authors(ctx, discard, d, s.url(4), page)
	postedAt, _ := tr.PostedAt(ctx, discard, d, s.url(4), page)

	if title != "Rubrik nummer 4 om inflationen" || !slices.Equal(authors, []string{"Anna Svensson"}) || postedAt.Day() != 5 {
		t.Errorf("fields %q %v %v", title, authors, postedAt)
	}

	if len(tr.samples) != 0 {
		t.Errorf("collected %d domains with every rule stored", len(tr.samples))
	}

	bare := domain.Domain{ID: "bare"}

	if content, err := tr.Content(ctx, discard, bare, s.url(4), page); err != nil || !strings.Contains(content, "Artikel 4") {
		t.Errorf("generic content %v: %s", err, content)
	}

	if _, err := tr.Authors(ctx, discard, bare, s.url(4), page); err != nil {
		t.Fatal(err)
	}

	if len(tr.samples[bare.ID]) != 1 || len(tr.requested[bare.ID]) != 2 {
		t.Errorf("%d samples, requested %v", len(tr.samples[bare.ID]), tr.requested[bare.ID])
	}
}

// ruledDomain has a stored content rule.
func ruledDomain(t *testing.T, rule ContentRule) domain.Domain {
	t.Helper()

	raw, err := json.Marshal(rule)
	if err != nil {
		t.Fatal(err)
	}

	return domain.Domain{ID: "ruled", Metadata: domain.Metadata{Extract: map[string]json.RawMessage{string(fieldContent): raw}}}
}

// releaseContent has its short lead in a div of its own and ends on a web address.
func releaseContent() string {
	long := "<p>" + releaseParagraph + "</p>"

	return `<div class="content s-beq"><div class="lead"><p><strong>` + releaseLead + `</strong></p></div>` +
		`<div class="body">` + long + long + long + `</div>` +
		`<div class="footer"><p>För mer information, besök:</p><p>www.qbim.se</p></div></div>`
}

const releaseURL = "https://mfn.se/beq/a/qbim/release"

func TestReleaseIgnoresStoredContentRule(t *testing.T) {
	page := releasePage(releaseContent())
	want := strings.TrimSpace(contentGeneric(page, FieldRule{}).Content)

	for name, include := range map[string]string{
		"picks the lead":    "div.lead",
		"picks the body":    "div.body",
		"picks many":        "div.content > div",
		"picks nothing":     "div.article-body",
		"does not compile":  "div[",
		"picks outside it":  "div.share-price-widget",
		"picks the article": "article.full-item",
	} {
		t.Run(name, func(t *testing.T) {
			tr := newExtractor(&idleLLM{}, nil, nil, nil, discard)

			got, err := tr.Content(t.Context(), discard, ruledDomain(t, ContentRule{Include: str(include)}), releaseURL, page)
			if err != nil {
				t.Fatal(err)
			}

			if got != want || !strings.Contains(got, releaseLead) || !strings.Contains(got, "www.qbim.se") {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// The rule would pass on the long sidebar, but the release itself is what gets checked.
func TestReleaseChecksApplyDespiteContentRule(t *testing.T) {
	sidebar := `<div class="sidebar"><p>` + releaseParagraph + `</p><p>` + releaseParagraph + `</p></div>`
	page := releasePage(`<div class="content s-beq"><p>Kort besked.</p></div>` + sidebar)
	tr := newExtractor(&idleLLM{}, nil, nil, nil, discard)

	got, err := tr.Content(t.Context(), discard, ruledDomain(t, ContentRule{Include: str("div.sidebar")}), releaseURL, page)
	if err == nil || !strings.Contains(err.Error(), FailTooShort) {
		t.Errorf("want %s, got %v: %q", FailTooShort, err, got)
	}
}

func TestShortReleaseContentWithStoredRule(t *testing.T) {
	tr := newExtractor(&idleLLM{}, nil, nil, nil, discard)

	got, err := tr.Content(t.Context(), discard, ruledDomain(t, ContentRule{Include: str("div.article-body")}), releaseURL, releasePage(shortRelease(minOutput)))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"https://cdn.example/1.pdf", "https://cdn.example/2.pdf"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s missing: %s", want, got)
		}
	}
}

func TestStoredContentRuleWithoutOneReleaseBody(t *testing.T) {
	picked := `<div class="picked"><p>` + releaseParagraph + `</p><p>` + releaseParagraph + `</p></div>`
	body := `<div class="content s-beq"><div><p>` + releaseLead + `</p></div>` + picked + `</div>`

	for name, page := range map[string][]byte{
		"ordinary page": []byte(`<div><p>` + releaseLead + `</p>` + picked + `</div>`),
		"not a release": []byte(body),
		"release list":  releasePage(body, `<div class="content s-mfn"><p>Ett annat besked.</p></div>`),
	} {
		t.Run(name, func(t *testing.T) {
			tr := newExtractor(&idleLLM{}, nil, nil, nil, discard)

			got, err := tr.Content(t.Context(), discard, ruledDomain(t, ContentRule{Include: str("div.picked")}), releaseURL, page)
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(got, releaseParagraph) || strings.Contains(got, releaseLead) {
				t.Errorf("stored rule not used: %q", got)
			}
		})
	}
}

func TestReleasePagesTrainNoContentRule(t *testing.T) {
	llm := &fakeLLM{answers: []any{FieldRule{Reasoning: "none"}}}
	tr := newExtractor(llm, &fakeStore{}, nil, nil, discard)
	d := domain.Domain{ID: "bare"}

	for i := range ruleSamples + 4 {
		if _, err := tr.Content(t.Context(), discard, d, fmt.Sprintf("%s-%d", releaseURL, i), releasePage(releaseContent())); err != nil {
			t.Fatal(err)
		}

		wait(tr)
	}

	if llm.calls != 0 || len(tr.samples[d.ID]) != 0 {
		t.Errorf("%d llm calls, %d samples", llm.calls, len(tr.samples[d.ID]))
	}
}

func TestReleasePagesDoNotCountAsContentSamples(t *testing.T) {
	llm := &fakeLLM{answers: []any{goodRule()}}
	store := &fakeStore{}
	tr := newExtractor(llm, store, nil, nil, discard)
	d := domain.Domain{ID: "bare"}
	s := site{body: "article-body", updated: "x"}

	ordinary := func(i int) {
		t.Helper()

		if _, err := tr.Content(t.Context(), discard, d, s.url(i), []byte(s.article(i))); err != nil {
			t.Fatal(err)
		}

		wait(tr)
	}

	for i := range ruleSamples - 1 {
		ordinary(i)
	}

	for i := range ruleSamples {
		if _, err := tr.Content(t.Context(), discard, d, fmt.Sprintf("%s-%d", releaseURL, i), releasePage(releaseContent())); err != nil {
			t.Fatal(err)
		}

		wait(tr)
	}

	if llm.calls != 0 || len(tr.samples[d.ID]) != ruleSamples-1 {
		t.Fatalf("after releases: %d llm calls, %d samples", llm.calls, len(tr.samples[d.ID]))
	}

	// The eighth ordinary page still starts generation.
	ordinary(ruleSamples - 1)

	if store.rules[string(fieldContent)] == nil {
		t.Errorf("saved %v, want the content rule", store.rules)
	}
}

func TestReleasePagesStillTrainFieldRules(t *testing.T) {
	llm := &fakeLLM{answers: []any{FieldRule{Reasoning: "none"}}}
	store := &fakeStore{}
	tr := newExtractor(llm, store, nil, nil, discard)
	d := domain.Domain{ID: "bare"}
	ctx := t.Context()

	for i := range ruleSamples {
		url, page := fmt.Sprintf("%s-%d", releaseURL, i), releasePage(releaseContent())

		if _, err := tr.Content(ctx, discard, d, url, page); err != nil {
			t.Fatal(err)
		}

		wait(tr)

		if _, err := tr.Title(ctx, discard, d, url, page); err != nil {
			t.Fatal(err)
		}

		wait(tr)

		if _, err := tr.Authors(ctx, discard, d, url, page); err != nil {
			t.Fatal(err)
		}

		wait(tr)

		if _, err := tr.PostedAt(ctx, discard, d, url, page); err != nil {
			t.Fatal(err)
		}

		wait(tr)
	}

	if slices.Contains(llm.systems, prompts.content) {
		t.Error("content rule generation started")
	}

	if store.rules[string(fieldTitle)] == nil || store.rules[string(fieldContent)] != nil {
		t.Errorf("saved %v, want a title rule and no content rule", store.rules)
	}
}

func TestPaginatedWordPress(t *testing.T) {
	var article string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/wp-json/wp/v2/posts/123" || r.URL.Query().Get("_fields") != "link,content" {
			t.Errorf("unexpected request %s", r.URL)
		}
		json.NewEncoder(w).Encode(map[string]any{"link": article, "content": map[string]string{"rendered": "<p>" + strings.Repeat("Published research and findings. ", 10) + "</p><p>Second page.</p><script>noise</script>"}})
	}))
	defer server.Close()
	article = server.URL + "/story/"
	tr := newExtractor(&idleLLM{}, nil, nil, nil, discard)
	tr.client = server.Client()
	page := []byte(`<head><link rel="alternate" type="application/json" href="/wp-json/wp/v2/posts/123"></head><div class="entry-content"><p>Introduction.</p><a class="post-page-numbers">2</a></div>`)
	got, err := tr.Content(t.Context(), discard, domain.Domain{}, article, page)
	if err != nil || !strings.Contains(got, "Second page.") || strings.Contains(got, "noise") {
		t.Fatal(got, err)
	}
	if _, err := tr.Content(t.Context(), discard, domain.Domain{}, server.URL+"/other/", page); err == nil {
		t.Fatal("used the wrong article")
	}
}
