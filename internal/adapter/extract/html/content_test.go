package html

import (
	"slices"
	"strings"
	"testing"
)

func TestContentRule(t *testing.T) {
	s := site{body: "article-body", updated: "Uppdaterad 08:12"}

	e, err := content(goodRule(), FieldRule{}, []byte(s.article(4)))
	if err != nil {
		t.Fatal(err)
	}

	if !e.OK() {
		t.Fatalf("expected ok, got %v", e)
	}

	for _, gone := range []string{"Läs också", "inkorg", "Uppdaterad", "Relaterad", "Kommentarer"} {
		if strings.Contains(e.Text, gone) {
			t.Errorf("%q left in output", gone)
		}
	}

	if strings.Contains(e.Content, "class=") || strings.Contains(e.Content, "data-testid") {
		t.Errorf("attributes should be stripped: %s", e.Content)
	}
}

func TestContentRuleFailures(t *testing.T) {
	s := site{body: "article-body", updated: "Uppdaterad 08:12"}
	page := []byte(s.article(1))

	cases := map[string]struct {
		rule func(ContentRule) ContentRule
		fail string
	}{
		"no match": {func(r ContentRule) ContentRule { r.Include = str("div.story"); return r }, FailIncludeNone},
		"many":     {func(r ContentRule) ContentRule { r.Include = str("p"); return r }, FailIncludeMany},
		"title": {func(r ContentRule) ContentRule {
			r.Include = str("div.article-wrap")
			r.Exclude = []string{"aside", ".comments", ".promo", ".newsletter-cta", ".updated", ".byline", "time"}
			return r
		}, FailTitleRepeated},
		"strip": {func(r ContentRule) ContentRule { r.StripAfter = str("p"); return r }, FailTooShort},
	}

	for name, c := range cases {
		e := contentRule(mustCompile(t, c.rule(goodRule())), FieldRule{}, page)

		if !slices.Contains(e.Failures, c.fail) {
			t.Errorf("%s: expected %s, got %v", name, c.fail, e.Failures)
		}
	}
}

func TestImagePolicy(t *testing.T) {
	s := site{body: "article-body", updated: "x"}
	r := goodRule()
	r.Exclude = []string{".newsletter-cta"}

	if e := contentRule(mustCompile(t, r), FieldRule{}, []byte(s.article(1))); !strings.Contains(e.Content, "<img") {
		t.Error("keep dropped the image")
	}

	r.ImagePolicy = ImageDrop

	if e := contentRule(mustCompile(t, r), FieldRule{}, []byte(s.article(1))); strings.Contains(e.Content, "<img") || strings.Contains(e.Content, "<figure") {
		t.Error("drop kept the image")
	}
}

func TestSanity(t *testing.T) {
	long := strings.Repeat("Ett stycke text om något viktigt. ", 20)

	cases := map[string]struct {
		e    extraction
		fail string
	}{
		"paywall":      {extraction{Text: long + "Bli prenumerant för att läsa vidare."}, FailPaywall},
		"unterminated": {extraction{Text: long + "och sedan"}, FailUnterminated},
		"links":        {extraction{Text: long, linkDensity: 0.3}, FailLinkDensity},
		"short":        {extraction{Text: "Kort."}, FailTooShort},
		"title":        {extraction{Text: "Rubriken här\n\n" + long, Title: "Rubriken här!"}, FailTitleRepeated},
	}

	for name, c := range cases {
		sanity(&c.e)

		if !slices.Contains(c.e.Failures, c.fail) {
			t.Errorf("%s: expected %s, got %v", name, c.fail, c.e.Failures)
		}
	}

	ok := extraction{Text: long + `"Citat."`}
	if sanity(&ok); !ok.OK() {
		t.Errorf("expected ok, got %v", ok.Failures)
	}
}

func mustCompile(t *testing.T, r ContentRule) *compiledRule {
	t.Helper()

	c, err := compile(r)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func TestWordPressSingleEntry(t *testing.T) {
	prose := strings.Repeat("The research shows higher household savings. ", 7)
	sidebar := strings.Repeat("<p>Author biography with more words, commas, and numbers than the post itself.</p>", 25)
	for _, class := range []string{"entry-content", "wp-block-post-content"} {
		page := `<div class="textwidget">` + sidebar + `</div><div class="` + class + `"><p>` + prose + `</p>
  <div class="sharedaddy">Gilla detta</div><p>Closing <a href="/reference">citation</a>.</p>
  <div id="jp-relatedposts"><h3>Relaterade</h3></div></div><div class="comment-content">` + sidebar + `</div>`
		e := contentGeneric([]byte(page), FieldRule{})
		if !e.OK() || e.Text != strings.TrimSpace(prose)+"\n\nClosing citation." || !strings.Contains(e.Content, `href="/reference"`) {
			t.Errorf("%s: %v %s", class, e.Failures, e.Text)
		}
	}
}
func TestWordPressChecks(t *testing.T) {
	prose := strings.Repeat("Detail about the study and its evidence. ", 7)
	for _, tc := range []struct{ name, body, fail string }{
		{"short", "Too short.", FailTooShort},
		{"truncated", prose + "ends abruptly", FailUnterminated},
		{"paywall", prose + "Subscribe to continue.", FailPaywall},
		{"caption", prose + `<figure><img src="a"><figcaption>Chart label</figcaption></figure>`, ""},
		{"cut before chart", prose + `unfinished<figure><figcaption>Chart label</figcaption></figure>`, FailUnterminated},
		{"paywall in caption", prose + `<figure><figcaption>Subscribe to continue</figcaption></figure>`, FailPaywall},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := contentGeneric([]byte(`<div class="entry-content">`+tc.body+`</div><aside><p>`+prose+`</p></aside>`), FieldRule{})
			if tc.fail == "" {
				if !e.OK() || !strings.Contains(e.Content, "Chart label") {
					t.Fatal(e.Failures, e.Content)
				}
			} else if !slices.Contains(e.Failures, tc.fail) {
				t.Fatal(e.Failures, e.Text)
			}
		})
	}
}

