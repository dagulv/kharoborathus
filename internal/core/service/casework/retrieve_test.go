package casework

import (
	"context"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"testing"
	"time"
)

type fixture []domain.CaseFamily

func (ff fixture) Families(_ context.Context, id string) (out []domain.CaseFamily, _ []string, _ error) {
	for _, f := range ff {
		if f.From.ID == id || f.To.ID == id {
			out = append(out, f)
		}
	}
	return
}
func family(a, b, typ string, day time.Time) domain.CaseFamily {
	return domain.CaseFamily{From: domain.CaseNode{ID: a, Kind: "company"}, To: domain.CaseNode{ID: b, Kind: "company"}, Facts: []domain.Assertion{{ID: a + b, FromID: a, ToID: b, Type: typ, PublishedAt: day, RecordedAt: day, Statement: "assert", Quote: "This is a fact.", Trusted: true, PostID: a + b}}}
}
func TestPaths(t *testing.T) {
	day := time.Now().UTC()
	people := family("p", "A", "employed_by", day)
	people.From.Kind = "person"
	ff := fixture{family("A", "B", "supplies", day), family("C", "B", "owns", day), people}
	snap := domain.CaseSnapshot{KnownAt: day, ValidAt: day.Format(time.DateOnly)}
	ids, err := walk(t.Context(), ff, "A", 2, &snap)
	if err != nil || len(ids) != 3 || len(snap.Paths) != 2 {
		t.Fatal(err, ids, snap.Paths)
	}
	for _, p := range snap.Paths {
		if p.Target == "C" && len(p.Legs) != 2 {
			t.Fatal(p)
		}
	}
}
func TestSpan(t *testing.T) {
	d := domain.CaseDocument{ID: "p", Content: "Först. Analytiker förnekar att\nNorth Mill fått avtal."}
	e, ok := passage(d, []string{"avtal"})
	if !ok || e.Quote != "Analytiker förnekar att\nNorth Mill fått avtal." || d.Content[e.Start:e.End] != e.Quote {
		t.Fatal(e)
	}
}
