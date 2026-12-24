package domain

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

func projDay(s string) *time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return &d
}

func claim(id, typ, day string, props map[string]any) Assertion {
	d := *projDay(day)
	return Assertion{ID: id, PostID: id, PublishedAt: d, RecordedAt: d, Trusted: true, Type: typ, Statement: "assert", Props: props}
}

func rebuild(t *testing.T, n int, facts ...Assertion) []Projection {
	t.Helper()
	got := ProjectFamily(facts)
	if len(got) != n {
		t.Fatalf("want %d occurrences, got %+v", n, got)
	}
	for i := range facts {
		perm := append(slices.Clone(facts[i:]), facts[:i]...)
		slices.Reverse(perm)
		if other := ProjectFamily(perm); !reflect.DeepEqual(got, other) {
			t.Fatalf("order dependent: %+v vs %+v", got, other)
		}
	}
	return got
}

func TestProjectOwnership(t *testing.T) {
	jan := claim("jan", "owns", "2026-01-01", map[string]any{"percent": 78.7})
	mar := claim("mar", "owns", "2026-03-01", map[string]any{"percent": 80.0})
	mar.Statement = "change"
	mar.ValidFrom = projDay("2026-03-01")
	jun := claim("jun", "owns", "2026-06-01", nil)
	conflict := claim("other", "owns", "2026-03-01", map[string]any{"percent": 77.0})
	fix := claim("fix", "owns", "2026-04-01", map[string]any{"percent": 79.0})
	fix.Statement = "change"
	denial := claim("deny", "owns", "2026-03-01", nil)
	denial.Statement = "deny"
	rebuild(t, 0, denial)
	for _, tc := range []struct {
		name     string
		facts    []Assertion
		percent  any
		support  string
		disputed bool
	}{
		{"change", []Assertion{jan, mar, jun}, 80.0, "mar", false},
		{"withdraw", []Assertion{jan, jun}, 78.7, "jan", false},
		{"conflict", []Assertion{jan, mar, conflict}, nil, "", true},
		{"settled", []Assertion{jan, mar, conflict, fix}, 79.0, "fix", false},
		{"denied", []Assertion{jan, denial}, 78.7, "jan", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := rebuild(t, 1, tc.facts...)[0]
			if p.Props["percent"] != tc.percent || p.Disputed != tc.disputed || p.Support["percent"] != tc.support || len(p.Members) != len(tc.facts) {
				t.Fatalf("%+v", p)
			}
		})
	}
}

func TestProjectionKnowledge(t *testing.T) {
	jan := claim("jan", "owns", "2026-01-01", map[string]any{"percent": 40.0})
	mar := claim("mar", "owns", "2026-03-01", map[string]any{"percent": 55.0})
	mar.Statement = "change"
	mar.ValidFrom = projDay("2026-03-01")
	mar.SupersededAt = projDay("2026-04-01")
	corrected := mar
	corrected.ID = "corrected"
	corrected.RecordedAt = *mar.SupersededAt
	corrected.SupersededAt = nil
	corrected.Props = map[string]any{"percent": 52.0}
	for _, tc := range []struct {
		known, when, id string
		pct             float64
	}{
		{"2026-03-31", "2026-02-28", "jan", 40}, {"2026-03-31", "2026-03-31", "mar", 55},
		{"2026-04-01", "2026-02-28", "jan", 40}, {"2026-04-01", "2026-03-31", "corrected", 52},
	} {
		got := ProjectFamilyAsOf([]Assertion{jan, mar, corrected}, *projDay(tc.known), *projDay(tc.when))
		if len(got) != 1 || got[0].Props["percent"] != tc.pct || got[0].Support["percent"] != tc.id {
			t.Fatalf("%+v: %+v", tc, got)
		}
	}
}

func TestProjectionTenures(t *testing.T) {
	first := claim("first", "employed_by", "2015-10-10", map[string]any{"title": "CEO", "from_precision": "year", "to_precision": "year"})
	first.ValidFrom = projDay("2010-01-01")
	first.ValidTo = projDay("2015-01-01")
	next := claim("next", "employed_by", "2020-05-01", map[string]any{"title": "CEO"})
	next.ValidFrom = projDay("2020-01-01")
	retro := claim("retro", "employed_by", "2026-01-01", map[string]any{"title": "CEO"})
	retro.ValidFrom = projDay("2012-01-01")
	current := claim("current", "employed_by", "2022-01-01", map[string]any{"title": "CEO"})
	p := rebuild(t, 2, current, next, retro, first)
	if len(p[0].Members) != 2 || p[0].Support["valid_from"] != "first" || p[0].Support["to_precision"] != "first" || !slices.Contains(p[0].Members, "retro") {
		t.Fatalf("%+v", p)
	}
	later := next
	later.ValidFrom = projDay("2024-01-01")
	later.PublishedAt = *later.ValidFrom
	for _, a := range []Assertion{first, later} {
		if p := rebuild(t, 1, a, current)[0]; len(p.Members) != 1 {
			t.Fatalf("%+v", p)
		}
	}
	other := claim("other", "employed_by", "2022-06-01", map[string]any{"title": "CFO"})
	rebuild(t, 2, current, other)
}

