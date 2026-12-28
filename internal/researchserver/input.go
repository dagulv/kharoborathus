package researchserver

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	profile "github.com/dagulv/kharoborathus/agents/research"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/verification"
	"golang.org/x/text/unicode/norm"
)

const inputLimit = 96000

type historyDoc struct {
	RawID     string          `json:"rawId"`
	Revision  int64           `json:"revision"`
	URL       string          `json:"url"`
	Title     string          `json:"title"`
	Published string          `json:"published"`
	Recorded  string          `json:"recorded"`
	Digest    string          `json:"digest"`
	Evidence  historyEvidence `json:"evidence"`
}

type historyEvidence struct {
	Kind      string            `json:"kind"`
	Quotes    []string          `json:"quotes"`
	Relations []historyRelation `json:"relations"`
}

type historyRelation struct {
	From            string `json:"from"`
	Type            string `json:"type"`
	To              string `json:"to"`
	Quote           string `json:"quote"`
	IssuerPublished bool   `json:"issuerPublished,omitempty"`
}

// at is zero for an undated document.
func (d historyDoc) at() time.Time {
	t, _ := time.Parse(time.RFC3339, d.Published)
	return t
}

// group is shared by simultaneous copies of one release.
func (d historyDoc) group() string {
	return d.Published + " " + strings.ToLower(strings.Join(strings.Fields(d.Title), " "))
}

var (
	roleTypes    = []string{"employed_by", "board_member_of"}
	companyTypes = []string{"partners_with", "supplies", "certified_adviser_for", "issuing_agent_for", "subsidiary_of", "competes_with"}
	companyForms = []string{"ab", "asa", "a/s", "oy", "ltd", "inc", "gmbh", "fund", "fond", "bank", "capital", "invest", "holding", "kommun", "stiftelse"}
	legalForms   = []string{"ab", "aktiebolag", "asa", "as", "oy", "oyj", "ltd", "limited", "inc", "gmbh", "publ"}
	// Middle words that are too common to identify anyone.
	commonWords = []string{"af", "av", "de", "den", "der", "di", "du", "la", "le", "per", "van", "von"}
	// NFD does not decompose these.
	nordic   = strings.NewReplacer("æ", "a", "ø", "o")
	nameWord = regexp.MustCompile(`[\pL\pN\p{Mn}\x{ad}]+`)

	companyEnd = regexp.MustCompile(`(?i)(?:\s+(?:ab|aktiebolag))?(?:\s*\(publ\))?\s*$`)

	ceoDoubt = regexp.MustCompile(`\b(?:former|formerly|acting|interim|vice|deputy|tidigare|avgaende|tillforordnad|stf|bitr|ex|t\.?\s*f|f\.?\s*d)\b`)
)

// folded makes a name match its URL slug.
func folded(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\u00ad' || unicode.Is(unicode.Mn, r):
			return -1
		case unicode.IsSpace(r):
			return ' '
		}
		return r
	}, norm.NFD.String(s))
	return nordic.Replace(strings.ToLower(s))
}

func words(s string) []string {
	return strings.FieldsFunc(folded(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func nameKey(s string) string { return strings.Join(words(s), " ") }

func isCompany(name string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '/'
	}), func(w string) bool { return slices.Contains(companyForms, w) })
}

func (w *work) issuerNames() []string {
	_, name := w.issuerRow()
	return slices.DeleteFunc([]string{name, w.p.Ticker, strings.ReplaceAll(w.p.Company, "_", " ")}, func(s string) bool { return s == "" })
}

func (w *work) isIssuer(s string) bool {
	_, name := w.issuerRow()
	return verification.IssuerName(s, w.p.Company, w.p.Ticker, name)
}

// released reports whether the issuer published person as its CEO or board member.
func (w *work) released(r historyRelation, person string) bool {
	org := r.To
	if person == r.To {
		org = r.From
	}
	if !r.IssuerPublished || !w.isIssuer(org) || isCompany(person) || len(words(person)) == 0 {
		return false
	}
	// Other executives are also employed_by.
	return r.Type == "board_member_of" || r.Type == "employed_by" && w.isCEO(person, r.Quote)
}

