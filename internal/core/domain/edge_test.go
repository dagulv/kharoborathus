package domain

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCleanProps(t *testing.T) {
	got := CleanProps("owns", map[string]any{"percent": 78.7, "title": "ceo", "stage": "done"})
	if len(got) != 1 || got["percent"] != 78.7 {
		t.Fatalf("%v", got)
	}
	if p := CleanProps("owns", map[string]any{"percent": 120.0}); len(p) != 0 {
		t.Fatalf("%v", p)
	}
	if p := CleanProps("acquires", map[string]any{"stage": "announced", "price": strings.Repeat("x", 41)}); len(p) != 1 || p["stage"] != "announced" {
		t.Fatalf("%v", p)
	}
	if p := CleanProps("employed_by", map[string]any{"title": strings.Repeat("x", 81)}); len(p) != 0 {
		t.Fatalf("%v", p)
	}
	if p := CleanProps("sues", nil); p == nil {
		t.Fatal("nil props")
	}
}

func TestParseEdgeDate(t *testing.T) {
	for _, c := range []struct {
		in, want, prec string
		ok             bool
	}{
		{"2024", "2024-01-01", "year", true}, {"2024-03", "2024-03-01", "month", true},
		{"2024-03-20", "2024-03-20", "day", true}, {"20 March", "", "", false}, {"2024-13", "", "", false},
	} {
		d, p, ok := ParseEdgeDate(c.in)
		if ok != c.ok || p != c.prec || (ok && d.Format(time.DateOnly) != c.want) {
			t.Errorf("%s: %v %s %v", c.in, d, p, ok)
		}
	}
}

func TestEdgeTypes(t *testing.T) {
	if len(EdgeTypes) != 13 {
		t.Fatal(len(EdgeTypes))
	}
	if !EdgeTypes["employed_by"].Allows("person", "company") || EdgeTypes["employed_by"].Allows("company", "company") {
		t.Error("employed_by kinds")
	}
	if !EdgeTypes["sues"].Allows("concept", "person") {
		t.Error("sues allows any")
	}
	if f, to := SortTwoWay("partners_with", "volvo_cars", "nvidia"); f != "nvidia" || to != "volvo_cars" {
		t.Error("two-way sort")
	}
	if f, _ := SortTwoWay("owns", "volvo_cars", "nvidia"); f != "volvo_cars" {
		t.Error("one-way kept")
	}
	if !slices.Contains(EntityKinds, PersonKind) {
		t.Error("person kind")
	}
}

func TestEdgeEndpoints(t *testing.T) {
	kinds := append(slices.Clone(EntityKinds), "place")
	for _, c := range []struct {
		typ, from, to string
		role, twoWay  bool
	}{
		{"employed_by", "person", "company organization", true, false},
		{"board_member_of", "person", "company organization", true, false},
		{"founded", "person company", "company organization", true, false},
		{"owns", "person company organization product", "company", true, false},
		{"subsidiary_of", "company", "company", false, false},
		{"holds_office", "person", "organization", true, false},
		{"acquires", "person company", "company product", false, false},
		{"invests_in", "person company organization", "company", true, false},
		{"partners_with", "company organization", "company organization", false, true},
		{"supplies", "company", "company organization", false, false},
		{"competes_with", "company product", "company product", false, true},
		{"sues", strings.Join(EntityKinds, " "), strings.Join(EntityKinds, " "), false, false},
		{"fines", "organization", strings.Join(EntityKinds, " "), false, false},
	} {
		d := EdgeTypes[c.typ]
		if d.Role != c.role || d.TwoWay != c.twoWay {
			t.Error(c.typ)
		}
		for _, f := range kinds {
			for _, to := range kinds {
				want := slices.Contains(strings.Fields(c.from), f) && slices.Contains(strings.Fields(c.to), to)
				if d.Allows(f, to) != want {
					t.Errorf("%s %s %s", f, c.typ, to)
				}
			}
		}
	}
}

func TestEdgeProps(t *testing.T) {
	for _, c := range []struct {
		typ, key string
		limit    int
	}{
		{"supplies", "product", 80}, {"employed_by", "title", 80}, {"invests_in", "amount", 40}, {"acquires", "price", 40}, {"sues", "conditions", 200},
	} {
		s := strings.Repeat("ö", c.limit)
		if CleanProps(c.typ, map[string]any{c.key: s})[c.key] != s || len(CleanProps(c.typ, map[string]any{c.key: s + "x"})) > 0 {
			t.Error(c.key)
		}
	}
	for _, s := range []string{"rumoured", "announced", "agreed", "completed", "cancelled", "done", ""} {
		if (CleanProps("sues", map[string]any{"stage": s})["stage"] == s) != (s != "done" && s != "") {
			t.Error(s)
		}
	}
	if p := CleanProps("owns", map[string]any{"conditions": "pending", "expected": "2027", "from_precision": "day", "to_precision": "month", "expected_from": "2027", "expected_precision": "day", "percent": "78", "other": true}); len(p) > 0 {
		t.Fatal(p)
	}
}

func TestExpectedPeriod(t *testing.T) {
	for _, c := range []struct{ in, from, to, precision string }{
		{"2027-Q2", "2027-04-01", "2027-06-30", "quarter"},
		{"2024-02", "2024-02-01", "2024-02-29", "month"},
		{"2023", "2023-01-01", "2023-12-31", "year"},
		{"2020-03-04", "2020-03-04", "2020-03-04", "day"},
	} {
		r := ExtractedRelation{Type: "acquires", Statement: "assert", Quote: "A to buy B", Props: map[string]any{"expected": c.in, "expected_to": "fake"}}
		a, ok := r.Validate("a", "company", "b", "company", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		p := a.Props
		if !ok || a.ValidTo != nil || len(p) != 3 || p["expected_from"] != c.from || p["expected_to"] != c.to || p["expected_precision"] != c.precision {
			t.Error(c.in, a)
		}
	}
	for _, bad := range []string{"2027-Q5", "0000", "2023-02-29", "2027-Q0", "2024-1"} {
		if p := CleanProps("partners_with", map[string]any{"expected": bad}); len(p) > 0 {
			t.Error(p)
		}
	}
}

func TestRelationValidation(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		to, statement, start, end string
		ok                        bool
	}{
		{"a", "assert", "", "", false}, {"b", "maybe", "", "", false}, {"b", "assert", "2027", "", false}, {"b", "assert", "", "2026-01-02", false},
		{"b", "change", "2025", "2024", false}, {"b", "end", "", "bad", false}, {"b", "deny", "2024", "2024", true},
		{"b", "assert", "2024", "2026-01", true},
	} {
		r := ExtractedRelation{Type: "partners_with", Quote: "A and B", Statement: c.statement, FromDate: c.start, ToDate: c.end}
		a, ok := r.Validate("a", "company", c.to, "organization", at)
		if ok != c.ok || ok && (a.Props["from_precision"] != "year" || a.ValidTo == nil) {
			t.Error(c, a, ok)
		}
	}
}
func TestEdgeJSON(t *testing.T) {
	for _, v := range []any{PublicEdge{}, EdgePreview{}} {
		b, err := json.Marshal(v)
		if err != nil || !strings.Contains(string(b), `"evidence":[]`) || !strings.Contains(string(b), `"validTo":null`) {
			t.Fatal(string(b), err)
		}
	}
}
