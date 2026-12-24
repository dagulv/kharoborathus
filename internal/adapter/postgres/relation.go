package postgres

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

func folded(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func prepareEntities(article string, extracted []ExtractedEntity) (ordinary, people []ExtractedEntity) {
	text := folded(article)
	var n, p int
	for _, e := range extracted {
		e.Kind = folded(e.Kind)
		if e.Kind == domain.PersonKind {
			p++
			if p > 3 {
				continue
			}
		} else {
			n++
			if n > maxEntities {
				continue
			}
		}
		e.Key = discovery.TagKey(e.Key)
		e.Term = strings.Join(strings.Fields(e.Term), " ")
		if strings.Trim(e.Key, "_") == "" || !slices.Contains(domain.EntityKinds, e.Kind) || !grounded(text, strings.ToLower(e.Term)) {
			continue
		}
		e.Name = strings.Join(strings.Fields(e.Name), " ")
		if e.Name == "" {
			e.Name = e.Term
		}
		if utf8.RuneCountInString(e.Name) > maxEntityName {
			e.Name = string([]rune(e.Name)[:maxEntityName])
		}
		if e.Relevance != nil {
			r := min(max(*e.Relevance, 0), 100)
			e.Relevance = &r
		}
		if e.Sentiment != nil {
			v := min(max(*e.Sentiment, -1), 1)
			e.Sentiment = &v
		}
		if e.Kind == domain.PersonKind {
			people = append(people, e)
		} else {
			ordinary = append(ordinary, e)
		}
	}
	return
}

type linkPlan struct {
	candidates  []entityCandidate
	answer      map[string]string
	kinds       map[string]string
	terms       map[string][]string
	stored      map[string][]string
	needsAnchor map[string]bool
	locks       []string
	identifiers []IdentifierKey
}

// Resolve without writes, then repeat under the complete set of locks. A
// concurrent merge or suffix allocation may require a new transaction.
func (s *EntityStore) LinkGraph(ctx context.Context, tx pgx.Tx, post domain.Post, trusted bool, article string, extracted []ExtractedEntity, relations []domain.ExtractedRelation) ([]domain.LinkedEntity, []domain.ValidatedAssertion, error) {
	ordinary, people := prepareEntities(article, extracted)
	at := PostTime(post)
	relations = relations[:min(8, len(relations))]
	prior, err := previousKeys(ctx, tx, post.ID)
	if err != nil {
		return nil, nil, err
	}
	stage := func() (*linkPlan, error) {
		plan := &linkPlan{
			answer: map[string]string{}, kinds: map[string]string{}, terms: map[string][]string{},
			stored: map[string][]string{}, needsAnchor: map[string]bool{},
		}
		for _, e := range ordinary {
			key, err := plan.resolve(ctx, tx, e, at)
			if err != nil {
				return nil, err
			}
			if err := plan.add(ctx, tx, e, key, post.Lang, trusted); err != nil {
				return nil, err
			}
		}
		for _, e := range people {
			key, err := plan.person(ctx, tx, e, post, article, relations, at, trusted)
			if err != nil {
				return nil, err
			}
			if err := plan.add(ctx, tx, e, key, post.Lang, trusted); err != nil {
				return nil, err
			}
		}
		return plan, nil
	}
	draft, err := stage()
	if err != nil {
		return nil, nil, err
	}
	locks := slices.Compact(slices.Sorted(slices.Values(append(draft.locks, prior...))))
	for _, key := range locks {
		if err := lockEntity(ctx, tx, key); err != nil {
			return nil, nil, err
		}
	}
	if err := lockIdentifiers(ctx, tx, draft.identifiers); err != nil {
		return nil, nil, err
	}
	plan, err := stage()
	if err != nil {
		return nil, nil, err
	}
	for _, key := range plan.locks {
		if !slices.Contains(locks, key) {
			return nil, nil, ErrGraphRetry
		}
	}
	facts := plan.validate(article, relations, at)
	linked, err := s.persistLinks(ctx, tx, post, trusted, plan.candidates, plan.terms)
	return linked, facts, err
}

func (p *linkPlan) resolve(ctx context.Context, tx pgx.Tx, e ExtractedEntity, at time.Time) (string, error) {
	p.locks = append(p.locks, e.Key)
	var owner string
	for _, raw := range e.Verified {
		k, err := raw.normalize()
		if err != nil {
			return "", nil
		}
		p.identifiers = append(p.identifiers, k)
		key, err := LookupIdentifier(ctx, tx, k, at)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if owner != "" && key != owner {
			return "", nil
		}
		owner = key
	}
	var target string
	err := tx.QueryRow(ctx, `
 SELECT coalesce((SELECT key FROM entities WHERE key=$1),(SELECT key FROM entity_aliases WHERE alias=$1),'')
 `, e.Key).Scan(&target)
	if err != nil {
		return "", err
	}
	if owner != "" {
		if target != "" && target != owner {
			return "", nil
		}
		return owner, nil
	}
	if target != "" {
		return target, nil
	}
	var matches []string
	var collision bool
	err = tx.QueryRow(ctx, `
 SELECT array_agg(DISTINCT e.key) FILTER (WHERE e.kind=$2 AND e.enabled),
 count(*) FILTER (WHERE e.kind IN ('person',$2))>0
 FROM entity_terms t JOIN entities e USING(key) WHERE lower(t.term)=lower($1)
 `, e.Term, e.Kind).Scan(&matches, &collision)
	if err != nil {
		return "", err
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if collision {
		return "", nil
	}
	return e.Key, nil
}

func (p *linkPlan) add(ctx context.Context, tx pgx.Tx, e ExtractedEntity, key, lang string, trusted bool) error {
	if key == "" {
		return nil
	}
	p.locks = append(p.locks, key)
	var kind string
	var enabled bool
	var terms []string
	err := tx.QueryRow(ctx, `
 SELECT kind,enabled,ARRAY(SELECT term FROM entity_terms WHERE key=$1 AND lang=$2)
 FROM entities WHERE key=$1`, key, lang).Scan(&kind, &enabled, &terms)
	fresh := errors.Is(err, pgx.ErrNoRows)
	if fresh {
		if !trusted {
			return nil
		}
		kind = e.Kind
	} else if err != nil {
		return err
	} else if !enabled || (kind == domain.PersonKind) != (e.Kind == domain.PersonKind) {
		return nil
	}
	i := slices.IndexFunc(p.candidates, func(c entityCandidate) bool { return c.target == key })
	if i >= 0 && (p.kinds[key] == domain.PersonKind) != (kind == domain.PersonKind) {
		return nil
	}
	if prior, ok := p.answer[e.Key]; ok && prior != key {
		p.answer[e.Key] = ""
	} else {
		p.answer[e.Key] = key
	}
	p.terms[key] = append(p.terms[key], e.Term)
	p.stored[key] = terms
	if i >= 0 && !outranks(e.Relevance, p.candidates[i].Relevance) {
		return nil
	}
	p.kinds[key] = kind
	c := entityCandidate{ExtractedEntity: e, target: key, anchored: fresh && !domain.Relevant(e.Relevance)}
	if i < 0 {
		p.candidates = append(p.candidates, c)
	} else {
		p.candidates[i] = c
	}
	p.needsAnchor[key] = fresh && (kind == domain.PersonKind || !domain.Relevant(e.Relevance))

	return nil
}

var personSuffix = regexp.MustCompile(`_[0-9]+$`)

type roleAnchor struct {
	Key, To, Typ     string
	Title, Qualifier string
	Start, End       *time.Time
	SamePost         bool
}

func (p *linkPlan) person(ctx context.Context, tx pgx.Tx, e ExtractedEntity, post domain.Post, article string, rs []domain.ExtractedRelation, at time.Time, trusted bool) (string, error) {
	var canonical string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT key FROM entity_aliases WHERE alias=$1),$1::text)`, e.Key).Scan(&canonical)
	if err != nil {
		return "", err
	}
	base := personSuffix.ReplaceAllString(canonical, "")
	if base == "" {
		return "", nil
	}
	p.locks = append(p.locks, e.Key, base, canonical)
	rows, err := tx.Query(ctx, `
 WITH names AS (SELECT key FROM entities UNION ALL SELECT alias FROM entity_aliases)
 SELECT key FROM names WHERE key=$1 OR (starts_with(key,$1||'_') AND substr(key,length($1)+2) ~ '^[0-9]+$')`, base)
	if err != nil {
		return "", err
	}
	taken, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	p.locks = append(p.locks, taken...)
	var roles []domain.ValidatedAssertion
	for _, r := range rs {
		if discovery.TagKey(r.From) != e.Key || !domain.EdgeTypes[r.Type].Role || r.Statement == domain.StatementDeny {
			continue
		}
		to := p.answer[discovery.TagKey(r.To)]
		if a, ok := p.check(article, r, at, "", to, e.Term); ok {
			roles = append(roles, a)
		}
	}
	rows, err = tx.Query(ctx, `
 SELECT e.key,g.to_entity,g.type,coalesce(g.props->>'title',''),
 coalesce((SELECT min(nullif(a.qualifier,'')) FROM edge_assertions a
           WHERE a.edge_id=g.id AND a.superseded_at IS NULL AND a.trusted AND a.statement<>'deny'),''),
 g.valid_from,g.valid_to,
 EXISTS(SELECT 1 FROM edge_assertions a WHERE a.edge_id=g.id AND a.post_id=$2 AND a.superseded_at IS NULL AND a.statement<>'deny')
 FROM entities e JOIN edges g ON g.from_entity=e.key JOIN entities t ON t.key=g.to_entity
 WHERE e.key=ANY($1) AND e.enabled AND e.kind='person' AND t.enabled`, taken, post.ID)
	if err != nil {
		return "", err
	}
	anchors, err := pgx.CollectRows(rows, pgx.RowToStructByPos[roleAnchor])
	if err != nil {
		return "", err
	}
	scores := map[string]map[string]bool{}
	prior := map[string]bool{}
	for _, a := range anchors {
		if !domain.EdgeTypes[a.Typ].Role {
			continue
		}
		if scores[a.Key] == nil {
			scores[a.Key] = map[string]bool{}
		}
		if len(roles) == 0 {
			if p.kinds[a.To] == "company" || p.kinds[a.To] == "organization" {
				scores[a.Key][a.To] = true
			}
			continue
		}
		for _, r := range roles {
			if a.To != r.To || a.Typ != r.Type || a.Start != nil && r.ValidTo != nil && r.ValidTo.Before(*a.Start) {
				continue
			}
			title, _ := r.Props["title"].(string)
			if title != "" && a.Title != "" && folded(title) != folded(a.Title) ||
				r.Qualifier != "" && a.Qualifier != "" && folded(r.Qualifier) != folded(a.Qualifier) {
				continue
			}
			if a.End != nil && r.ValidFrom != nil && r.ValidFrom.After(*a.End) && !explicitReturn.MatchString(folded(r.Quote)) {
				continue
			}
			scores[a.Key][a.To] = true
			if a.SamePost {
				prior[a.Key] = true
			}
		}
	}
	if len(prior) == 1 {
		for key := range prior {
			return key, nil
		}
	}
	best, score := "", 0
	for key, neighbors := range scores {
		if len(neighbors) > score {
			best, score = key, len(neighbors)
		} else if len(neighbors) == score {
			best = ""
		}
	}
	if score > 0 {
		return best, nil
	}
	if len(roles) == 0 || !trusted {
		return "", nil
	}
	key := base
	for n := 2; slices.Contains(taken, key) || p.kinds[key] != ""; n++ {
		key = base + "_" + strconv.Itoa(n)
	}
	return key, nil
}

var percentPattern = regexp.MustCompile(`(?i)(?:^|[^0-9.,])([0-9]+(?:[.,][0-9]+)?) *(?:%|percent\b|procent\b)`)
var sentenceBreak = regexp.MustCompile(`[.!?]+ +`)

// Formatting around a sentence is optional. Look past it on both
// sides so inline emphasis or quotation marks cannot hide a denial.
func wholeSentences(before, span, after string) bool {
	const marks = "“”‘’«»\"'_*~\x60"
	before = strings.TrimRightFunc(before, func(r rune) bool {
		return unicode.IsSpace(r) && r != '\n' || strings.ContainsRune(marks+">#", r)
	})
	// A Markdown list marker may introduce an unpunctuated item.
	if strings.HasSuffix(before, "-") || strings.HasSuffix(before, "+") {
		before = strings.TrimRight(before[:len(before)-1], " \t")
		if before != "" && !strings.HasSuffix(before, "\n") {
			return false
		}
	}
	// A single newline can be a soft wrap inside a denial.
	if strings.HasSuffix(before, "\n") {
		before = strings.TrimRight(strings.TrimSuffix(before, "\n"), " \t\r")
	}
	left, _ := utf8.DecodeLastRuneInString(before)
	if before != "" && !strings.ContainsRune(".!?\n", left) {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(strings.TrimRight(span, marks))
	after = strings.TrimLeft(after, marks)
	if !strings.ContainsRune(".!?", last) {
		rest := strings.TrimLeft(after, ".!?"+marks)
		if rest == after {
			tail := strings.TrimLeft(after, " \t\r")
			return tail == "" || strings.HasPrefix(tail, "\n") && (strings.TrimSpace(tail) == "" ||
				strings.HasPrefix(strings.TrimLeft(tail[1:], " \t\r"), "\n"))
		}
		after = rest
	}
	r, _ := utf8.DecodeRuneInString(after)
	return after == "" || unicode.IsSpace(r)
}

func quoteSpan(article, quote string) string {
	if utf8.RuneCountInString(quote) > 400 {
		return ""
	}
	fields := strings.Fields(quote)
	if len(fields) == 0 {
		return ""
	}
	for i := range fields {
		fields[i] = regexp.QuoteMeta(fields[i])
	}
	pattern := regexp.MustCompile(`(?i)` + strings.Join(fields, `[\s\p{Z}\x85\v]+`))
	for _, loc := range pattern.FindAllStringIndex(article, -1) {
		span := article[loc[0]:loc[1]]
		if !wholeSentences(article[:loc[0]], span, article[loc[1]:]) {
			continue
		}
		if utf8.RuneCountInString(span) <= 400 && len(sentenceBreak.FindAllString(folded(span), 2)) < 2 {
			return span
		}
	}
	return ""
}

func (p *linkPlan) mentions(quote, key string) bool {
	for _, terms := range [][]string{p.terms[key], p.stored[key]} {
		for _, term := range terms {
			if wholeTerm(quote, folded(term)) {
				return true
			}
		}
	}
	return false
}

// These common errors survive a verbatim match of both names. A positive
// result still needs the ordinary grounding and type checks below.
var (
	partnershipWords = regexp.MustCompile(`\b(?:partner(?:s|ed|ing|ship|ships|skap)?|collaborat\w*|cooperat\w*|joint venture|samarbet\w*|samverk\w*|allians\w*)\b`)
	assetSeller      = regexp.MustCompile(`(?:assets?|properties|division|portfolio|business) (?:of|from) |(?:tillgångar|fastigheter|verksamhet|portfölj) (?:av|från) `)
	denialWords      = regexp.MustCompile(`\b(?:denies|denied|deny|förnekar|förnekade|dementerar|dementerade)\b`)
	futureExit       = regexp.MustCompile(`\b(?:will|plans? to|expected to|intends? to|kommer att|planerar att|framöver|avser att|ska sälja)\b`)
)

// A stage can close a transaction or replace an earlier forecast. A bare
// acquisition verb cannot establish which milestone the parties reached.
var stageWords = map[string]*regexp.Regexp{
	"announced": regexp.MustCompile(`\b(?:announc\w*|bid|offer|propos\w*|offentliggjort|aviserat|meddelar|bjuder|(?:kontant|uppköps|budplikts)?bud(?:et)?)\b`),
	"agreed":    regexp.MustCompile(`\b(?:agreed|agreement|signed|avtal\w*|undertecknat|överens|godkänt)\b`),
	"completed": regexp.MustCompile(`\b(?:completed|closed|finalized|finalised|slutfört\w*|genomfört\w*|fullföljt\w*|tillträtt)\b`),
	"cancelled": regexp.MustCompile(`\b(?:cancell?ed|terminated|abandoned|withdrawn|called off|avbrutit|avbröts|återkallat|inställt|ställt in|drar tillbaka)\b`),
	"rumoured":  regexp.MustCompile(`\b(?:rumou?r\w*|reportedly|speculat\w*|uppges|rykt\w*|enligt uppgift)\b`),
}

func supportedStatement(a domain.ValidatedAssertion, q string) bool {
	if a.Statement != domain.StatementDeny && denialWords.MatchString(q) {
		return false
	}
	if (a.Statement == domain.StatementEnd || a.Props["stage"] == "cancelled" || a.Props["stage"] == "completed") && a.ValidTo == nil && futureExit.MatchString(q) {
		return false
	}
	switch a.Type {
	case "partners_with":
		return partnershipWords.MatchString(q)
	case "acquires":
		return !assetSeller.MatchString(q)
	}
	return true
}

// A provisional person has no canonical key yet. Apply the same grounding
// and domain checks before allowing a role to influence identity resolution.
func (p *linkPlan) check(article string, r domain.ExtractedRelation, at time.Time, from, to, personTerm string) (domain.ValidatedAssertion, bool) {
	var empty domain.ValidatedAssertion
	kind := p.kinds[from]
	if personTerm != "" {
		from, kind = "\x00", domain.PersonKind
	}
	a, ok := r.Validate(from, kind, to, p.kinds[to], at)
	if !ok {
		return empty, false
	}
	a.Quote = quoteSpan(article, r.Quote)
	q := folded(a.Quote)
	if q == "" || !p.mentions(q, to) || !(p.mentions(q, from) || wholeTerm(q, folded(personTerm))) || !strings.Contains(q, folded(r.Qualifier)) {
		return empty, false
	}
	if stage, ok := a.Props["stage"].(string); ok && !stageWords[stage].MatchString(q) {
		delete(a.Props, "stage")
	}
	if !supportedStatement(a, q) || !statedDate(q, r.FromDate, at) || !statedDate(q, r.ToDate, at) {
		return empty, false
	}
	for _, k := range []string{"product", "title", "conditions", "price", "amount"} {
		if v, ok := a.Props[k].(string); ok && !wholeTerm(q, folded(v)) {
			delete(a.Props, k)
		}
	}
	if v, ok := a.Props["percent"].(float64); ok {
		delete(a.Props, "percent")
		for _, m := range percentPattern.FindAllStringSubmatch(q, -1) {
			if n, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", "."), 64); err == nil && n == v {
				a.Props["percent"] = v
			}
		}
	}
	if v, ok := r.Props["expected"].(string); ok && !statedPeriod(q, v) {
		for _, k := range []string{"expected_from", "expected_to", "expected_precision"} {
			delete(a.Props, k)
		}
	}
	return a, true
}

var monthNames = [...]string{
	`jan(?:uary|uari)?`, `feb(?:ruary|ruari)?`, `mar(?:ch|s)?`, `apr(?:il)?`,
	`ma[yj]`, `jun[ei]?`, `jul[yi]?`, `aug(?:ust|usti)?`,
	`sep(?:t|tember)?`, `o(?:c|k)t(?:ober)?`, `nov(?:ember)?`, `dec(?:ember)?`,
}

// Require evidence at the supplied precision. An unsupported date invalidates
// the assertion, since dropping it could turn an end into a closure today.
func statedDate(q, date string, at time.Time) bool {
	if date == "" || wholeTerm(q, date) {
		return true
	}
	d, precision, ok := domain.ParseEdgeDate(date)
	if !ok {
		return false
	}
	at = at.UTC()
	has := func(terms ...string) bool {
		for _, term := range terms {
			if wholeTerm(q, term) {
				return true
			}
		}
		return false
	}
	year := date[:4]
	month := `(?:` + monthNames[d.Month()-1] + `)\.?`
	var pattern string
	switch precision {
	case "year":
		return d.Year() == at.Year() && has("this year", "i år") || d.Year() == at.Year()-1 && has("last year", "i fjol", "ifjol", "förra året")
	case "month":
		if date == at.Format("2006-01") && has("this month", "denna månad", "den här månaden") {
			return true
		}
		first := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
		if date == first.AddDate(0, -1, 0).Format("2006-01") && has("last month", "förra månaden") {
			return true
		}
		pattern = month + " " + year
	case "day":
		if date == at.Format(time.DateOnly) && has("today", "idag", "i dag") {
			return true
		}
		if date == at.AddDate(0, 0, -1).Format(time.DateOnly) && has("yesterday", "igår", "i går") {
			return true
		}
		day := "0?" + strconv.Itoa(d.Day()) + `(?:st|nd|rd|th)?`
		pattern = `(?:` + day + ` (?:of )?` + month + "|" + month + " " + day + `),? ` + year
	}
	return regexp.MustCompile(`\b` + pattern + `\b`).MatchString(q)
}

var explicitReturn = regexp.MustCompile(`\b(?:return(?:s|ed|ing)?|rejoin(?:s|ed|ing)?|again|återvänder|återvände|återigen|igen)\b`)

var quarters = [...]string{
	`(?:q1|first quarter|första kvartalet)`,
	`(?:q2|second quarter|andra kvartalet)`,
	`(?:q3|third quarter|tredje kvartalet)`,
	`(?:q4|fourth quarter|fjärde kvartalet)`,
}

func statedPeriod(q, period string) bool {
	if wholeTerm(q, folded(period)) {
		return true
	}
	_, _, precision, ok := domain.ParseExpectedPeriod(period)
	if !ok || precision != "quarter" {
		return false
	}
	quarter := quarters[period[6]-'1']
	year := period[:4]
	return regexp.MustCompile(`\b(?:` + quarter + ` (?:of |år )?` + year + `|` + year + ` ` + quarter + `)\b`).MatchString(q)
}

func (p *linkPlan) validate(article string, relations []domain.ExtractedRelation, at time.Time) []domain.ValidatedAssertion {
	var facts []domain.ValidatedAssertion
	families := map[family][]domain.Assertion{}
	for _, r := range relations {
		from, to := p.answer[discovery.TagKey(r.From)], p.answer[discovery.TagKey(r.To)]
		a, ok := p.check(article, r, at, from, to, "")
		if !ok {
			continue
		}
		if p.needsAnchor[a.From] || p.needsAnchor[a.To] {
			f := family{a.From, a.Type, a.To}
			families[f] = append(families[f], domain.Assertion{ID: strconv.Itoa(len(facts)), Trusted: true, PublishedAt: at, Type: a.Type, Qualifier: a.Qualifier, Statement: a.Statement, Props: a.Props, ValidFrom: a.ValidFrom, ValidTo: a.ValidTo})
		}
		facts = append(facts, a)
	}
	// Any family involving a new endpoint has no prior history. Only
	// projected affirmative observations can justify creating it.
	var supported []family
	for f, group := range families {
		for _, projection := range domain.ProjectFamily(group) {
			if slices.ContainsFunc(group, func(a domain.Assertion) bool {
				return a.Statement != domain.StatementDeny && slices.Contains(projection.Members, a.ID)
			}) {
				supported = append(supported, f)
				if p.kinds[f.From] == domain.PersonKind && domain.EdgeTypes[f.Type].Role {
					p.needsAnchor[f.From] = false
				}
				break
			}
		}
	}
	// Resolve roles first so a rejected person cannot justify a low-score
	// company via another relationship in either direction.
	for _, f := range supported {
		if p.kinds[f.From] == domain.PersonKind && p.needsAnchor[f.From] || p.kinds[f.To] == domain.PersonKind && p.needsAnchor[f.To] {
			continue
		}
		p.needsAnchor[f.From] = false
		p.needsAnchor[f.To] = false
	}
	p.candidates = slices.DeleteFunc(p.candidates, func(c entityCandidate) bool { return p.needsAnchor[c.target] })

	return slices.DeleteFunc(facts, func(a domain.ValidatedAssertion) bool { return p.needsAnchor[a.From] || p.needsAnchor[a.To] })
}
