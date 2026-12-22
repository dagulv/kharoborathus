package source

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/links"
)

// Bump when changing questions, criteria or decision rules. Recorded in the article trace.
const qualityVersion = 6

func question(instructions, yes, no string) port.NoulQuestion {
	return port.NoulQuestion{Instructions: instructions, Criteria: &port.NoulCriteria{True: yes, False: no}}
}

var judgeQuestions = map[string]port.NoulQuestion{
	"article": question("Is this a self-contained article, report, essay or announcement with substantive content of its own?",
		"It makes specific points about a named subject, with concrete details, examples, findings or a conclusion.",
		"Listing, index, category, product, login or error page, or text too thin or generic to say anything specific."),
	"depth": question("Does the author develop substantial reasoning about why or how something happens?",
		"Connects premises to conclusions through mechanisms, comparisons, trade-offs or interpretation of evidence. A reader can follow and assess the argument.",
		"Introduces a textbook concept, briefly illustrates it with an anecdote, speculates in passing, or lists figures without examining them."),
	"causal_reasoning": question("Does the author explain why an outcome occurs?",
		"Traces a supported mechanism from causes to outcomes, tests an explanation against alternatives or explains how changing one factor changes another.",
		"Chronology, correlation, blame, generic speculation or a list of outcomes without explaining the mechanism."),
	"consequence_analysis": question("Does the text explain a further consequence and how it follows for a specific affected group?",
		"Shows how a development changes constraints, incentives, costs or risks for identifiable people or institutions, beyond the immediate reported result.",
		"Only counts past losses, layoffs or other direct outcomes, names affected parties, or leaves readers to infer further implications."),
	"decision_relevance": question("Does the text establish a concrete reason to revise a decision or expectation?",
		"Identifies a specific choice, obligation, forecast or assumption and explains what changes it. Binding terms, rates or deadlines can directly change available options.",
		"A surprising fact, political association, past failure or large number alone. No benchmark or explicit basis for changing expectations or action. Do not invent possible uses."),
	"transferable_insight": question("Does the article develop a principle, mechanism or framework that helps readers understand situations beyond this case?",
		"Explains a reusable relationship, when it applies and how to reason about similar cases.",
		"Isolated facts, anecdotes, generic advice or individual incidents without broader interpretation."),
	"analytical_synthesis": question("Does the author combine existing knowledge, historical examples, evidence or established theories to derive a meaningful interpretation or conclusion?",
		"Connects ideas, applies an established theory to a new context or compares competing explanations to derive a specific insight.",
		"Simply summarizes, paraphrases or lists facts without developing an interpretation."),
	"evidence": question("How well does the evidence support the central claims?",
		"Relevant data, calculations, attributable reporting or observations substantiate the claims. Explicit comparisons with measurable outcomes count. An official decision can be direct evidence.",
		"Unexplained numbers, isolated anecdotes, unsupported generalizations, incidental statistics or citations unrelated to the conclusion."),
	"information_gain": question("Does the text provide a specific finding, consequential update or non-obvious interpretation that an informed reader could use?",
		"A material development, concrete findings or a developed comparison across periods, groups or scenarios that explains a pattern or its implications. New insight can come from combining known facts. Evaluate at publication time.",
		"Familiar definitions, generic advice, incidental personal details, an obvious example, a link roundup or a paraphrase adding little insight."),
	"originality": question("Does the author contribute independent investigation, derivation or synthesis?",
		"Original calculations, critical comparison, new findings or a developed argument connecting evidence from different sources.",
		"Repeats a press release or another article, recites statistics, or attaches a familiar concept to an anecdote."),
	"references": question("Does the text use identifiable outside work to help verify or extend its argument?",
		"Substantively engages with research, reports, datasets, filings or other articles, including precise citations without hyperlinks.",
		"Links alone, navigation, calculators, promotions, passing mentions or named organizations without supporting material."),
	"event_significance": question("Does this report a specific, consequential real-world development?",
		"Concrete new decision, transaction, result, regulatory action or event with material implications for a company, market or society.",
		"Personal experience, hypothetical scenario, general commentary, advice, minor updates or a historical example used to explain a concept."),
	"material_information": question("Is this a first-hand release of material facts by the responsible institution itself?",
		"The issuer reports its own policy decision, financial results, official findings or binding action with specific material details.",
		"Third-party reporting, commentary, routine notices, meeting invitations, educational content or marketing."),
	"urgent": question("Is this news a reader would need within the hour: a new event, decision, result or announcement, published while it is still unfolding?",
		"A fresh report of something that just happened or was just announced.",
		"Analysis, opinion, background, guides, features, or coverage of something days old."),
}

var (
	doiPattern   = regexp.MustCompile(`(?i)\b10\.[0-9]{4,9}/[^\s)]+`)
	tablePattern = regexp.MustCompile(`(?m)^[ \t]*\|?[ \t]*:?-{3,}:?[ \t]*\|[ \t]*:?-{3,}`)
)

