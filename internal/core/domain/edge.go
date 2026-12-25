package domain

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	StatementAssert = "assert"
	StatementChange = "change"
	StatementEnd    = "end"
	StatementDeny   = "deny"
)

type EdgeEffect string

const (
	EffectCorroboration EdgeEffect = "corroboration"
	EffectAddition      EdgeEffect = "addition"
	EffectReplacement   EdgeEffect = "replacement"
	EffectContradiction EdgeEffect = "contradiction"
	EffectProgression   EdgeEffect = "progression"
	EffectEnd           EdgeEffect = "end"
)

type EdgeType struct {
	From, To, Props []string
	Role, TwoWay    bool
}

func (d EdgeType) Allows(fromKind, toKind string) bool {
	return slices.Contains(d.From, fromKind) && slices.Contains(d.To, toKind)
}

var (
	person       = []string{PersonKind}
	company      = []string{"company"}
	organization = []string{"organization"}
	employers    = []string{"company", "organization"}
	founders     = []string{PersonKind, "company"}
	products     = []string{"company", "product"}
	title        = []string{"title"}
	stage        = []string{"stage"}
	EdgeTypes    = map[string]EdgeType{
		"employed_by":     {From: person, To: employers, Props: title, Role: true},
		"board_member_of": {From: person, To: employers, Props: title, Role: true},
		"founded":         {From: founders, To: employers, Role: true},
		"owns":            {From: []string{PersonKind, "company", "organization", "product"}, To: company, Props: []string{"percent"}, Role: true},
		"subsidiary_of":   {From: company, To: company},
		"holds_office":    {From: person, To: organization, Props: title, Role: true},
		"acquires":        {From: founders, To: products, Props: []string{"stage", "price"}},
		"invests_in":      {From: []string{PersonKind, "company", "organization"}, To: company, Props: []string{"stage", "amount"}, Role: true},
		"partners_with":   {From: employers, To: employers, Props: stage, TwoWay: true},
		"supplies":        {From: company, To: employers, Props: []string{"product"}},
		"competes_with":   {From: products, To: products, TwoWay: true},
		"sues":            {From: EntityKinds, To: EntityKinds, Props: stage},
		"fines":           {From: organization, To: EntityKinds, Props: []string{"amount"}},
	}
)

func SortTwoWay(typ, from, to string) (string, string) {
	if EdgeTypes[typ].TwoWay && from > to {
		return to, from
	}
	return from, to
}

func ParseEdgeDate(s string) (time.Time, string, bool) {
	var layout, precision string
	switch len(s) {
	case 4:
		layout, precision = "2006", "year"
	case 7:
		layout, precision = "2006-01", "month"
	case 10:
		layout, precision = time.DateOnly, "day"
	default:
		return time.Time{}, "", false
	}
	d, err := time.Parse(layout, s)
	if err != nil || d.Year() < 1 {
		return time.Time{}, "", false
	}
	return d, precision, true
}

// Forecasts have inclusive bounds and never establish actual dates.
func ParseExpectedPeriod(s string) (time.Time, time.Time, string, bool) {
	if len(s) == 7 && s[4:6] == "-Q" && s[6] >= '1' && s[6] <= '4' {
		if y, _, ok := ParseEdgeDate(s[:4]); ok {
			start := y.AddDate(0, 3*int(s[6]-'1'), 0)
			return start, start.AddDate(0, 3, -1), "quarter", true
		}
	}
	start, p, ok := ParseEdgeDate(s)
	end := start
	switch p {
	case "year":
		end = start.AddDate(1, 0, -1)
	case "month":
		end = start.AddDate(0, 1, -1)
	}
	return start, end, p, ok
}

// CleanProps accepts decoded JSON values. Precision and expanded bounds
// are derived here or during actual-date validation, never copied from input.
func CleanProps(typ string, raw map[string]any) map[string]any {
	out := map[string]any{}
	keepText := func(key string, n int) {
		if s, ok := raw[key].(string); ok && strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= n {
			out[key] = s
		}
	}
	for _, k := range EdgeTypes[typ].Props {
		switch k {
		case "title", "product":
			keepText(k, 80)
		case "price", "amount":
			keepText(k, 40)
		case "percent":
			if v, ok := raw[k].(float64); ok && v >= 0 && v <= 100 {
				out[k] = v
			}
		case "stage":
			switch raw[k] {
			case "rumoured", "announced", "agreed", "completed", "cancelled":
				out[k] = raw[k]
			}
			keepText("conditions", 200)
			s, _ := raw["expected"].(string)
			if start, end, p, ok := ParseExpectedPeriod(s); ok {
				out["expected_from"] = start.Format(time.DateOnly)
				out["expected_to"] = end.Format(time.DateOnly)
				out["expected_precision"] = p
			}
		}
	}
	return out
}

