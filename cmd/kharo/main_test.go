package main

import (
	"encoding/json"
	"testing"

	"github.com/dagulv/kharoborathus/internal/market"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
)

func TestMissingDraft(t *testing.T) {
	encode := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	status := func(gap string) rs.Status {
		return rs.Status{Session: market.Session{ID: "s", State: "succeeded"}, Summary: rs.Summary{Gaps: []string{"relation_review", gap}}}
	}
	result := func(gap string) map[string]any {
		return map[string]any{"session": status(gap), "artifacts": []market.Artifact{}, "nextCursor": 0}
	}
	for name, tc := range map[string]struct {
		body []byte
		want bool
	}{
		"status":              {encode(status("draft_unavailable")), true},
		"result":              {encode(result("draft_unavailable")), true},
		"other gap in status": {encode(status("draft_citations_unverified")), false},
		"other gap in result": {encode(result("draft_citations_unverified")), false},
		"invalid JSON":        {[]byte(`{"gaps":["draft_unavailable"]`), false},
		"empty":               {nil, false},
	} {
		if got := missingDraft(tc.body); got != tc.want {
			t.Errorf("%s: missingDraft(%s) = %t, want %t", name, tc.body, got, tc.want)
		}
	}
}