func TestWordPressKeepsReferences(t *testing.T) {
	prose := strings.Repeat("Here is a full comparison of investment strategies. ", 10)
	page := `<div class="entry-content"><p>` + prose + `</p><ul><li><a href="/report">Portfolio report</a></li></ul><p>Conclusion.</p></div>`
	e := contentGeneric([]byte(page), FieldRule{})
	if !e.OK() || !strings.Contains(e.Content, "Portfolio report") {
		t.Fatal(e.Failures, e.Text)
	}
}

const (
	releaseLead      = "Styrelsen i Qbim Aktiebolag har idag, med stöd av bemyndigandet från årsstämman den 1 juni 2026, beslutat om en riktad nyemission av högst 8 000 000 aktier."
	releaseParagraph = "Emissionen riktas till ett antal investerare, vilka har åtagit sig att teckna aktier till en teckningskurs om 2,50 SEK per aktie, motsvarande den rådande marknadskursen."
)

func releasePage(contents ...string) []byte {
	page := `<div class="share-price-widget"><p>Antal aktier 415 218</p></div>`
	for _, c := range contents {
		page += `<article class="full-item" id="a1"><h1 class="title"><a href="/a/qbim">Qbim beslutar om nyemission</a></h1><div class="publish-date">2026-11-10 20:27:37</div>` + c + `</article>`
	}

	return []byte(page)
}

func TestReleaseBody(t *testing.T) {
	long := "<p>" + releaseParagraph + "</p>"
	beq := `<div class="content s-beq"><div><p><strong>` + releaseLead + `</strong></p></div>` +
		`<div><p><strong>Sammanfattning av Emissionen</strong></p><ul><li>Högst 8 000 000 aktier.</li></ul>` + long + long + long + `</div>` +
		`<div><p>För mer information, besök:</p><p>www.qbim.se</p></div>`
	mfn := `<div class="content s-mfn"><div class="mfn-preamble"><p><strong>` + releaseLead + `</strong></p></div>` +
		`<div class="mfn-body"><p><strong>Sammanfattning av Emissionen</strong></p><ul><li>Högst 8 000 000 aktier.</li></ul>` + long + long + long + `</div>` +
		`<div class="mfn-footer mfn-attachment"><p>För mer information, besök:</p><p>www.qbim.se</p>`
	attachment := `<p><strong>Bifogade filer</strong></p><a href="https://cdn.example/x.pdf">Release-name.pdf</a>`

	body := []string{releaseLead, "Sammanfattning av Emissionen", "Högst 8 000 000 aktier.", releaseParagraph, releaseParagraph, releaseParagraph, "För mer information, besök:", "www.qbim.se"}
	attached := append(slices.Clone(body), "Bifogade filer", "Release-name.pdf")

	for _, tc := range []struct {
		name, content string
		want          []string
	}{
		{"s-beq web address", beq + `</div>`, body},
		{"s-beq attachment", beq + `<div>` + attachment + `</div></div>`, attached},
		{"s-mfn web address", mfn + `</div></div>`, body},
		{"s-mfn attachment", mfn + attachment + `</div></div>`, attached},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := contentGeneric(releasePage(tc.content), FieldRule{})

			if !e.OK() {
				t.Errorf("expected ok, got %v", e.Failures)
			}

			if want := strings.Join(tc.want, "\n\n"); e.Text != want {
				t.Errorf("got %q, want %q", e.Text, want)
			}

			if len(tc.want) == len(attached) && !strings.Contains(e.Content, `href="https://cdn.example/x.pdf"`) {
				t.Errorf("attachment link dropped: %s", e.Content)
			}
		})
	}
}