// isCEO accepts a title next to the name only in known surroundings. In
// "A, VD, B, CFO" the title is also next to B.
func (w *work) isCEO(person, quote string) bool {
	quote = folded(quote)
	if ceoDoubt.MatchString(quote) {
		return false
	}
	var names []string
	for _, s := range w.issuerNames() {
		names = append(names, regexp.QuoteMeta(folded(s)))
	}
	const title = `(?:vd|ceo|verkstallande direktor|chief executive officer)`
	const start, end = `(?:^|[^\pL\pN-])`, `(?:[^\pL\pN-]|$)`
	us := `(?:` + strings.Join(names, "|") + `)`
	who := regexp.QuoteMeta(folded(person))
	// After a comma, as in "CFO, A, VD, B", the title may belong to B.
	const first = `(?:^\s*|[^\pL\pN\s,-]\s*|[^\s,]\s+)`
	after := first + who + `,?\s+` + title +
		`(?:\s*(?:$|[,.;)])|\s+(?:och|and|&|tel|telefon|mobil|phone|e-post|epost|e-mail|email|(?:(?:i|for|of|at|in|hos|pa)\s+)?` + us + `)` + end + `)`
	before := `(?:(?:^|[:;(]\s*|\pL{4,}[.!?]\s+|` + start + us + `\s+)` + title + `:?|` +
		start + `(?:sager|enligt|says|bolagets|foretagets|koncernens|company's|` + us + `(?::?s|'s))\s+` + title + `:?)\s+` + who + end
	return regexp.MustCompile(after + `|` + before).MatchString(quote)
}

func privateGap(typ string) string {
	if slices.Contains(roleTypes, typ) {
		return "private_role_removed"
	}
	return "private_party_removed"
}

type people struct {
	published map[string]bool
	private   map[string]bool // Single words, mostly surnames.
	companies map[string]bool // One-word company names.
}

// oneWordName strips legal forms. It is empty unless one word is left.
func oneWordName(name string) (word string, stripped bool) {
	f := strings.Fields(strings.ReplaceAll(name, "(", " ("))
	n := len(f)
	for ; n > 1; n-- {
		form := strings.Trim(f[n-1], "()")
		// "As" is a surname.
		if form != "AS" && (strings.EqualFold(form, "as") || !slices.Contains(legalForms, strings.ToLower(form))) {
			break
		}
	}
	if n != 1 || len(words(f[0])) != 1 {
		return "", false
	}
	return strings.ToLower(f[0]), len(f) > 1
}

// releaseCompanies uses the address: Core flags only roles as issuer published.
func (w *work) releaseCompanies(docs []historyDoc) map[string]bool {
	companies := map[string]bool{}
	for _, d := range docs {
		if !slices.ContainsFunc(w.p.Queries, func(q string) bool { return discovery.ReleaseList(q) && verification.Origin(d.URL, q) }) {
			continue
		}
		for _, r := range d.Evidence.Relations {
			for _, name := range []string{r.From, r.To} {
				if word, full := oneWordName(name); full {
					companies[word] = true
				}
			}
		}
	}
	known := slices.Concat(w.edgePersons(), w.p.Private)
	for _, d := range docs {
		for _, r := range d.Evidence.Relations {
			for _, name := range w.persons(r, nil) {
				_, full := oneWordName(name)
				if slices.Contains(roleTypes, r.Type) || !full && len(words(name)) > 1 {
					known = append(known, name)
				}
			}
		}
	}
	taken := words(strings.Join(known, " "))
	maps.DeleteFunc(companies, func(word string, _ bool) bool { return slices.Contains(taken, nameKey(word)) })
	return companies
}

func (w *work) people(docs []historyDoc) people {
	p := people{published: map[string]bool{}, private: map[string]bool{}, companies: w.releaseCompanies(docs)}
	type party struct{ name, proper string }
	var private []party
	for _, d := range docs {
		for _, r := range d.Evidence.Relations {
			for _, name := range w.persons(r, p.companies) {
				if w.released(r, name) {
					p.published[nameKey(name)] = true
					continue
				}
				w.gap(privateGap(r.Type))
				private = append(private, party{name, properName(name)})
				if slices.Contains(roleTypes, r.Type) {
					private = append(private, party{name, name})
				}
			}
		}
	}
	// Both forms, since "grundaren, Eva Ek" has the surname only in the proper one.
	for _, name := range w.edgePersons() {
		if !p.published[nameKey(name)] {
			w.gap("private_party_removed")
			private = append(private, party{name, properName(name)}, party{name, name})
		}
	}
	// Texts about the issuer must survive.
	skip := slices.Concat(legalForms, words(strings.Join(w.issuerNames(), " ")))
	for _, x := range private {
		if !p.published[nameKey(x.name)] {
			p.hide(x.name, x.proper, skip)
		}
	}
	// The operator's list wins over a published role.
	for _, name := range w.p.Private {
		w.gap("private_party_removed")
		p.hide(name, name, skip)
	}
	return p
}