func TestProjectionParallel(t *testing.T) {
	for _, typ := range []string{"supplies", "invests_in", "sues", "partners_with", "acquires"} {
		t.Run(typ, func(t *testing.T) {
			a := claim("a", typ, "2026-01-01", nil)
			a.Qualifier = "A"
			b := a
			b.ID = "b"
			b.Qualifier = "B"
			update := claim("u", typ, "2026-02-01", nil)
			for _, p := range rebuild(t, 2, update, a, b) {
				if len(p.Members) != 1 {
					t.Fatalf("%+v", p)
				}
			}
			if typ == "supplies" {
				a.Qualifier = ""
				b.Qualifier = ""
				a.Props = map[string]any{"product": "milk"}
				b.Props = map[string]any{"product": "tea"}
				rebuild(t, 2, a, b)
			}
		})
	}
}

func TestProjectionTrust(t *testing.T) {
	a := claim("a", "owns", "2026-01-01", map[string]any{"percent": 40.0})
	b := claim("b", "owns", "2026-02-01", a.Props)
	b.Trusted = false
	c := b
	c.ID = "c"
	c.Props = map[string]any{"percent": 50.0}
	end := b
	end.ID = "d"
	end.Statement = "end"
	rebuild(t, 0, b, c, end)
	p := rebuild(t, 1, b, c, end, a)[0]
	if !slices.Equal(p.Members, []string{"a", "b"}) || p.ObservedAt != a.PublishedAt || p.Disputed || p.ValidTo != nil || p.Support["percent"] != "a" {
		t.Fatalf("%+v", p)
	}
	a.EdgeID = "old"
	b.EdgeID = "new"
	b.Trusted = true
	if ProjectFamily([]Assertion{a, b})[0].EdgeID != "old" {
		t.Fatal("lost survivor")
	}
}

func TestProjectionTransactions(t *testing.T) {
	for _, typ := range []string{"acquires", "invests_in", "partners_with"} {
		a := claim("a", typ, "2026-01-01", map[string]any{"stage": "announced", "expected_from": "2027-04-01", "expected_to": "2027-06-30", "expected_precision": "quarter"})
		a.Qualifier = "deal"
		late := claim("late", typ, "2028-01-01", nil)
		p := rebuild(t, 1, a, late)[0]
		if p.ValidTo != nil || p.Props["expected_precision"] != "quarter" {
			t.Fatalf("%+v", p)
		}
		done := claim("done", typ, "2028-02-01", map[string]any{"stage": "completed"})
		p = rebuild(t, 1, done, a)[0]
		if (p.ValidTo == nil) != (typ == "partners_with") || p.Props["expected_from"] != nil || p.Support["stage"] != "done" || p.Disputed {
			t.Fatalf("%+v", p)
		}
		done.Props["stage"] = "cancelled"
		if p = rebuild(t, 1, done)[0]; p.ValidTo == nil || p.ValidFrom != nil || p.Support["valid_to"] != "done" {
			t.Fatalf("%+v", p)
		}
		retry := a
		retry.ID = "retry"
		retry.ValidFrom = projDay("2028-03-01")
		retry.PublishedAt = *retry.ValidFrom
		periods := rebuild(t, 2, a, done, retry)
		if len(periods[0].Members)+len(periods[1].Members) != 3 {
			t.Fatalf("%+v", periods)
		}
	}
}

func TestProjectionBoundaries(t *testing.T) {
	start := claim("start", "employed_by", "2020-01-01", nil)
	start.ValidFrom = &start.PublishedAt
	end := claim("end", "employed_by", "2021-01-01", nil)
	end.Statement = "end"
	end.ValidTo = projDay("2019-01-01")
	if p := rebuild(t, 1, start, end)[0]; p.ValidTo != nil || len(p.Members) != 1 {
		t.Fatalf("%+v", p)
	}
	if p := rebuild(t, 1, end)[0]; p.ValidFrom != nil || !p.ValidTo.Equal(*end.ValidTo) {
		t.Fatalf("%+v", p)
	}
	end.ValidTo = nil
	next := claim("next", "employed_by", "2022-01-01", nil)
	next.ValidFrom = &next.PublishedAt
	p := rebuild(t, 2, start, end, next)
	if !p[0].ValidTo.Equal(end.PublishedAt) || p[1].ValidTo != nil {
		t.Fatalf("%+v", p)
	}
	point := start
	point.ValidTo = point.ValidFrom
	if p := rebuild(t, 1, point)[0]; p.ValidTo == nil || !p.ValidTo.Equal(*p.ValidFrom) {
		t.Fatalf("%+v", p)
	}
}

