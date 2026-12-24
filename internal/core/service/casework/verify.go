package casework

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

var errCitation = errors.New("invalid evidence reference")

func Verify(s *domain.CaseSnapshot) error {
	index := map[string]evidence{}
	for _, e := range s.Evidence {
		if e.ID == "" || index[e.ID].ID != "" || e.RecordedAt.After(s.KnownAt) || e.PublishedAt.After(s.KnownAt) {
			return errCitation
		}
		if e.Kind != "occurrence" && (e.PostID == "" || e.Quote == "") {
			return errCitation
		}
		index[e.ID] = e
	}
	for _, e := range s.Evidence {
		for _, id := range e.Context {
			a := index[id]
			if !a.Trusted || !a.RecordedAt.Before(e.RecordedAt) || a.From != e.From || a.To != e.To || a.Type != e.Type {
				return errCitation
			}
		}
		if e.Kind != "occurrence" {
			continue
		}
		if len(e.Members) == 0 || e.ID != domain.CaseHash([]any{e.From, e.Type, e.To, e.Members}) {
			return errCitation
		}
		for _, id := range e.Members {
			a := index[id]
			if a.Occurrence != e.ID || a.Kind != "assertion" || a.From != e.From || a.To != e.To || a.Type != e.Type {
				return errCitation
			}
		}
		for k, v := range e.Props {
			a := index[e.Support[k]]
			if !a.Trusted || a.Statement == "deny" || !slices.Contains(e.Members, a.ID) {
				return errCitation
			}
			if (k == "from_precision" || k == "to_precision") && v == "day" && a.Props[k] == nil {
				continue
			}
			if !reflect.DeepEqual(a.Props[k], v) {
				return errCitation
			}
		}
		for key, date := range map[string]*time.Time{"valid_from": e.ValidFrom, "valid_to": e.ValidTo} {
			if date == nil {
				continue
			}
			a := index[e.Support[key]]
			if !a.Trusted || a.Statement == "deny" || !slices.Contains(e.Members, a.ID) {
				return errCitation
			}
			actual := a.ValidFrom
			if key == "valid_to" {
				actual = a.ValidTo
				if actual == nil && (a.Statement == "end" || a.Props["stage"] == "cancelled" || a.Props["stage"] == "completed" && (a.Type == "acquires" || a.Type == "invests_in")) {
					d := a.PublishedAt.UTC().Truncate(24 * time.Hour)
					actual = &d
				}
			}
			if actual == nil || !date.Equal(*actual) {
				return errCitation
			}
		}
	}
	for _, p := range s.Paths {
		if len(p.Legs) < 1 || len(p.Legs) > 2 || len(p.Nodes) != 1+len(p.Legs) || p.Target != p.Nodes[len(p.Legs)] {
			return errCitation
		}
		for i, id := range p.Legs {
			e := index[id]
			a, b := p.Nodes[i], p.Nodes[i+1]
			if e.Kind != "occurrence" || e.Private || !e.Active || e.Terminal || e.Disputed || !e.Trusted ||
				slices.Contains(p.Nodes[:i+1], b) || !(e.From == a && e.To == b || e.To == a && e.From == b) {
				return errCitation
			}
		}
	}
	for _, q := range s.Questions {
		for _, id := range append(slices.Clone(q.EvidenceIDs), q.Conflicts...) {
			if index[id].ID == "" {
				return errCitation
			}
		}
	}
	return nil
}

