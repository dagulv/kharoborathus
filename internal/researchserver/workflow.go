package researchserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/research"
	"github.com/dagulv/kharoborathus/internal/market"
	"github.com/google/uuid"
)

type args = map[string]any
type work struct {
	*Server
	ctx       context.Context
	j         market.Session
	p         Profile
	r         Request
	x         progress
	stage     []market.Artifact
	published string
	wait      time.Duration
}

func (w *work) block(reason string) {
	w.j.State = "blocked"
	w.j.Reason = reason
	w.x.Since = time.Time{}
}
func (w *work) gap(g string) {
	if !slices.Contains(w.x.Gaps, g) {
		w.x.Gaps = append(w.x.Gaps, g)
	}
}
func (w *work) poll() {
	if w.x.Since.IsZero() {
		w.x.Since = time.Now().UTC()
	}
	if w.Deadline > 0 && time.Since(w.x.Since) > w.Deadline {
		w.block("poll_deadline")
		return
	}
	w.wait = w.Poll
	w.j.State = "waiting"
}
func (w *work) call(op, key string, a any, to any) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	b, e := w.Tools.Call(w.ctx, op, a)
	if e != nil {
		return e
	}
	if !json.Valid(b) || len(b) > 128<<10 {
		return Invalid
	}
	if to != nil {
		if e = json.Unmarshal(b, to); e != nil {
			return e
		}
	}
	if key != "" {
		w.x.Evidence[key] = b
	}
	return nil
}
func (w *work) issuer() args {
	return args{"company": w.p.Company, "instrument": w.p.Instrument, "ticker": w.p.Ticker, "isin": w.p.ISIN}
}
func (w *work) entity() error {
	var ent domain.PublicEntity
	if e := w.call("get_entity", "entity", args{"id": w.p.Company}, &ent); e != nil {
		return e
	}
	for _, v := range ent.VerifiedIssuers {
		if v.Instrument == w.p.Instrument && v.ISIN == w.p.ISIN && v.Ticker == w.p.Ticker {
			return nil
		}
	}
	return Forbidden
}
func (w *work) approved() ([]string, error) {
	var allowed map[string]discovery.Approval
	if e := w.call("list_discovery", "", args{}, &allowed); e != nil {
		return nil, e
	}
	var keys []string
	for _, q := range w.p.Queries {
		a := discovery.Approval{Instrument: w.p.Instrument, Company: w.p.Company, Lang: w.p.Lang, Query: q}
		k := domain.CaseHash(a)
		if allowed[k] != a {
			return nil, Forbidden
		}
		keys = append(keys, k)
	}
	return keys, nil
}
func (w *work) step() error {
	switch w.j.Phase {
	case "identity":
		var rows []struct {
			ID           int64 `json:"ins_id"`
			Ticker, ISIN string
		}
		if e := w.call("find_instrument", "directory", args{"search": w.p.ISIN}, &rows); e != nil {
			return e
		}
		var d []domain.Decision
		if e := w.call("evaluate_company", "identity", w.issuer(), &d); e != nil {
			return e
		}
		if len(d) != 1 {
			return Invalid
		}
		w.x.Reviews = nil
		switch d[0].Outcome {
		case "verified":
			found := false
			for _, row := range rows {
				if row.ID == w.p.Instrument && row.ISIN == w.p.ISIN && row.Ticker == w.p.Ticker {
					found = true
				}
			}
			if !found {
				w.block("profile_identity_mismatch")
				return nil
			}
			if e := w.entity(); e != nil {
				return e
			}
		case "ambiguous", "conflicting":
			w.x.Reviews = []string{d[0].ID}
			w.poll()
			w.j.Reason = "identity_review"
			return nil
		case "rejected":
			w.j.State = "failed"
			w.j.Reason = "issuer_rejected"
			return nil
		default:
			w.block("issuer_evidence_missing")
			return nil
		}
		w.j.Phase = "relations"
		if w.r.Discover {
			w.j.Phase = "submit"
		}
	case "submit":
		if e := w.entity(); e != nil {
			return e
		}
		keys, e := w.approved()
		if errors.Is(e, Forbidden) {
			w.block("approval_changed")
			return nil
		}
		if e != nil {
			return e
		}
		var j Job
		if e = w.call("queue_discovery", "", args{"key": keys[len(w.x.Jobs)]}, &j); e != nil {
			return e
		}
		if uuid.Validate(j.ID) != nil {
			return Invalid
		}
		w.x.Jobs = append(w.x.Jobs, j)
		if len(w.x.Jobs) == len(keys) {
			w.j.Phase = "intake"
		}
	case "intake":
		return w.intake()
	case "relations":
		if e := w.entity(); e != nil {
			return e
		}
		var ds []domain.Decision
		if e := w.call("evaluate_relations", "decisions", w.issuer(), &ds); e != nil {
			return e
		}
		w.x.Counts = map[string]int{}
		w.x.Reviews = nil
		w.x.Decisions = ds
		for _, d := range ds {
			w.x.Counts[d.Outcome]++
			if d.Reused {
				w.x.Counts["reused"]++
			}
			if d.Human {
				w.x.Counts["human"]++
			}
			if d.Outcome == "ambiguous" || d.Outcome == "conflicting" {
				w.x.Reviews = append(w.x.Reviews, d.ID)
				w.gap("relation_review")
			}
			if d.Outcome == "insufficient" {
				w.gap("relation_evidence_missing")
			}
		}
		w.j.Phase = "snapshot"
	case "snapshot":
		return w.snapshot()
	case "case":
		if w.x.CaseID == "" {
			if e := w.entity(); e != nil {
				return e
			}
			a := w.p.Case
			a["company"] = w.p.Company
			a["idempotencyKey"] = w.j.ID
			var r Job
			if e := w.call("start_case", "", a, &r); e != nil {
				return e
			}
			if uuid.Validate(r.ID) != nil {
				return Invalid
			}
			w.x.CaseID = r.ID
			return nil
		}
		var page struct{ Status, NextCursor string }
		if e := w.call("get_case", fmt.Sprintf("case-%04d", w.x.Page), args{"id": w.x.CaseID, "cursor": w.x.Cursor}, &page); e != nil {
			return e
		}
		switch page.Status {
		case "finished":
			if page.NextCursor != "" {
				if w.x.Page >= 100 || page.NextCursor == w.x.Cursor {
					return Invalid
				}
				w.x.Page++
				w.x.Cursor = page.NextCursor
				return nil
			}
			if e := w.call("case_paths", "paths", args{"id": w.x.CaseID}, nil); e != nil {
				return e
			}
		case "failed", "cancelled", "expired":
			w.gap("case_" + page.Status)
		default:
			w.poll()
			return nil
		}
		w.j.Phase = "draft"
	case "draft":
		return w.draft()
	case "upload":
		return w.upload()
	default:
		w.j.State = "failed"
		w.j.Reason = "unknown_phase"
	}
	return nil
}

