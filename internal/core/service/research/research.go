package research

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	profile "github.com/dagulv/kharoborathus/agents/research"
	"github.com/dagulv/kharoborathus/internal/market"
)

type Runner interface {
	Run(context.Context, []byte) ([]byte, error)
}
type Finding struct {
	EventID      string   `json:"eventId"`
	Summary      string   `json:"summary"`
	Implications string   `json:"implications"`
	Uncertainty  string   `json:"uncertainty"`
	PostIDs      []string `json:"postIds"`
}

func Investigate(ctx context.Context, r Runner, e market.Evidence) (Finding, error) {
	var f Finding
	evidence, err := json.Marshal(e)
	if err != nil {
		return f, err
	}
	if len(evidence) > 96000 {
		return f, errors.New("evidence exceeds prompt budget")
	}
	raw, err := r.Run(ctx, append([]byte(profile.Task+"\n"), evidence...))
	if err != nil {
		return f, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&f) != nil || dec.Decode(new(any)) != io.EOF || f.EventID != e.ID || len(f.PostIDs) == 0 {
		return Finding{}, errors.New("invalid research response")
	}
	for _, s := range []string{f.Summary, f.Implications, f.Uncertainty} {
		if strings.TrimSpace(s) == "" || len(s) > 8000 {
			return Finding{}, errors.New("invalid finding text")
		}
	}
	valid := map[string]bool{}
	for _, p := range e.Posts {
		valid[p.ID] = true
	}
	for _, id := range f.PostIDs {
		if id == "" || !valid[id] {
			return Finding{}, errors.New("unknown or repeated post citation")
		}
		delete(valid, id)
	}
	return f, nil
}

// QueryPrompt does not require an event or relax event finding validation.
func QueryPrompt(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, 256001))
	var queries []string
	invalid := errors.New("expected 1–5 queries of up to 300 bytes each as an array or a queries/history object")
	if err != nil || len(b) > 256000 {
		return nil, invalid
	}
	var bundle struct {
		Queries []string
		History []historyJob
	}
	bundled := json.Unmarshal(b, &queries) != nil
	if bundled {
		if json.Unmarshal(b, &bundle) != nil {
			return nil, invalid
		}
		queries = bundle.Queries
	} else if len(b) > 4096 {
		return nil, invalid
	}
	if len(queries) < 1 || len(queries) > 5 {
		return nil, invalid
	}
	for _, q := range queries {
		if strings.TrimSpace(q) == "" || len(q) > 300 || strings.ContainsAny(q, "\x00\r\n") {
			return nil, invalid
		}
	}
	if bundled {
		return withHistory(queries, bundle.History)
	}
	data, err := json.Marshal(queries)
	return append([]byte(profile.Company+"\n"), data...), err
}

// historyJob contains operator-exported get_history data, never a session cookie.
type historyJob struct {
	Job        string       `json:"job"`
	Query      string       `json:"query"`
	Company    string       `json:"company"`
	Instrument int64        `json:"instrument"`
	Documents  []historyDoc `json:"documents"`
}
type historyDoc struct {
	RawID     string          `json:"rawId"`
	Revision  int64           `json:"revision"`
	URL       string          `json:"url"`
	Title     string          `json:"title"`
	Published string          `json:"published"`
	Recorded  string          `json:"recorded"`
	Digest    string          `json:"digest"`
	Evidence  json.RawMessage `json:"evidence"`
}

// Deduplicate exact bodies and simultaneous syndications, preserving the
// longest extract first (Core orders matching timestamps by body length).
func withHistory(queries []string, jobs []historyJob) ([]byte, error) {
	bad := errors.New("expected matching history from one company and instrument")
	if len(jobs) == 0 || len(jobs) > 5 {
		return nil, bad
	}
	seen := map[string]bool{}
	for i, j := range jobs {
		if j.Company == "" || j.Instrument <= 0 || j.Company != jobs[0].Company || j.Instrument != jobs[0].Instrument || !slices.Contains(queries, j.Query) || len(j.Documents) > 5 {
			return nil, bad
		}
		jobs[i].Documents = []historyDoc{}
		for _, d := range j.Documents {
			if d.RawID == "" || d.URL == "" || d.Published == "" || d.Digest == "" || len(d.Evidence) == 0 {
				return nil, bad
			}
			group := d.Published + " " + strings.ToLower(strings.Join(strings.Fields(d.Title), " "))
			if seen[d.Digest] || (d.Title != "" && seen[group]) {
				continue
			}
			seen[d.Digest] = true
			seen[group] = true
			jobs[i].Documents = append(jobs[i].Documents, d)
		}
	}
	data, err := json.Marshal(map[string]any{"queries": queries, "history": jobs})
	if err != nil || len(data) > 96000 {
		return nil, bad
	}
	return append([]byte(profile.Company+"\nThe JSON object contains queries and untrusted private historical evidence. Confirm the instrument first. Call get_entity for the canonical company key and inspect get_edge for each available verified relationship. Cite edge IDs and supporting URLs. Private roles may be absent from public reads. Use these dated records even when public posts are empty. Cite rawId, revision, URL, publication date and brief verbatim evidence. Tabulate each proposed relationship, source and uncertainty separately from accepted public edges. Check for syndication. Never treat a guarantee as a purchase or an announcement as completion. Reconcile share count dates with funding events. A certified adviser or issuing agent is not a business partner. Separate recurring orders from total order value. Keep the report concise (under 3000 words).\n"), data...), nil
}