// properName drops words like "via bolag". It is empty if no other word is left.
func properName(name string) string {
	return strings.TrimLeft(nameWord.ReplaceAllStringFunc(name, func(word string) string {
		if r, _ := utf8.DecodeRuneInString(word); unicode.IsLower(r) && !strings.ContainsFunc(word, unicode.IsUpper) {
			return ""
		}
		return word
	}), " ,")
}

func (p people) hide(name, proper string, skip []string) {
	surname, _, inverted := strings.Cut(proper, ",")
	n := slices.DeleteFunc(words(surname), func(word string) bool { return len(word) == 1 || slices.Contains(skip, word) })
	// A first name alone is often an ordinary word, but "Ek Invest" has none.
	all := inverted || isCompany(name)
	for i, word := range n {
		last := i == len(n)-1
		if last || (i > 0 || all) && !slices.Contains(commonWords, word) {
			p.private[word] = true
		}
	}
}

// edgePersons names the people on all saved edges, also those never sent.
func (w *work) edgePersons() []string {
	var names []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			if name, _ := v["name"].(string); v["kind"] == domain.PersonKind {
				names = append(names, name)
			}
			for _, item := range v {
				walk(item)
			}
		}
	}
	for key, b := range w.x.Evidence {
		if !strings.HasPrefix(key, "edge-") && !strings.HasPrefix(key, "private-") {
			continue
		}
		var v any
		// Saved evidence is always valid JSON.
		_ = json.Unmarshal(b, &v)
		walk(v)
	}
	return names
}

// persons returns the parties of r that are, or may be, people.
func (w *work) persons(r historyRelation, companies map[string]bool) []string {
	if slices.Contains(companyTypes, r.Type) {
		return nil
	}
	// A role has a holder, whatever the name looks like ("Anna Bank").
	role := slices.Contains(roleTypes, r.Type)
	var names []string
	for i, s := range []string{r.From, r.To} {
		acquired := r.Type == "acquires" && i == 1
		word, _ := oneWordName(s)
		if !w.isIssuer(s) && (role || !acquired && !isCompany(s) && !companies[word] && !w.edgeCompany(s)) {
			names = append(names, s)
		}
	}
	return names
}

// edgeCompany reports whether a public edge has name as a company and no saved
// edge has it as a person. Only advisers and agents match without their company
// form: "Eva Ek AB" on another edge may be owned by the guarantor Eva Ek.
func (w *work) edgeCompany(name string) bool {
	same := func(s string) bool {
		return strings.EqualFold(companyEnd.ReplaceAllString(s, ""), companyEnd.ReplaceAllString(name, ""))
	}
	found := false
	for key, b := range w.x.Evidence {
		if !strings.HasPrefix(key, "edge-") {
			continue
		}
		var e struct {
			Type     string
			From, To domain.EdgeEndpoint
		}
		// modelRelations reports an edge that does not decode.
		_ = json.Unmarshal(b, &e)
		for _, end := range []domain.EdgeEndpoint{e.From, e.To} {
			found = found || end.Kind == "company" && strings.EqualFold(end.Name, name)
		}
		adviser := e.Type == "certified_adviser_for" || e.Type == "issuing_agent_for"
		found = found || adviser && e.From.Kind == "company" && same(e.From.Name)
	}
	return found && !slices.ContainsFunc(w.edgePersons(), same)
}

func (w *work) allowed(r historyRelation, companies map[string]bool) bool {
	persons := w.persons(r, companies)
	if len(persons) == 0 {
		return !slices.Contains(roleTypes, r.Type)
	}
	return !slices.ContainsFunc(persons, func(name string) bool { return !w.released(r, name) })
}

