package domain

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Assertion is one version of a validated source observation.
type Assertion struct {
	ID, EdgeID, FromID, ToID             string
	Type, Qualifier, PostID, SourceID    string
	Quote, Statement, Reason, BodyDigest string
	PostRevision                         int64
	Trusted                              bool
	Props                                map[string]any
	ValidFrom, ValidTo                   *time.Time
	PublishedAt, RecordedAt              time.Time
	SupersededAt                         *time.Time
}

// Projection refers to input assertion IDs. An empty EdgeID needs allocation.
type Projection struct {
	EdgeID             string
	Members            []string
	Support            map[string]string
	Props              map[string]any
	ValidFrom, ValidTo *time.Time
	ObservedAt         time.Time
	Disputed           bool
}

// ProjectFamily rebuilds a canonical family from eligible current evidence.
// Supply prior edge IDs oldest first (UUID tie-break). Input order affects
// only which prior ID survives a fold. Missing members remain unresolved.
func ProjectFamily(facts []Assertion) []Projection {
	return projectFamily(facts, nil, nil)
}

// ProjectFamilyAsOf independently selects knowledge versions and effective facts.
func ProjectFamilyAsOf(facts []Assertion, known, effective time.Time) []Projection {
	return projectFamily(facts, &known, &effective)
}

type observation struct {
	Assertion
	at                     time.Time
	until                  *time.Time
	qualifier, detail, key string
}

