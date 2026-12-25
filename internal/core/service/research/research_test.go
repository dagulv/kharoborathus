package research

import (
	"context"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/market"
)

type reply string

func (r reply) Run(context.Context, []byte) ([]byte, error) { return []byte(r), nil }
func TestValidate(t *testing.T) {
	e := market.Evidence{Event: domain.Event{ID: "event"}, Posts: []market.Report{{ID: "post"}}}
	const prefix = `{"summary":"fact","implications":"effect","uncertainty":"unknown","eventId":"event","postIds":`
	for _, s := range []string{`[]}`, `["invented"]}`, `["post","post"]}`, `["post"]}{}`, `["post"],"extra":1}`} {
		if _, err := Investigate(t.Context(), reply(prefix+s), e); err == nil {
			t.Error("accepted", s)
		}
	}
	if _, err := Investigate(t.Context(), reply(prefix+`["post"]}`), e); err != nil {
		t.Fatal(err)
	}
}

func TestQueryPrompt(t *testing.T) {
	for _, s := range []string{`[]`, `["  "]`, `["a","b","c","d","e","f"]`, `["a"]{}`, strings.Repeat("x", 5000)} {
		if _, err := QueryPrompt(strings.NewReader(s)); err == nil {
			t.Error("accepted invalid query input")
		}
	}
	p, err := QueryPrompt(strings.NewReader(`["QBIM Q-Sales"]`))
	if err != nil || !strings.HasSuffix(string(p), `["QBIM Q-Sales"]`) {
		t.Fatal(err)
	}
}

func TestHistoryPrompt(t *testing.T) {
	const b = `{"queries":["A results"],"history":[{"query":"A results","company":"a","instrument":1,"documents":[
 {"rawId":"primary","title":"A report","url":"https://example.test/a","published":"2026-01-01","digest":"x","evidence":{"kind":"report"}},
 {"rawId":"copy","title":"A REPORT","url":"https://example.test/b","published":"2026-01-01","digest":"y","evidence":{"kind":"report"}}]}]}`
	p, err := QueryPrompt(strings.NewReader(b))
	if err != nil || !strings.Contains(string(p), "primary") || strings.Contains(string(p), `"copy"`) {
		t.Fatal(err, string(p))
	}
	if _, err := QueryPrompt(strings.NewReader(strings.Replace(b, "A results", "B results", 1))); err == nil {
		t.Fatal("unrelated job")
	}
}