type ExtractedRelation struct {
	From      string         `json:"from"`
	To        string         `json:"to"`
	Type      string         `json:"type"`
	Quote     string         `json:"quote"`
	Statement string         `json:"statement"`
	Qualifier string         `json:"qualifier,omitempty"`
	FromDate  string         `json:"from_date,omitempty"`
	ToDate    string         `json:"to_date,omitempty"`
	Props     map[string]any `json:"props,omitempty"`
}

type ValidatedAssertion struct {
	From, To, Type, Quote, Statement, Qualifier string
	ValidFrom, ValidTo                          *time.Time
	Props                                       map[string]any
}

// Validate checks a relation after resolution. The caller must ground
// the quote, qualifier and values in the source and verify eligibility.
func (r ExtractedRelation) Validate(fromKey, fromKind, toKey, toKind string, at time.Time) (ValidatedAssertion, bool) {
	if fromKey == "" || toKey == "" || fromKey == toKey || !EdgeTypes[r.Type].Allows(fromKind, toKind) {
		return ValidatedAssertion{}, false
	}
	if strings.TrimSpace(r.Quote) == "" || utf8.RuneCountInString(r.Quote) > 400 || utf8.RuneCountInString(r.Qualifier) > 100 {
		return ValidatedAssertion{}, false
	}
	switch r.Statement {
	case StatementAssert, StatementChange, StatementEnd, StatementDeny:
	default:
		return ValidatedAssertion{}, false
	}
	props := CleanProps(r.Type, r.Props)
	bound := func(s, key string) (*time.Time, bool) {
		if s == "" {
			return nil, true
		}
		d, p, ok := ParseEdgeDate(s)
		if !ok || d.After(at) {
			return nil, false
		}
		props[key] = p
		return &d, true
	}
	start, startOK := bound(r.FromDate, "from_precision")
	end, endOK := bound(r.ToDate, "to_precision")
	if !startOK || !endOK || (start != nil && end != nil && start.After(*end)) {
		return ValidatedAssertion{}, false
	}
	from, to := SortTwoWay(r.Type, fromKey, toKey)
	return ValidatedAssertion{From: from, To: to, Type: r.Type, Quote: r.Quote, Statement: r.Statement, Qualifier: r.Qualifier, ValidFrom: start, ValidTo: end, Props: props}, true
}

type EdgeEndpoint struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type EdgeEvidence struct {
	RawID       string         `json:"rawId,omitempty"`
	URL         string         `json:"url,omitempty"`
	ReviewURL   string         `json:"reviewUrl,omitempty"`
	AssertionID string         `json:"assertionId"`
	PostID      string         `json:"postId"`
	Revision    int64          `json:"revision"`
	Quote       string         `json:"quote"`
	At          time.Time      `json:"at"`
	Statement   string         `json:"statement"`
	Props       map[string]any `json:"props"`
	ValidFrom   *string        `json:"validFrom"`
	ValidTo     *string        `json:"validTo"`
	Trusted     bool           `json:"trusted"`
}

type EvidenceList []EdgeEvidence

func (e EvidenceList) MarshalJSON() ([]byte, error) {
	if e == nil {
		return []byte("[]"), nil
	}
	return json.Marshal([]EdgeEvidence(e))
}

type EdgeSummary struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	ValidFrom *string           `json:"validFrom"`
	ValidTo   *string           `json:"validTo"`
	Props     map[string]any    `json:"props"`
	Support   map[string]string `json:"support"`
	Disputed  bool              `json:"disputed"`
	PostCount int               `json:"postCount"`
	FirstAt   time.Time         `json:"firstAt"`
	LatestAt  time.Time         `json:"latestAt"`
	Evidence  EvidenceList      `json:"evidence"`
}

type EdgePreview struct {
	EdgeSummary
	Direction string       `json:"direction"`
	Entity    EdgeEndpoint `json:"entity"`
}

type PublicEdge struct {
	EdgeSummary
	From       EdgeEndpoint `json:"from"`
	To         EdgeEndpoint `json:"to"`
	ObservedAt time.Time    `json:"observedAt"`
	CreatedAt  time.Time    `json:"createdAt"`
	UpdatedAt  time.Time    `json:"updatedAt"`
}

type AssertionHistory struct {
	EdgeEvidence
	EdgeID       *string      `json:"edgeId"`
	Type         string       `json:"type"`
	From         EdgeEndpoint `json:"from"`
	To           EdgeEndpoint `json:"to"`
	SourceID     string       `json:"sourceId"`
	Qualifier    *string      `json:"qualifier"`
	RecordedAt   time.Time    `json:"recordedAt"`
	SupersededAt *time.Time   `json:"supersededAt"`
	Reason       *string      `json:"reason"`
}

type AdminEdge struct {
	Current *PublicEdge        `json:"current"`
	History []AssertionHistory `json:"history"`
}