type intake struct {
	URL, Status, RawID, RawStatus, PublicPostID string
	Archived                                    bool
}

func (w *work) intake() error {
	pending := false
	for i, j := range w.x.Jobs {
		var r struct {
			Company, Query, State string
			Instrument            int64
			Intake                []intake
		}
		if e := w.call("get_discovery", "job-"+j.ID, args{"id": j.ID}, &r); e != nil {
			return e
		}
		if r.Company != w.p.Company || r.Instrument != w.p.Instrument || r.Query != w.p.Queries[i] {
			return Forbidden
		}
		w.x.Jobs[i].State = r.State
		switch r.State {
		case "filtered":
			if len(r.Intake) == 0 {
				w.gap("empty_" + j.ID)
			}
			for _, item := range r.Intake {
				if item.Archived || item.PublicPostID != "" {
					continue
				}
				if item.Status == "pending" || item.RawStatus == "pending" || item.RawStatus == "processing" {
					pending = true
				} else {
					w.gap("missing_" + j.ID)
				}
			}
		case "expired", "attempt_limit", "blocked", "rejected":
			w.gap(r.State + "_" + j.ID)
		default:
			pending = true
		}
	}
	if pending {
		w.poll()
	} else {
		w.j.Phase = "relations"
	}
	return nil
}
func (w *work) snapshot() error {
	if e := w.entity(); e != nil {
		return e
	}
	for _, op := range []string{"search_posts", "search_events"} {
		if e := w.call(op, op, args{"entity": w.p.Company}, nil); e != nil {
			return e
		}
	}
	for _, j := range w.x.Jobs {
		var job struct{ Intake []intake }
		if e := json.Unmarshal(w.x.Evidence["job-"+j.ID], &job); e != nil {
			return e
		}
		for _, it := range job.Intake {
			for _, op := range []string{"get_trace", "get_raw_post", "get_post"} {
				id := it.RawID
				if op == "get_post" {
					id = it.PublicPostID
				}
				if id != "" && w.x.Evidence[op+id] == nil {
					if err := w.call(op, op+id, args{"id": id}, nil); err != nil {
						w.gap(op + "_unavailable")
					}
				}
			}
		}
	}
	for _, d := range w.x.Decisions {
		if d.Edge == "" || d.Outcome != "verified" {
			continue
		}
		if e := w.call("get_edge", "edge-"+d.Edge, args{"id": d.Edge}, nil); e != nil {
			if e = w.call("get_private_edge", "private-"+d.Edge, args{"id": d.Edge}, nil); e != nil {
				w.gap("edge_unavailable")
			}
		}
	}
	series := args{"instrument": w.p.Instrument, "through": w.j.Created.UTC().Format(time.DateOnly)}
	for _, op := range []string{"Quarter", "Year", "R12", "get_prices", "get_insiders"} {
		name, a := op, series
		if !strings.HasPrefix(op, "get_") {
			name = "get_fundamentals"
			a = args{"series": series, "kind": op}
		}
		var rows []json.RawMessage
		if e := w.call(name, op, a, &rows); e != nil {
			return e
		}
		if len(rows) == 0 {
			w.gap(op + "_missing")
		}
		if len(rows) == 10 {
			w.gap(op + "_possibly_truncated")
		}
	}
	w.j.Phase = "draft"
	if w.r.LocalCase {
		w.j.Phase = "case"
	}
	return nil
}