// named reports whether any text names a private person, also in the genitive.
func (p people) named(texts ...string) bool {
	return slices.ContainsFunc(words(strings.Join(texts, " ")), func(w string) bool {
		return p.private[w] || p.private[strings.TrimSuffix(w, "s")]
	})
}

func (p people) namedURL(raw string) bool {
	s, err := url.PathUnescape(raw)
	return err != nil || p.named(s)
}

// modelHistory returns copies without private people, late, undated or
// duplicate documents.
func (w *work) modelHistory(docs []historyDoc) []historyDoc {
	p := w.people(docs)
	seen := map[string]bool{}
	kept := []historyDoc{}
	for _, d := range docs {
		at := d.at()
		if at.IsZero() {
			w.gap("history_undated")
			continue
		}
		if !w.included(at) {
			w.gap("history_after_cutoff")
			continue
		}
		if seen[d.Digest] || d.Title != "" && seen[d.group()] {
			continue
		}
		seen[d.Digest], seen[d.group()] = true, true
		if p.named(d.Title) {
			d.Title, d.URL = "", ""
		}
		if p.namedURL(d.URL) {
			d.URL = ""
		}
		quotes, relations := []string{}, []historyRelation{}
		for _, q := range d.Evidence.Quotes {
			if !p.named(q) {
				quotes = append(quotes, q)
			}
		}
		for _, r := range d.Evidence.Relations {
			if !w.allowed(r, p.companies) || p.named(r.From, r.To, r.Quote) {
				w.gap(privateGap(r.Type))
				continue
			}
			relations = append(relations, r)
		}
		d.Evidence.Quotes, d.Evidence.Relations = quotes, relations
		kept = append(kept, d)
	}
	return kept
}

type sessionInput struct {
	Issuer         json.RawMessage              `json:"issuer"`
	Cutoff         string                       `json:"cutoff"`
	Gaps           []string                     `json:"gaps"`
	Reports        map[string][]json.RawMessage `json:"reports"`
	MonthEndPrices []json.RawMessage            `json:"monthEndPrices"`
	LatestPrice    json.RawMessage              `json:"latestPrice"`
	Insiders       []json.RawMessage            `json:"insiders"`
	History        []historyDoc                 `json:"history"`
	Relations      []modelRelation              `json:"relations"`
}

type modelRelation struct {
	ID       string        `json:"id"`
	Type     string        `json:"type"`
	From     modelParty    `json:"from"`
	To       modelParty    `json:"to"`
	Evidence []modelSource `json:"evidence"`
}

type modelParty struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type modelSource struct {
	Quote string `json:"quote"`
	URL   string `json:"url,omitempty"`
	Title string `json:"title,omitempty"`
	At    string `json:"at"`
}

func (w *work) draftInput(docs []historyDoc) ([]byte, error) {
	history := w.modelHistory(docs)
	if len(history) == 0 {
		w.gap("history_missing")
	}
	return w.encodeInput(docs, history)
}

// encodeInput drops the oldest history until prompt and data fit. Names in
// docs are private in the relations too, whatever history is sent.
func (w *work) encodeInput(docs, history []historyDoc) ([]byte, error) {
	issuer, _ := w.issuerRow()
	if issuer == nil {
		return nil, errors.New("issuer missing from the directory")
	}
	in := sessionInput{Issuer: issuer, Cutoff: w.through(), Reports: map[string][]json.RawMessage{}, Insiders: append([]json.RawMessage{}, w.rows("get_insiders")...), History: history}
	var err error
	for kind, n := range map[string]int{"Year": 5, "Quarter": 8, "R12": 4} {
		if in.Reports[kind], err = newestReports(w.x.Evidence[kind], n); err != nil {
			return nil, fmt.Errorf("err read %s reports: %w", kind, err)
		}
	}
	if in.MonthEndPrices, err = monthEnds(w.rows("get_prices")); err != nil {
		return nil, err
	}
	if len(in.MonthEndPrices) > 0 {
		in.LatestPrice = in.MonthEndPrices[0]
	}
	if in.Relations, err = w.modelRelations(w.people(docs)); err != nil {
		return nil, err
	}
	slices.SortStableFunc(in.History, func(a, b historyDoc) int { return b.at().Compare(a.at()) })
	for {
		in.Gaps = append([]string{}, w.x.Gaps...)
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("err encode model input: %w", err)
		}
		if len(profile.Session)+len(b) <= inputLimit {
			return append([]byte(profile.Session), b...), nil
		}
		last := len(in.History) - 1
		if last < 0 {
			return nil, fmt.Errorf("model input is %d bytes without history", len(profile.Session)+len(b))
		}
		w.gap("history_omitted_" + in.History[last].RawID)
		in.History = in.History[:last]
	}
}