func utcDay(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

func observe(a Assertion) observation {
	o := observation{Assertion: a, at: a.PublishedAt, until: a.ValidTo}
	if a.ValidFrom != nil {
		o.at = *a.ValidFrom
	} else if a.ValidTo != nil {
		o.at = *a.ValidTo
	}
	stage := a.Props["stage"]
	if o.until == nil && (a.Statement == "end" || stage == "cancelled" ||
		stage == "completed" && (a.Type == "acquires" || a.Type == "invests_in")) {
		d := utcDay(a.PublishedAt)
		o.until = &d
	}
	switch a.Type {
	case "supplies", "partners_with", "invests_in", "acquires", "sues", "fines", "employed_by", "board_member_of", "holds_office":
		o.qualifier = normalizeMatch(a.Qualifier)
	}
	for _, k := range []string{"title", "product"} {
		if s, ok := a.Props[k].(string); ok {
			o.detail = normalizeMatch(s)
		}
	}
	b, _ := json.Marshal([]any{o.qualifier, a.Props, a.Statement, a.ValidFrom, a.ValidTo, a.Quote})
	o.key = string(b)
	return o
}

func normalizeMatch(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func chronological(a, b observation) int {
	return cmp.Or(a.at.Compare(b.at), a.PublishedAt.Compare(b.PublishedAt), cmp.Compare(a.PostID, b.PostID), cmp.Compare(a.key, b.key), cmp.Compare(a.ID, b.ID))
}

// Establish periods before attaching undated evidence. Within each pass,
// resolve named occurrences before generic mentions that could fit several.
func (a observation) pass() int {
	if !a.Trusted || a.Statement == "deny" {
		return 4
	}
	n := 0
	if (a.ValidFrom == nil || a.Statement == "change") && a.until == nil {
		n = 2
	}
	if a.qualifier == "" && a.detail == "" {
		n++
	}
	return n
}

type occurrence struct {
	Projection
	qualifier, detail string
	facts             []observation
}

func (g *occurrence) compatible(a observation) bool {
	return (g.qualifier == "" || a.qualifier == "" || g.qualifier == a.qualifier) &&
		(g.detail == "" || a.detail == "" || g.detail == a.detail)
}

func (g *occurrence) contains(a observation) bool {
	at := utcDay(a.at)
	if g.ValidFrom != nil && at.Before(*g.ValidFrom) {
		return false
	}
	if g.ValidTo == nil || at.Before(*g.ValidTo) {
		return true
	}
	return at.Equal(*g.ValidTo) && (a.until != nil || g.ValidFrom != nil && g.ValidFrom.Equal(at))
}

func (g *occurrence) add(a observation) {
	g.facts = append(g.facts, a)
	if !a.Trusted || a.Statement == "deny" {
		return
	}
	if g.qualifier == "" {
		g.qualifier = a.qualifier
	}
	if g.detail == "" {
		g.detail = a.detail
	}
	if g.ValidFrom == nil && a.ValidFrom != nil && a.Statement != "change" {
		g.ValidFrom = a.ValidFrom
		g.bound("valid_from", "from_precision", a)
	}
	if g.ValidTo == nil && a.until != nil {
		g.ValidTo = a.until
		g.bound("valid_to", "to_precision", a)
	}
}

func (g *occurrence) bound(name, precision string, a observation) {
	g.Support[name] = a.ID
	value := a.Props[precision]
	if value == nil {
		value = "day"
	}
	g.Props[precision] = value
	g.Support[precision] = a.ID
}

// An end reported after a known start but dated before it cannot close
// that period. A contemporaneous close followed by a fresh start can.
// A generic end must not choose between concurrent named relationships.
func eligibleEnd(a observation, all []observation) bool {
	if a.ValidFrom != nil || a.until == nil || !a.Trusted || a.Statement == "deny" {
		return true
	}
	identity := occurrence{qualifier: a.qualifier, detail: a.detail}
	var candidate occurrence
	var earlier, inconsistent bool
	for _, b := range all {
		if !b.Trusted || b.Statement == "deny" || !identity.compatible(b) {
			continue
		}
		if b.ValidFrom != nil && b.Statement != "change" {
			if !b.ValidFrom.After(*a.until) {
				earlier = true
			} else if !a.PublishedAt.Before(*b.ValidFrom) {
				inconsistent = true
			}
		}
		if b.until != nil || utcDay(b.at).After(*a.until) {
			continue
		}
		if !candidate.compatible(b) {
			return false
		}
		if b.qualifier != "" {
			candidate.qualifier = b.qualifier
		}
		if b.detail != "" {
			candidate.detail = b.detail
		}
	}
	return earlier || !inconsistent
}

func assign(groups []*occurrence, a observation) []*occurrence {
	var match *occurrence
	related := false
	afterClose := false
	overlapsLater := false
	for _, g := range groups {
		if !g.compatible(a) {
			continue
		}
		// A second end alone cannot create a later tenure.
		if a.until != nil && a.ValidFrom == nil && g.ValidTo != nil && a.until.After(*g.ValidTo) {
			afterClose = true
			continue
		}
		related = true
		// An earlier generic start cannot establish a second period
		// unless it also ends before the named occurrence.
		if a.ValidFrom != nil && g.ValidFrom != nil && a.ValidFrom.Before(*g.ValidFrom) &&
			(a.until == nil || a.until.After(*g.ValidFrom)) {
			overlapsLater = true
		}
		if !g.contains(a) {
			continue
		}
		if match != nil {
			return groups
		}
		match = g
	}
	if match == nil {
		// A change date locates a fact within a period. It cannot
		// establish a new start outside the known periods.
		observationOnly := a.Statement == "change" || a.ValidFrom == nil && a.until == nil
		if a.pass() == 4 || afterClose || overlapsLater || related && observationOnly {
			return groups
		}
		match = &occurrence{Projection: Projection{Props: map[string]any{}, Support: map[string]string{}}}
		groups = append(groups, match)
	}
	if a.until != nil && match.ValidTo != nil && !a.until.Equal(*match.ValidTo) {
		return groups
	}
	match.add(a)
	return groups
}

// Do not use a disputed stage to establish an end. Keep independent
// explicit dates and dates shared by two terminal outcomes.
func disputedClose(a observation, all []observation) bool {
	if a.until == nil || a.ValidTo != nil || a.Statement == "end" || !a.Trusted {
		return false
	}
	identity := occurrence{qualifier: a.qualifier, detail: a.detail}
	for _, b := range all {
		if !b.Trusted || b.Props["stage"] == nil || !identity.compatible(b) || !utcDay(a.at).Equal(utcDay(b.at)) {
			continue
		}
		if b.Statement == "deny" || b.until == nil && b.Props["stage"] != a.Props["stage"] {
			return true
		}
	}
	return false
}

func projectFamily(facts []Assertion, known, effective *time.Time) []Projection {
	var observations []observation
	rank := map[string]int{}
	for i, a := range facts {
		if known == nil {
			if a.SupersededAt != nil {
				continue
			}
		} else if a.RecordedAt.After(*known) || a.SupersededAt != nil && !known.Before(*a.SupersededAt) {
			continue
		}
		o := observe(a)
		if effective != nil && o.at.After(*effective) {
			continue
		}
		if o.until != nil && a.ValidFrom != nil && o.until.Before(*a.ValidFrom) {
			continue
		}
		if _, ok := rank[a.EdgeID]; !ok {
			rank[a.EdgeID] = i
		}
		observations = append(observations, o)
	}
	var ordered []observation
	for _, o := range observations {
		if disputedClose(o, observations) {
			o.until = nil
		}
		if eligibleEnd(o, observations) {
			ordered = append(ordered, o)
		}
	}
	slices.SortFunc(ordered, func(a, b observation) int {
		return cmp.Or(cmp.Compare(a.pass(), b.pass()), chronological(a, b))
	})
	var groups []*occurrence
	for _, a := range ordered {
		groups = assign(groups, a)
	}
	used := map[string]bool{}
	var out []Projection
	for _, g := range groups {
		g.resolve()
		for _, a := range g.facts {
			if !a.Trusted || a.Statement == "deny" || a.EdgeID == "" || used[a.EdgeID] {
				continue
			}
			if g.EdgeID == "" || rank[a.EdgeID] < rank[g.EdgeID] {
				g.EdgeID = a.EdgeID
			}
		}
		used[g.EdgeID] = true
		out = append(out, g.Projection)
	}
	return out
}

type fieldState struct {
	value    any
	id       string
	day      time.Time
	disputed bool
}

func stageProgression(old, next any) bool {
	stages := []any{"rumoured", "announced", "agreed", "completed"}
	return old != "cancelled" && old != "completed" && (next == "cancelled" || slices.Index(stages, next) > slices.Index(stages, old))
}

func sameValue(a, b any) bool {
	if s, ok := a.(string); ok {
		t, ok := b.(string)
		return ok && normalizeMatch(s) == normalizeMatch(t)
	}
	return a == b
}

func (g *occurrence) resolve() {
	// Apply explicit replacements to the previous day's fields before
	// comparing same-day corroboration or contradictions.
	slices.SortFunc(g.facts, func(a, b observation) int {
		if utcDay(a.at).Equal(utcDay(b.at)) && a.Statement != b.Statement {
			if a.Statement == "change" {
				return -1
			}
			if b.Statement == "change" {
				return 1
			}
		}
		return chronological(a, b)
	})
	fields := map[string]fieldState{}
	var existenceDenied bool
	for _, a := range g.facts {
		if !a.Trusted {
			continue
		}
		g.Members = append(g.Members, a.ID)
		if a.PublishedAt.After(g.ObservedAt) {
			g.ObservedAt = a.PublishedAt
		}
		day := utcDay(a.at)
		// A property correction cannot settle a denial of existence.
		// The latter persists while that assertion remains current.
		deniedField := false
		for k, v := range a.Props {
			if k == "from_precision" || k == "to_precision" {
				continue
			}
			old, exists := fields[k]
			switch {
			case a.Statement == "deny":
				deniedField = true
				fields[k] = fieldState{day: day, disputed: true}
			case !exists, day.After(old.day) && (a.Statement == "change" || k == "stage" && !old.disputed && stageProgression(old.value, v)):
				fields[k] = fieldState{value: v, id: a.ID, day: day}
			default:
				old.disputed = old.disputed || !sameValue(old.value, v)
				old.day = day
				fields[k] = old
			}
		}
		if a.Statement == "deny" && !deniedField {
			existenceDenied = true
		}
	}
	g.Disputed = existenceDenied
	stage := fields["stage"]
	for k, f := range fields {
		if strings.HasPrefix(k, "expected_") && !stage.disputed && (stage.value == "completed" || stage.value == "cancelled") {
			continue
		}
		if f.disputed {
			g.Disputed = true
			continue
		}
		g.Props[k] = f.value
		g.Support[k] = f.id
	}
	for _, a := range g.facts {
		if !a.Trusted && g.corroborates(a) {
			g.Members = append(g.Members, a.ID)
		}
	}
	slices.Sort(g.Members)
}

func (g *occurrence) corroborates(a observation) bool {
	if a.Statement != "assert" || a.qualifier != "" && a.qualifier != g.qualifier {
		return false
	}
	if a.ValidFrom != nil && (g.ValidFrom == nil || !a.ValidFrom.Equal(*g.ValidFrom)) {
		return false
	}
	if a.until != nil && (g.ValidTo == nil || !a.until.Equal(*g.ValidTo)) {
		return false
	}
	for k, v := range a.Props {
		if !sameValue(g.Props[k], v) {
			return false
		}
	}
	return true
}