// Describe the same excerpt Jev sees. Structural signals are context, never a link quota.
func qualityState(p domain.RawPost) map[string]string {
	article := p.Content
	if r := []rune(article); len(r) > maxArticleState {
		article = string(r[:maxArticleState])
	}
	outbound := links.Outbound(article, p.URL)
	hosts := map[string]bool{}
	pdfs := 0
	for _, link := range outbound {
		hosts[links.Host(link)] = true
		path, _, _ := strings.Cut(link, "?")
		if strings.HasSuffix(strings.ToLower(path), ".pdf") {
			pdfs++
		}
	}
	paragraphs := 0
	for part := range strings.SplitSeq(article, "\n\n") {
		if strings.TrimSpace(part) != "" {
			paragraphs++
		}
	}
	return map[string]string{
		"article": article, "title": p.Title,
		"externalLinks": strconv.Itoa(len(outbound)), "externalHosts": strconv.Itoa(len(hosts)),
		"pdfLinks": strconv.Itoa(pdfs), "doiMentions": strconv.Itoa(len(doiPattern.FindAllStringIndex(article, -1))),
		"words": strconv.Itoa(len(strings.Fields(article))), "paragraphs": strconv.Itoa(paragraphs),
		"hasTable": strconv.FormatBool(tablePattern.MatchString(article)),
	}
}

type qualityScores map[string]float64

func judge(ctx context.Context, c port.Classifier, l *slog.Logger, state map[string]string) (qualityScores, error) {
	scores, err := c.Noul(ctx, l, state, judgeQuestions)
	if err != nil {
		return nil, fmt.Errorf("err classify article: %w", err)
	}
	return validateScores(scores)
}

func validateScores(scores qualityScores) (qualityScores, error) {
	for key := range judgeQuestions {
		if v, ok := scores[key]; !ok || math.IsNaN(v) || v < 0 || v > 1 {
			return nil, fmt.Errorf("%w: invalid quality score for %s", port.ErrIncomplete, key)
		}
	}
	return scores, nil
}

// Only explicitly reviewed feeds qualify. A link from a trusted article cannot inherit this permission.
var primaryFeeds = map[string]string{
	"https://riksbank.se":   "https://www.riksbank.se/sv/rss/pressmeddelanden/",
	"https://ecb.europa.eu": "https://www.ecb.europa.eu/rss/press.html",
}

func (s *Service) verifiedPrimary(ctx context.Context, p domain.RawPost) (bool, error) {
	base, err := domain.BaseURL(p.URL)
	feed, ok := primaryFeeds[base]
	if err != nil || !ok || p.DiscoveryPostID != "" {
		return false, nil
	}
	return s.SourceStore.ActiveFeed(ctx, p.SourceID, feed)
}

func (q qualityScores) usefulNews() bool {
	return q["consequence_analysis"] >= .75 || q["decision_relevance"] >= .75
}

func (q qualityScores) explains() bool {
	return q["causal_reasoning"] >= .75 || q.usefulNews()
}

// Record which analysis rule qualified a post without changing the public path.
func (q qualityScores) analysisRule() string {
	if !q.explains() {
		return ""
	}
	if q["depth"] >= .75 && q["information_gain"] >= .75 && (q["evidence"] >= .70 || q["originality"] >= .80) {
		return "standard"
	}
	if q["depth"] >= .90 && q["information_gain"] >= .80 && q["evidence"] >= .55 && q["originality"] >= .70 {
		return "strong_reasoning"
	}
	// Allow slightly weaker references only at the strong reasoning
	// thresholds for depth and originality.
	references := q["references"] >= .55 || (q["references"] >= .50 && q["depth"] >= .90 && q["originality"] >= .70)
	if q["depth"] >= .85 && q["causal_reasoning"] >= .70 && q["consequence_analysis"] >= .80 &&
		q["information_gain"] >= .55 && q["originality"] >= .55 && references && q["evidence"] >= .30 {
		return "analytical_synthesis"
	}
	return ""
}

// Return the qualifying path or the reasons each path failed.
func (q qualityScores) decide(primary bool) (string, string) {
	if q["article"] < articleThreshold {
		return "", fmt.Sprintf("score %.2f, needs %.2f", q["article"], articleThreshold)
	}
	if q.analysisRule() != "" {
		return "analysis", ""
	}
	var analysis, news []string
	if !q.explains() {
		analysis = append(analysis, "causal reasoning, consequence analysis and decision relevance all < 0.75")
	}
	if !q.usefulNews() {
		news = append(news, "consequence analysis and decision relevance both < 0.75")
	}
	if q["depth"] < .75 {
		analysis = append(analysis, "depth < 0.75")
	}
	if q["information_gain"] < .75 {
		analysis = append(analysis, "information gain < 0.75")
	}
	if q["evidence"] < .70 && q["originality"] < .80 {
		analysis = append(analysis, "evidence < 0.70 and originality < 0.80")
	}
	if q["depth"] >= .75 && q["information_gain"] >= .75 && q["evidence"] < .70 && q["originality"] < .80 {
		analysis = append(analysis, "strong reasoning requires depth ≥ 0.90, information gain ≥ 0.80, evidence ≥ 0.55 and originality ≥ 0.70")
	}
	if q["depth"] >= .85 {
		analysis = append(analysis, "synthesis requires causal reasoning ≥ 0.70, consequence analysis ≥ 0.80, information gain, originality and references ≥ 0.55 (references ≥ 0.50 with depth ≥ 0.90 and originality ≥ 0.70) and evidence ≥ 0.30")
	}
	if q["event_significance"] < .80 {
		news = append(news, "event significance < 0.80")
	}
	if q["information_gain"] < .70 {
		news = append(news, "information gain < 0.70")
	}
	if q["evidence"] < .65 {
		news = append(news, "evidence < 0.65")
	}
	if len(news) == 0 {
		return "news", ""
	}
	primaryReason := "unverified source"
	if primary {
		if q["material_information"] >= .75 {
			return "primary", ""
		}
		primaryReason = "material information < 0.75"
	}
	return "", fmt.Sprintf("Analysis (%s), news (%s), primary (%s)", strings.Join(analysis, ", "), strings.Join(news, ", "), primaryReason)
}