func (w *work) artifact(id, kind string, b []byte) {
	w.stage = append(w.stage, market.Artifact{ID: id, Kind: kind, Digest: researchstore.Hash(b), Size: len(b), Bytes: b})
}
func (w *work) draft() error {
	var histories []json.RawMessage
	w.x.Sources = map[string][]string{}
	seen := map[string]string{}
	for i, j := range w.x.Jobs {
		if j.State != "filtered" {
			continue
		}
		var h struct {
			Company, Query string
			Instrument     int64
			Documents      []struct {
				RawID, Digest, Title, Published string
				Evidence                        struct{ Relations []struct{ Type string } }
			}
		}
		key := "history-" + j.ID
		if e := w.call("get_history", key, args{"id": j.ID}, &h); e != nil {
			return e
		}
		if h.Company != w.p.Company || h.Instrument != w.p.Instrument || h.Query != w.p.Queries[i] {
			return Forbidden
		}
		sensitive := false
		for _, d := range h.Documents {
			group := d.Published + " " + strings.ToLower(strings.Join(strings.Fields(d.Title), " "))
			hash := d.Digest
			if prior := seen[group]; prior != "" && d.Title != "" {
				hash = prior
			}
			seen[group] = hash
			if !slices.Contains(w.x.Sources[hash], d.RawID) {
				w.x.Sources[hash] = append(w.x.Sources[hash], d.RawID)
			}
			for _, r := range d.Evidence.Relations {
				if r.Type == "employed_by" || r.Type == "board_member_of" {
					sensitive = true
				}
			}
		}
		if sensitive {
			w.gap("restricted_history")
		}
		if w.p.AllowHistory && !sensitive {
			histories = append(histories, w.x.Evidence[key])
		}
	}
	if w.r.Draft {
		if err := w.entity(); err != nil {
			return err
		}
		if _, err := w.approved(); err != nil {
			return err
		}
		var input any = w.p.Queries
		if len(histories) > 0 {
			input = args{"queries": w.p.Queries, "history": histories}
		}
		raw, err := json.Marshal(input)
		if err != nil {
			return err
		}
		prompt, err := research.QueryPrompt(bytes.NewReader(raw))
		if err != nil {
			w.block("invalid_prompt")
			return nil
		}
		if err = w.Queue.Reserve(w.ctx, w.j, w.Limit); err != nil {
			if errors.Is(err, market.ErrIdle) {
				w.block("budget")
				return nil
			}
			return err
		}
		result, err := w.Runner.Run(w.ctx, prompt)
		if err != nil || len(result) > 65536 || !utf8.Valid(result) || len(bytes.TrimSpace(result)) == 0 {
			w.block("launch_unknown")
			return nil
		}
		draft, _ := json.Marshal(args{"unverifiedDraft": string(result)})
		normalized, _ := json.Marshal(args{"prompt": string(prompt), "version": "company-v1"})
		w.artifact("input", "input", normalized)
		w.artifact("draft", "draft", draft)
		w.gap("draft_citations_unverified")
	}
	// Split only between complete JSON records. Never truncate a source.
	keys := make([]string, 0, len(w.x.Evidence))
	for k := range w.x.Evidence {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	part := map[string]json.RawMessage{}
	n := 0
	size := 2
	flush := func() {
		b, _ := json.Marshal(part)
		w.artifact(fmt.Sprintf("evidence-%04d", n), "evidence", b)
		n++
		part = map[string]json.RawMessage{}
		size = 2
	}
	for _, k := range keys {
		b := w.x.Evidence[k]
		entry, _ := json.Marshal(map[string]json.RawMessage{k: b})
		if size+len(entry) > researchstore.Limit {
			flush()
		}
		part[k] = b
		size += len(entry)
	}
	flush()
	w.x.Evidence = nil
	w.j.Phase = "upload"
	return nil
}
func (w *work) upload() error {
	pending, e := w.Queue.Artifacts(w.ctx, w.j.ID, true)
	if e != nil {
		return e
	}
	if len(pending) > 0 {
		a := pending[0]
		if e = w.Store.Put(w.ctx, researchstore.Key(w.j.ID, a.Kind, a.Digest), a.Bytes); e != nil {
			return e
		}
		w.published = a.ID
		if a.Kind == "manifest" {
			w.j.Manifest = a.ID
			w.j.State = "succeeded"
			w.j.Phase = "done"
		}
		return nil
	}
	files, e := w.Queue.Artifacts(w.ctx, w.j.ID, false)
	if e != nil {
		return e
	}
	manifest, e := json.Marshal(args{"version": 1, "session": w.j.ID, "cutoff": w.j.Created.UTC(), "request": w.r, "profileHash": w.j.ProfileHash, "instrument": w.p.Instrument, "isin": w.p.ISIN, "summary": w.x.Summary, "decisions": w.x.Decisions, "policy": "issuer-v1", "sources": w.x.Sources, "artifacts": files})
	if e != nil || len(manifest) > researchstore.Limit {
		return Invalid
	}
	w.artifact("manifest", "manifest", manifest)
	return nil
}