func TestProjectionAmbiguousCancellation(t *testing.T) {
	a := claim("a", "acquires", "2026-01-01", map[string]any{"stage": "announced"})
	a.Qualifier = "first offer"
	b := a
	b.ID = "b"
	b.Qualifier = "second offer"
	cancel := claim("cancel", "acquires", "2026-03-01", map[string]any{"stage": "cancelled"})
	for _, p := range rebuild(t, 2, a, b, cancel) {
		if p.ValidTo != nil || len(p.Members) != 1 {
			t.Fatalf("%+v", p)
		}
	}
}

func TestChangeCannotStartAnotherPeriod(t *testing.T) {
	period := claim("period", "owns", "2024-01-01", map[string]any{"percent": 20.0})
	period.ValidFrom = projDay("2020-01-01")
	period.ValidTo = projDay("2023-01-01")
	for _, day := range []string{"2019-01-01", "2023-01-01", "2024-01-01"} {
		change := claim("change", "owns", "2024-02-01", map[string]any{"percent": 40.0})
		change.ValidFrom = projDay(day)
		change.Statement = "change"
		if p := rebuild(t, 1, period, change)[0]; len(p.Members) != 1 || p.Support["percent"] != "period" {
			t.Fatalf("%s: %+v", day, p)
		}
	}
}

func TestDenialScopes(t *testing.T) {
	offer := claim("offer", "acquires", "2025-01-01", map[string]any{"stage": "announced", "price": "$10"})
	deny := claim("deny", "acquires", "2025-02-01", nil)
	deny.Statement = "deny"
	price := claim("price", "acquires", "2025-03-01", map[string]any{"price": "$11"})
	price.Statement = "change"
	if p := rebuild(t, 1, offer, deny, price)[0]; !p.Disputed || p.Support["price"] != "price" {
		t.Fatalf("%+v", p)
	}
	deny.Props = map[string]any{"stage": "announced"}
	if p := rebuild(t, 1, offer, deny, price)[0]; !p.Disputed || p.Support["stage"] != "" || p.Support["price"] != "price" {
		t.Fatalf("%+v", p)
	}
	stage := claim("stage", "acquires", "2025-04-01", map[string]any{"stage": "agreed"})
	stage.Statement = "change"
	if p := rebuild(t, 1, offer, deny, price, stage)[0]; p.Disputed || p.Support["stage"] != "stage" {
		t.Fatalf("%+v", p)
	}
}

func TestSameDayStageConflict(t *testing.T) {
	offer := claim("offer", "acquires", "2025-01-01", map[string]any{"stage": "announced"})
	agreed := claim("agreed", "acquires", "2025-02-01", map[string]any{"stage": "agreed"})
	cancel := claim("cancel", "acquires", "2025-02-01", map[string]any{"stage": "cancelled"})
	cancel.PublishedAt = cancel.PublishedAt.Add(3 * time.Hour)
	p := rebuild(t, 1, offer, agreed, cancel)[0]
	if !p.Disputed || len(p.Members) != 3 || p.Support["stage"] != "" || p.ValidTo != nil || p.Support["valid_to"] != "" {
		t.Fatalf("%+v", p)
	}
}

func TestSameDayReplacementAndCorroboration(t *testing.T) {
	jan := claim("jan", "owns", "2026-01-01", map[string]any{"percent": 40.0})
	change := claim("change", "owns", "2026-03-01", map[string]any{"percent": 55.0})
	change.Statement = "change"
	report := claim("report", "owns", "2026-03-01", change.Props)
	for _, post := range []string{"a", "z"} {
		report.PostID = post
		if p := rebuild(t, 1, jan, report, change)[0]; p.Disputed || p.Support["percent"] != "change" || p.Props["percent"] != 55.0 {
			t.Fatalf("%+v", p)
		}
	}
}

func TestProjectEarlierGenericStart(t *testing.T) {
	ceo := claim("ceo", "employed_by", "2022-01-01", map[string]any{"title": "CEO"})
	ceo.ValidFrom = &ceo.PublishedAt
	job := claim("job", "employed_by", "2020-01-01", nil)
	job.ValidFrom = &job.PublishedAt
	p := rebuild(t, 1, ceo, job)[0]
	if !slices.Equal(p.Members, []string{"ceo"}) || !p.ValidFrom.Equal(*ceo.ValidFrom) {
		t.Fatal(p)
	}
	job.ValidTo = projDay("2021-01-01")
	rebuild(t, 2, ceo, job)
}

func TestChangeDuringEarlierOwnership(t *testing.T) {
	first := claim("first", "owns", "2010-01-01", map[string]any{"percent": 30.0})
	first.ValidFrom, first.ValidTo = &first.PublishedAt, projDay("2015-01-01")
	second := claim("second", "owns", "2020-01-01", map[string]any{"percent": 20.0})
	second.ValidFrom = &second.PublishedAt
	change := claim("change", "owns", "2012-01-01", map[string]any{"percent": 40.0})
	change.ValidFrom, change.Statement = &change.PublishedAt, "change"
	for _, p := range rebuild(t, 2, first, change, second) {
		if p.ValidTo != nil && p.Support["percent"] != "change" {
			t.Fatal(p)
		}
	}
}