// Union document aliases before attributing origins. Conflicting attribution
// cannot establish independent support.
func collapse(es []evidence) {
	parent := map[string]string{}
	find := func(x string) string {
		for parent[x] != "" {
			x = parent[x]
		}
		return x
	}
	for _, e := range es {
		if e.PostID == "" {
			continue
		}
		for k, v := range map[string]string{"body": e.Digest, "url": safeURL(e.URL)} {
			if v != "" {
				a, b := find(e.PostID), find(k+v)
				if a != b {
					parent[a] = b
				}
			}
		}
	}
	groups := map[string]string{}
	for _, e := range es {
		if e.Group != "" {
			id := find(e.PostID)
			g, ok := groups[id]
			if ok && g != e.Group {
				groups[id] = ""
			} else {
				groups[id] = e.Group
			}
		}
	}
	for i := range es {
		es[i].Group = groups[find(es[i].PostID)]
	}
}
func followups(s domain.CaseSnapshot) (out []domain.CaseQuestion) {
	for _, e := range s.Evidence {
		if e.Kind != "occurrence" || e.ExpectedTo == "" || e.ExpectedTo >= s.ValidAt || e.Terminal || !e.Active {
			continue
		}
		d, err := time.Parse(time.DateOnly, e.ExpectedTo)
		if err != nil {
			continue
		}
		out = append(out, domain.CaseQuestion{Key: "due-" + e.ID, Section: "business_model", Claim: "Verify the outcome of the expected event", NextQuestion: "Did the event complete or fall through?", Status: "open", Gap: "overdue", Side: "neutral", Priority: 1, NextCheck: d.AddDate(0, 0, 1).Format(time.DateOnly), EvidenceIDs: []string{e.ID}})
	}
	return
}
func assess(q *domain.CaseQuestion, items []evidence, root string) {
	if len(items) == 0 {
		return
	}
	docs := map[string]bool{}
	positives := map[string]bool{}
	negatives := map[string]bool{}
	unknown := map[string]bool{}
	q.Status = "leads_only"
	q.Gap = "needs_interpretation"
	for _, e := range items {
		if e.PostID != "" {
			docs[e.PostID] = true
			if e.Group == "" {
				unknown[e.PostID] = true
			}
		}
		if e.Kind == "occurrence" {
			if e.Disputed {
				q.Conflicts = append(q.Conflicts, e.Members...)
				continue
			}
			if e.Active && q.Owner == "" {
				q.Status = "supported"
				q.Gap = ""
			}
		}
		if e.Kind == "assertion" && e.Trusted && e.Group != "" && e.Occurrence != "" {
			if e.Statement == "deny" {
				negatives[e.Group] = true
			} else {
				positives[e.Group] = true
			}
		}
	}
	q.Documents = len(docs)
	q.SupportOrigins = len(positives)
	q.ChallengeOrigins = len(negatives)
	q.UnknownOrigins = len(unknown)
	if len(q.Conflicts) > 0 {
		q.Status = "contested"
		q.Gap = "conflict"
		q.Priority = 0
		slices.Sort(q.Conflicts)
	}
	if q.Key == "ownership" && q.Status == "supported" {
		q.Status = "leads_only"
		q.Gap = "capital_vs_votes"
	}
	if q.Key == "transactions" && q.Status == "supported" {
		q.Status = "leads_only"
		q.Gap = "signature_and_closing"
	}
	q.EvidenceIDs = ranked(items, root)
	q.Excluded = len(items) - len(q.EvidenceIDs)
}
func unique(ss []string) []string { slices.Sort(ss); return slices.Compact(ss) }
func matches(q domain.CaseQuestion, e evidence, root string) bool {
	return (e.From == root || e.To == root) && slices.Contains(q.Types, e.Type)
}
func attributed(es []evidence) string {
	var pairs []string
	for _, e := range es {
		if e.Group != "" {
			pairs = append(pairs, strings.Join([]string{e.PostID, e.Origin, e.Group}, "/"))
		}
	}
	return domain.CaseHash(unique(pairs))
}

// Do not pool independent sources for different field values or occurrences.
// Superseded percentages and current ones can coexist in the same family.
func fieldOrigins(projected evidence, members []evidence) map[string]domain.CaseOriginCount {
	out := map[string]domain.CaseOriginCount{}
	for key, value := range projected.Props {
		support, challenge, unknown := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, m := range members {
			if !m.Trusted || !reflect.DeepEqual(m.Props[key], value) {
				continue
			}
			switch {
			case m.Group == "":
				unknown[m.PostID] = true
			case m.Statement == "deny":
				challenge[m.Group] = true
			default:
				support[m.Group] = true
			}
		}
		out[key] = domain.CaseOriginCount{Support: len(support), Challenge: len(challenge), Unknown: len(unknown)}
	}
	return out
}
func countFields(items []evidence) {
	members := map[string][]evidence{}
	for _, v := range items {
		if v.Kind == "assertion" && v.Occurrence != "" {
			members[v.Occurrence] = append(members[v.Occurrence], v)
		}
	}
	for i, v := range items {
		if v.Kind == "occurrence" {
			items[i].Fields = fieldOrigins(v, members[v.ID])
		}
	}
}

// A second copy must change the replay manifest, but it is not progress.
func progress(s *domain.CaseSnapshot) string {
	var facts []string
	for _, e := range s.Evidence {
		origin := e.Group
		if origin == "" {
			origin = e.Digest
		}
		facts = append(facts, domain.CaseHash([]any{e.Kind, origin, e.From, e.To, e.Type, e.Statement, e.Qualifier, e.Props, e.ValidFrom, e.ValidTo, e.Disputed, e.Trusted, e.Quote}))
	}
	for _, q := range s.Questions {
		facts = append(facts, domain.CaseHash([]string{q.Section, q.Claim, q.Status, q.Gap, q.NextCheck}))
	}
	return domain.CaseHash(unique(facts))
}