// issuerRow returns the profile's instrument in the directory and its name.
func (w *work) issuerRow() (json.RawMessage, string) {
	var rows []json.RawMessage
	if json.Unmarshal(w.x.Evidence["directory"], &rows) != nil {
		return nil, ""
	}
	for _, b := range rows {
		var r struct {
			ID                 int64 `json:"ins_id"`
			Name, Ticker, ISIN string
		}
		if json.Unmarshal(b, &r) == nil && r.ID == w.p.Instrument && r.ISIN == w.p.ISIN && r.Ticker == w.p.Ticker {
			return b, r.Name
		}
	}
	return nil, ""
}

// newestReports orders by fiscal period. The saved order is by report date.
func newestReports(saved json.RawMessage, n int) ([]json.RawMessage, error) {
	var rows []json.RawMessage
	if err := json.Unmarshal(saved, &rows); err != nil {
		return nil, fmt.Errorf("err decode rows: %w", err)
	}
	type report struct {
		Year   int `json:"fiscal_year"`
		Period int `json:"period"`
		raw    json.RawMessage
	}
	reports := make([]report, len(rows))
	for i, b := range rows {
		if err := json.Unmarshal(b, &reports[i]); err != nil {
			return nil, fmt.Errorf("err decode row: %w", err)
		}
		reports[i].raw = b
	}
	slices.SortStableFunc(reports, func(a, b report) int {
		return cmp.Or(cmp.Compare(b.Year, a.Year), cmp.Compare(b.Period, a.Period))
	})
	newest := []json.RawMessage{}
	for _, r := range reports[:min(n, len(reports))] {
		newest = append(newest, r.raw)
	}
	return newest, nil
}

// monthEnds expects rows newest first and returns the last row of each month.
func monthEnds(rows []json.RawMessage) ([]json.RawMessage, error) {
	ends := []json.RawMessage{}
	seen := map[string]bool{}
	for _, b := range rows {
		var r struct{ Day string }
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("err decode price: %w", err)
		}
		month := r.Day[:min(len("2006-01"), len(r.Day))]
		if !seen[month] {
			seen[month] = true
			ends = append(ends, b)
		}
	}
	return ends, nil
}

func (w *work) modelRelations(p people) ([]modelRelation, error) {
	relations := []modelRelation{}
	for _, key := range slices.Sorted(maps.Keys(w.x.Evidence)) {
		if !strings.HasPrefix(key, "edge-") {
			continue
		}
		var e struct {
			ID, Type string
			From, To domain.EdgeEndpoint
			Evidence []modelSource
		}
		if err := json.Unmarshal(w.x.Evidence[key], &e); err != nil {
			return nil, fmt.Errorf("err decode %s: %w", key, err)
		}
		if p.withheld(e.Type, e.From) || p.withheld(e.Type, e.To) {
			w.gap(privateGap(e.Type))
			continue
		}
		sources := []modelSource{}
		for _, s := range e.Evidence {
			if !p.named(s.Quote, s.Title) && !p.namedURL(s.URL) {
				sources = append(sources, s)
			}
		}
		if len(sources) == 0 {
			w.gap("private_party_removed")
			continue
		}
		relations = append(relations, modelRelation{
			ID: e.ID, Type: e.Type, Evidence: sources,
			From: modelParty{e.From.Key, e.From.Name}, To: modelParty{e.To.Key, e.To.Name},
		})
	}
	return relations, nil
}

func (p people) withheld(typ string, e domain.EdgeEndpoint) bool {
	if p.named(e.Key, e.Name) {
		return true
	}
	return e.Kind == domain.PersonKind && !(slices.Contains(roleTypes, typ) && p.published[nameKey(e.Name)])
}
