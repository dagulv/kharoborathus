package casework

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

type evidence = domain.CaseEvidence
type graphReader interface {
	Families(context.Context, string) ([]domain.CaseFamily, []string, error)
}

func safeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	u.Fragment = ""
	params := u.Query()
	for k := range params {
		if strings.HasPrefix(strings.ToLower(k), "utm_") {
			params.Del(k)
		}
	}
	u.RawQuery = params.Encode()
	return u.String()
}
func passage(d domain.CaseDocument, terms []string) (evidence, bool) {
	start := 0
	for i, r := range d.Content {
		end := i + utf8.RuneLen(r)
		if end < len(d.Content) {
			next, _ := utf8.DecodeRuneInString(d.Content[end:])
			if !strings.ContainsRune(".!?", r) || !unicode.IsSpace(next) {
				continue
			}
		}

		raw := d.Content[start:end]
		start = end
		s := strings.TrimSpace(raw)
		if s == "" || utf8.RuneCountInString(s) > 400 {
			continue
		}
		lower := strings.ToLower(s)
		for _, w := range terms {
			if len(w) <= 2 || !strings.Contains(lower, strings.ToLower(w)) {
				continue
			}
			pos := end - len(raw) + strings.Index(raw, s)
			return evidence{Kind: "passage", ID: domain.CaseHash([]any{d.ID, d.Revision, d.Digest, pos}), PostID: d.ID, Revision: d.Revision, Digest: d.Digest, Quote: s, Start: pos, End: pos + len(s), SourceID: d.SourceID, URL: safeURL(d.URL), Lang: d.Lang, Origin: d.Origin, Group: d.Group, Trusted: d.Trusted, PublishedAt: d.PublishedAt, RecordedAt: d.RecordedAt, Reason: "local text match", Rank: d.Rank}, true
		}
	}
	return evidence{}, false
}
func project(f domain.CaseFamily, s *domain.CaseSnapshot) []evidence {
	day, _ := time.Parse(time.DateOnly, s.ValidAt)
	effective := day.AddDate(0, 0, 1).Add(-time.Nanosecond)
	if s.KnownAt.Before(effective) {
		effective = s.KnownAt
	}
	private := f.From.Kind == "person" || f.To.Kind == "person"
	var out []evidence
	byID := map[string]int{}
	var facts []domain.Assertion
	for _, a := range f.Facts {
		if a.RecordedAt.After(s.KnownAt) || a.PublishedAt.After(s.KnownAt) || a.SupersededAt != nil && !a.SupersededAt.After(s.KnownAt) {
			continue
		}
		d := f.Documents[a.ID]
		e := evidence{ID: a.ID, Kind: "assertion", PostID: a.PostID, Revision: a.PostRevision, Digest: a.BodyDigest, SourceID: a.SourceID, URL: safeURL(d.URL), Lang: d.Lang, Origin: d.Origin, Group: d.Group, Quote: a.Quote, Start: -1, End: -1, Trusted: a.Trusted, Private: private, PublishedAt: a.PublishedAt, RecordedAt: a.RecordedAt, From: a.FromID, To: a.ToID, FromName: f.From.Name, ToName: f.To.Name, Type: a.Type, Statement: a.Statement, Qualifier: a.Qualifier, ValidFrom: a.ValidFrom, ValidTo: a.ValidTo, Props: a.Props, Reason: "unassigned observation"}
		if d.Content == "" {
			e.Reason = "historical quote only"
			e.Historical = true
		}
		if d.Content != "" {
			if !strings.Contains(d.Content, a.Quote) {
				s.Limits = append(s.Limits, "quote_mismatch")
				continue
			}
			if strings.Count(d.Content, a.Quote) == 1 {
				e.Start = strings.Index(d.Content, a.Quote)
				e.End = e.Start + len(a.Quote)
			}
		}
		byID[a.ID] = len(out)
		out = append(out, e)
		facts = append(facts, a)
	}
	for _, p := range domain.ProjectFamilyAsOf(facts, s.KnownAt, effective) {
		if len(p.Members) == 0 {
			continue
		}
		v := out[byID[p.Members[0]]]
		id := domain.CaseHash([]any{v.From, v.Type, v.To, p.Members})
		active := (p.ValidFrom == nil || !p.ValidFrom.After(day)) && (p.ValidTo == nil || day.Before(*p.ValidTo))
		stage := p.Props["stage"]
		terminal := stage == "cancelled" || stage == "completed"
		for _, m := range p.Members {
			e := &out[byID[m]]
			e.Occurrence = id
			if e.Reason != "historical quote only" {
				e.Reason = "source observation"
			}
			e.Disputed = p.Disputed
		}
		expected, _ := p.Props["expected_to"].(string)
		out = append(out, evidence{ID: id, Occurrence: id, Type: v.Type, From: v.From, To: v.To, FromName: v.FromName, ToName: v.ToName, Kind: "occurrence", Reason: "projected relationship", Trusted: true, Members: p.Members, Support: p.Support, Props: p.Props, ValidFrom: p.ValidFrom, ValidTo: p.ValidTo, Active: active, Terminal: terminal, Disputed: p.Disputed, ExpectedTo: expected, Private: private, PublishedAt: p.ObservedAt})
	}
	// Earlier observations are context only. Do not copy their fields.
	for i, e := range out {
		if e.Kind != "assertion" {
			continue
		}
		if e.Occurrence == "" {
			s.Limits = append(s.Limits, "unassigned_observation")
		}
		for j := i - 1; j >= 0 && len(out[i].Context) < 3; j-- {
			c := out[j]
			if c.Trusted && c.Statement != "deny" && c.RecordedAt.Before(e.RecordedAt) && !c.PublishedAt.After(e.PublishedAt) &&
				(c.ValidTo == nil || e.ValidFrom == nil || c.ValidTo.After(*e.ValidFrom)) &&
				(e.Qualifier == "" || c.Qualifier == e.Qualifier) && (e.Occurrence == "" || c.Occurrence == e.Occurrence) {
				out[i].Context = append(out[i].Context, c.ID)
			}
		}
	}
	return out
}

