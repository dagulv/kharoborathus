package casework

import (
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"testing"
	"time"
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
