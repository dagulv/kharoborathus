package casework

import (
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func TestVerify(t *testing.T) {
	day, _ := time.Parse(time.DateOnly, "2026-06-30")
	f := family("a", "b", "acquires", day)
	f.Facts[0].Props = map[string]any{"stage": "agreed", "expected_to": "2026-06-30"}
	s := domain.CaseSnapshot{KnownAt: day, ValidAt: "2026-06-30"}
	s.Evidence = project(f, &s)
	if err := Verify(&s); err != nil {
		t.Fatal(err)
	}
	if len(followups(s)) != 0 {
		t.Fatal("early")
	}
	s.ValidAt = "2026-07-01"
	if len(followups(s)) != 1 {
		t.Fatal("missing followup")
	}
	s.Evidence[1].Support["stage"] = "fake"
	if Verify(&s) == nil {
		t.Fatal("invented reference")
	}
}
func TestOrigins(t *testing.T) {
	es := []evidence{{PostID: "a", Group: "issuer", Digest: "x"}, {PostID: "b", Digest: "x", URL: "https://site.test/a#foo"}, {PostID: "c", URL: "https://site.test/a"}, {PostID: "d", Group: "customer"}}
	collapse(es)
	if es[2].Group != "issuer" || es[3].Group != "customer" {
		t.Fatal(es)
	}
}
func TestIndependentFields(t *testing.T) {
	members := []evidence{
		{ID: "old", Trusted: true, Group: "a", Props: map[string]any{"percent": 40.0}},
		{ID: "new", Trusted: true, Group: "b", Props: map[string]any{"percent": 55.0}},
		{ID: "copy", Trusted: true, Group: "b", Props: map[string]any{"percent": 55.0}},
		{ID: "other", Trusted: false, Group: "c", Props: map[string]any{"percent": 55.0}},
	}
	got := fieldOrigins(evidence{Props: map[string]any{"percent": 55.0}}, members)
	if got["percent"].Support != 1 {
		t.Fatal(got)
	}
}
func TestProgress(t *testing.T) {
	a := evidence{ID: "first", Kind: "passage", Digest: "same", PostID: "one", Quote: "a"}
	s := domain.CaseSnapshot{Evidence: []evidence{a}}
	first := progress(&s)
	a.ID = "copy"
	a.PostID = "two"
	s.Evidence = append(s.Evidence, a)
	if first != progress(&s) {
		t.Fatal("copy counted")
	}
	s.Evidence[1].Group = "independent"
	if first == progress(&s) {
		t.Fatal("origin missed")
	}
}
func TestBrokenLeg(t *testing.T) {
	s := domain.CaseSnapshot{Paths: []domain.CasePath{{Nodes: []string{"a", "b"}, Legs: []string{"invented"}, Target: "b"}}}
	if Verify(&s) == nil {
		t.Fatal("unverified path")
	}
}