func walk(ctx context.Context, r graphReader, root string, hops int, s *domain.CaseSnapshot) ([]string, error) {
	nodes := []string{root}
	seen := map[string]bool{}
	queue := []domain.CasePath{{Nodes: []string{root}, Target: root, Strength: 2}}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		fs, flags, err := r.Families(ctx, p.Target)
		if err != nil {
			return nil, err
		}
		s.Limits = append(s.Limits, flags...)
		var next []domain.CasePath
		for _, f := range fs {
			// Never cut an occurrence or retain a partial set of dependencies.
			if len(s.Evidence)+2*len(f.Facts) > 5000 {
				s.Limits = append(s.Limits, "evidence_limit")
				break
			}
			for _, e := range project(f, s) {
				if !seen[e.ID] {
					seen[e.ID] = true
					s.Evidence = append(s.Evidence, e)
				}
				if e.Kind != "occurrence" || e.Private || !e.Active || e.Terminal || e.Disputed || !e.Trusted {
					continue
				}
				target := e.To
				if target == p.Target {
					target = e.From
				}
				if slices.Contains(p.Nodes, target) {
					continue
				}
				strength := 1
				if len(e.Support) > 0 {
					strength = 2
				}
				next = append(next, domain.CasePath{Target: target, Nodes: append(slices.Clone(p.Nodes), target), Legs: append(slices.Clone(p.Legs), e.ID), Strength: min(p.Strength, strength)})
			}
		}
		slices.SortFunc(next, comparePath)
		neighbors := map[string]bool{}
		for _, n := range next {
			if !neighbors[n.Target] && len(neighbors) >= 20 {
				s.Limits = append(s.Limits, "neighbor_limit")
				break
			}
			neighbors[n.Target] = true
			if len(s.Paths) >= 40 {
				s.Limits = append(s.Limits, "path_limit")
				break
			}
			if !slices.Contains(nodes, n.Target) {
				if len(nodes) >= 50 {
					s.Limits = append(s.Limits, "node_limit")
					continue
				}
				nodes = append(nodes, n.Target)
			}
			s.Paths = append(s.Paths, n)
			if len(n.Legs) < hops {
				queue = append(queue, n)
			}
		}
	}
	slices.SortFunc(s.Paths, comparePath)
	return nodes, nil
}
func comparePath(a, b domain.CasePath) int {
	return cmp.Or(cmp.Compare(b.Strength, a.Strength), cmp.Compare(len(a.Legs), len(b.Legs)), slices.Compare(a.Legs, b.Legs))
}
func ranked(items []evidence, root string) []string {
	score := func(e evidence) int {
		n := 0
		if e.Kind == "occurrence" {
			n += 16
		}
		if e.From == root || e.To == root {
			n += 8
		}
		if e.Trusted {
			n += 4
		}
		if e.Group != "" {
			n += 2
		}
		if e.Active {
			n++
		}
		return n
	}
	slices.SortFunc(items, func(a, b evidence) int {
		return cmp.Or(cmp.Compare(score(b), score(a)), b.PublishedAt.Compare(a.PublishedAt), cmp.Compare(b.Rank, a.Rank), cmp.Compare(a.ID, b.ID))
	})
	var result []string
	groups := map[string]bool{}
	used := map[string]bool{}
	add := func(e evidence) {
		if !used[e.ID] && len(result) < 10 {
			result = append(result, e.ID)
			groups[e.Group] = true
			used[e.ID] = true
		}
	}
	for _, side := range []bool{false, true} {
		for _, e := range items {
			if e.Kind == "assertion" && (e.Statement == "deny") == side {
				add(e)
				break
			}
		}
	}
	for _, e := range items {
		if e.Group != "" && !groups[e.Group] {
			add(e)
		}
	}
	for _, e := range items {
		add(e)
	}
	return result
}