func TestReleaseBodyChecks(t *testing.T) {
	prose := "<p>" + strings.Repeat(releaseParagraph+" ", 3) + "</p>"
	address := `<p>www.qbim.se</p>`
	links := func(n int) string {
		return `<p><a href="/a">` + strings.Repeat("Läs mer om emissionen här. ", n) + `</a></p>`
	}

	// An empty fail means the release passes.
	for _, tc := range []struct{ name, body, fail string }{
		{"empty", "", FailTooShort},
		{"short", "<p>Kort besked.</p>" + address, FailTooShort},
		{"paywall", prose + "<p>Bli prenumerant för att läsa vidare.</p>" + address, FailPaywall},
		{"links", prose + links(10) + address, ""},
		{"links and paywall", prose + links(30) + "<p>Bli prenumerant för att läsa vidare.</p>", FailPaywall},
		{"links and too long", links(8000), FailTooLong},
		{"links and too short", "<p>Kort.</p>" + links(5), FailTooShort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := contentGeneric(releasePage(`<div class="content s-beq">`+tc.body+`</div>`), FieldRule{})

			var want []string
			if tc.fail != "" {
				want = []string{tc.fail}
			}

			if !slices.Equal(e.Failures, want) {
				t.Errorf("expected %v, got %v: %.300q", want, e.Failures, e.Text)
			}
		})
	}
}

// shortRelease is a release body of n characters, over a quarter of them in two attachment links.
func shortRelease(n int) string {
	const (
		first  = "qbim-pressmeddelande-emission.pdf"
		second = "qbim-bilaga-villkor-emission.pdf"
	)
	// Two blank lines of two characters separate the three blocks.
	lead := "Qbim " + strings.Repeat("a", n-len(first)-len(second)-4-6) + "."

	return `<div class="content s-mfn"><p>` + lead + `</p><p><a href="https://cdn.example/1.pdf">` + first +
		`</a></p><p><a href="https://cdn.example/2.pdf">` + second + `</a></p></div>`
}

func TestShortReleaseWithAttachments(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		want []string
	}{
		{"200 characters", minOutput, nil},
		{"199 characters", minOutput - 1, []string{FailTooShort}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := contentGeneric(releasePage(shortRelease(tc.n)), FieldRule{})

			if e.Len() != tc.n || e.linkDensity < maxLinkDensity {
				t.Fatalf("fixture: %d characters, link density %.2f", e.Len(), e.linkDensity)
			}

			if !slices.Equal(e.Failures, tc.want) {
				t.Errorf("expected %v, got %v: %q", tc.want, e.Failures, e.Text)
			}
		})
	}
}

func TestLinkDensityWithoutOneReleaseBody(t *testing.T) {
	body := "<p>" + releaseParagraph + "</p><p>" + releaseParagraph + `</p><p><a href="/a">` +
		strings.Repeat("Läs mer om emissionen här. ", 10) + "</a></p>"
	release := `<div class="content s-beq">` + body + `</div>`

	for name, page := range map[string][]byte{
		"single entry":  []byte(`<div class="entry-content">` + body + `</div>`),
		"release list":  releasePage(release, release),
		"not a release": []byte(`<div class="content s-beq">` + body + `</div>`),
	} {
		t.Run(name, func(t *testing.T) {
			e := contentGeneric(page, FieldRule{})

			if !slices.Contains(e.Failures, FailLinkDensity) {
				t.Errorf("expected %s, got %v: %q", FailLinkDensity, e.Failures, e.Text)
			}
		})
	}
}

func TestReleaseListingIsNotOneBody(t *testing.T) {
	first := `<div class="content s-beq"><div><p>` + releaseLead + `</p></div><div><p>` + releaseParagraph + `</p><p>` + releaseParagraph + `</p><p>www.qbim.se</p></div></div>`
	second := `<div class="content s-mfn"><div class="mfn-body"><p>Ett annat bolag meddelar något helt annat i dag.</p></div></div>`

	e := contentGeneric(releasePage(first, second), FieldRule{})

	if want := releaseParagraph + "\n\n" + releaseParagraph + "\n\nwww.qbim.se"; e.Text != want {
		t.Errorf("got %q, want %q", e.Text, want)
	}

	if !slices.Equal(e.Failures, []string{FailUnterminated}) {
		t.Errorf("expected only %s, got %v", FailUnterminated, e.Failures)
	}
}

func TestUnterminatedWithoutReleaseBody(t *testing.T) {
	prose := "<p>" + releaseParagraph + "</p><p>" + releaseParagraph + "</p><p>www.qbim.se</p>"

	for name, page := range map[string]string{
		"no container":      `<div>` + prose + `</div>`,
		"outside full item": `<div class="content s-beq">` + prose + `</div>`,
		"other content":     `<article class="full-item"><div class="content">` + prose + `</div></article>`,
		"nested deeper":     `<article class="full-item"><div><div class="content s-mfn">` + prose + `</div></div></article>`,
	} {
		t.Run(name, func(t *testing.T) {
			e := contentGeneric([]byte(page), FieldRule{})

			if !slices.Contains(e.Failures, FailUnterminated) {
				t.Errorf("expected %s, got %v: %q", FailUnterminated, e.Failures, e.Text)
			}
		})
	}
}
