package researchserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/market"
	"github.com/jackc/pgx/v5"
)

const historyGap = "history_incomplete"

// servedHistory answers get_history for one job, ten documents at a time. The
// total is the number of documents when the page is served.
type servedHistory struct {
	docs []args
	// before runs ahead of a page. It can change the documents or fail the read.
	before func(offset int) error
	// empty serves a page without documents.
	empty   func(offset int) bool
	company func(offset int) string
	offsets []int
}

func releaseDocs(prefix string, n int) []args {
	docs := make([]args, n)
	for i := range docs {
		id := fmt.Sprintf("%s-%04d", prefix, i)
		day := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -i).Format(time.DateOnly)
		docs[i] = document(id, day, "Release "+id, []string{"QBIM reports"})
	}
	return docs
}

func docIDs(docs []args) (ids []string) {
	for _, d := range docs {
		ids = append(ids, d["rawId"].(string))
	}
	return ids
}

// once runs f ahead of the first read at offset.
func once(at int, f func() error) func(int) error {
	done := false
	return func(offset int) error {
		if done || offset != at {
			return nil
		}
		done = true
		return f()
	}
}

// historyRun drafts one session with a filtered job for each history.
func historyRun(t *testing.T, histories ...*servedHistory) (Server, *countingRunner, market.Session) {
	t.Helper()
	ctx := t.Context()
	runner := &countingRunner{result: []byte("draft")}
	queries := []string{"QBIM", "QBIM rapport"}[:len(histories)]
	s, _, j := draftSession(t, runner, nil, func(p *Profile) {
		p.Queries, p.AllowHistory = queries, true
	})
	tools := s.Tools.(stubTools)
	approvals := map[string]discovery.Approval{}
	var jobs []Job
	byID := map[string]int{}
	for i, q := range queries {
		a := discovery.Approval{Instrument: 2592, Company: "qbim", Lang: "sv", Query: q}
		approvals[domain.CaseHash(a)] = a
		id := fmt.Sprintf("00000000-0000-0000-0000-%012d", i+1)
		jobs = append(jobs, Job{ID: id, State: "filtered"})
		byID[id] = i
	}
	tools["list_discovery"] = func(args) (any, error) { return approvals, nil }
	tools["get_history"] = func(a args) (any, error) {
		id, _ := a["id"].(string)
		i, ok := byID[id]
		if !ok {
			return nil, errors.New("unknown job")
		}
		h := histories[i]
		n, _ := a["offset"].(float64)
		offset := int(n)
		h.offsets = append(h.offsets, offset)
		// Core answers 400.
		if offset < 0 || offset > 1000 {
			return nil, errors.New("Bad Request")
		}
		if h.before != nil {
			if err := h.before(offset); err != nil {
				return nil, err
			}
		}
		company := "qbim"
		if h.company != nil {
			company = h.company(offset)
		}
		from := min(offset, len(h.docs))
		page := h.docs[from:min(from+10, len(h.docs))]
		if h.empty != nil && h.empty(offset) {
			page = []args{}
		}
		return args{"job": id, "company": company, "instrument": 2592, "query": queries[i],
			"total": len(h.docs), "documents": page}, nil
	}

	saved, err := s.Queue.Get(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	x := decode[progress](t, saved.Progress)
	x.Jobs = jobs
	if _, err = s.Queue.DB.Exec(ctx, "UPDATE research_sessions SET progress=$2 WHERE id=$1", j.ID, x); err != nil {
		t.Fatal(err)
	}
	return s, runner, runHistory(t, s, j.ID)
}

// runHistory works until nothing is due. A reader may take one step for each page.
func runHistory(t *testing.T, s Server, id string) market.Session {
	t.Helper()
	for range 300 {
		err := s.Next(t.Context())
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	j, err := s.Queue.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// retryHistory skips the wait before the next attempt.
func retryHistory(t *testing.T, s Server, id string) market.Session {
	t.Helper()
	if _, err := s.Queue.DB.Exec(t.Context(), "UPDATE research_sessions SET due=now()"); err != nil {
		t.Fatal(err)
	}
	return runHistory(t, s, id)
}

// awaitingRetry checks an attempt that failed without a draft or a gap.
func awaitingRetry(t *testing.T, runner *countingRunner, j market.Session) {
	t.Helper()
	if j.State != "waiting" || j.Reason != "retry" || runner.calls != 0 || j.Launched {
		t.Fatalf("state %q, reason %q, %d runner calls, launched %t, want a retry without a launch",
			j.State, j.Reason, runner.calls, j.Launched)
	}
	if gaps := Describe(j).Gaps; slices.Contains(gaps, historyGap) {
		t.Errorf("gaps = %v, want no %s", gaps, historyGap)
	}
}

// drafted checks one launch with exactly the documents want and no history gap.
func drafted(t *testing.T, runner *countingRunner, j market.Session, want []string) {
	t.Helper()
	if j.State != "succeeded" {
		t.Fatalf("state %q, reason %q", j.State, j.Reason)
	}
	ids, gaps := inputDocs(t, runner)
	if want = slices.Sorted(slices.Values(want)); !slices.Equal(ids, want) {
		t.Errorf("input has %d documents %v, want %d %v", len(ids), ids, len(want), want)
	}
	if slices.Contains(gaps, historyGap) || slices.Contains(Describe(j).Gaps, historyGap) {
		t.Errorf("gaps = %v, input gaps = %v, want no %s", Describe(j).Gaps, gaps, historyGap)
	}
}

func inputDocs(t *testing.T, runner *countingRunner) (ids, gaps []string) {
	t.Helper()
	if runner.calls != 1 {
		t.Fatalf("%d runner calls, want 1", runner.calls)
	}
	_, in := readInput(t, runner.input)
	for _, d := range in.History {
		ids = append(ids, d.RawID)
	}
	slices.Sort(ids)
	return ids, in.Gaps
}

// published returns the session's evidence and manifest artifacts.
func published(t *testing.T, s Server, id string) (evidence, manifest []byte) {
	t.Helper()
	files, err := s.Queue.Artifacts(t.Context(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := s.Store.Open(t.Context(), researchstore.Key(id, f.Kind, f.Digest))
		if err != nil {
			t.Fatal(err)
		}
		switch f.Kind {
		case "evidence":
			evidence = append(evidence, b...)
		case "manifest":
			manifest = b
		}
	}
	return evidence, manifest
}

const (
	firstHistory  = "history-00000000-0000-0000-0000-000000000001"
	secondHistory = "history-00000000-0000-0000-0000-000000000002"
)

func TestDraftReadsAllHistory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		docs    int
		offsets []int
	}{
		{"three pages", 23, []int{0, 10, 20}},
		{"one full page", 10, []int{0}},
		{"one more than a page", 11, []int{0, 10}},
		{"two full pages", 20, []int{0, 10}},
		{"no documents", 0, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &servedHistory{docs: releaseDocs("a", tc.docs)}
			_, runner, j := historyRun(t, h)
			drafted(t, runner, j, docIDs(h.docs))
			if !slices.Equal(h.offsets, tc.offsets) {
				t.Errorf("read offsets %v, want %v", h.offsets, tc.offsets)
			}
		})
	}
}

// Each page is saved under its own key, and every document is a source.
func TestDraftSavesHistoryPages(t *testing.T) {
	first := &servedHistory{docs: releaseDocs("a", 23)}
	second := &servedHistory{docs: releaseDocs("b", 11)}
	s, runner, j := historyRun(t, first, second)
	want := slices.Concat(docIDs(first.docs), docIDs(second.docs))
	drafted(t, runner, j, want)
	if !slices.Equal(first.offsets, []int{0, 10, 20}) || !slices.Equal(second.offsets, []int{0, 10}) {
		t.Errorf("read offsets %v and %v", first.offsets, second.offsets)
	}

	evidence, manifest := published(t, s, j.ID)
	for _, key := range []string{firstHistory, firstHistory + "-10", firstHistory + "-20", secondHistory, secondHistory + "-10"} {
		if !bytes.Contains(evidence, []byte(`"`+key+`":`)) {
			t.Errorf("evidence lacks %s", key)
		}
	}
	for _, id := range want {
		if !bytes.Contains(manifest, []byte(`"`+id+`"`)) {
			t.Errorf("manifest sources lack %s", id)
		}
	}
}

// Jobs share documents, so only a repeat within one job is inconsistent.
func TestDraftSharedHistoryDocument(t *testing.T) {
	first := &servedHistory{docs: releaseDocs("a", 23)}
	second := &servedHistory{docs: releaseDocs("a", 11)}
	_, runner, j := historyRun(t, first, second)
	drafted(t, runner, j, docIDs(first.docs))
}

// Core refuses an offset over 1000, so 1010 documents are the most to read.
func TestDraftHistoryLimit(t *testing.T) {
	var want []int
	for offset := 0; offset <= 1000; offset += 10 {
		want = append(want, offset)
	}
	for _, tc := range []struct {
		name    string
		docs    int
		missing bool
	}{
		{"all readable", 1010, false},
		{"one too many", 1011, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &servedHistory{docs: releaseDocs("a", tc.docs)}
			_, runner, j := historyRun(t, h)
			if !slices.Equal(h.offsets, want) {
				t.Errorf("%d reads, last %v, want offsets 0 to 1000", len(h.offsets), h.offsets[max(0, len(h.offsets)-3):])
			}
			if got := slices.Contains(Describe(j).Gaps, historyGap); runner.calls != 1 || got != tc.missing {
				t.Errorf("state %q, reason %q, %d runner calls, gaps with %s: %t, want %t",
					j.State, j.Reason, runner.calls, historyGap, got, tc.missing)
			}
		})
	}
}

// Documents change between two page reads, so the attempt is retried.
func TestDraftRetriesInconsistentHistory(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(h *servedHistory)
	}{
		{"document removed after page one", func(h *servedHistory) {
			h.before = once(10, func() error {
				h.docs = slices.Delete(h.docs, 2, 3)
				return nil
			})
		}},
		{"document added after page one", func(h *servedHistory) {
			h.before = once(10, func() error {
				h.docs = slices.Insert(h.docs, 0, releaseDocs("new", 1)...)
				return nil
			})
		}},
		{"only the total differs", func(h *servedHistory) {
			h.before = once(10, func() error {
				h.docs = append(h.docs, releaseDocs("old", 1)...)
				return nil
			})
		}},
		{"only a document repeats", func(h *servedHistory) {
			h.before = once(10, func() error {
				h.docs = slices.Insert(h.docs[:len(h.docs)-1], 0, releaseDocs("new", 1)...)
				return nil
			})
		}},
		{"empty page before total", func(h *servedHistory) {
			first := true
			h.empty = func(offset int) bool {
				empty := first && offset == 10
				first = first && !empty
				return empty
			}
		}},
		{"empty first page", func(h *servedHistory) {
			first := true
			h.empty = func(int) bool {
				empty := first
				first = false
				return empty
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &servedHistory{docs: releaseDocs("a", 23)}
			tc.set(h)
			s, runner, j := historyRun(t, h)
			awaitingRetry(t, runner, j)

			h.offsets = nil
			j = retryHistory(t, s, j.ID)
			drafted(t, runner, j, docIDs(h.docs))
			if want := []int{0, 10, 20}; !slices.Equal(h.offsets, want) {
				t.Errorf("second attempt read offsets %v, want %v", h.offsets, want)
			}
		})
	}
}

// A read that stays inconsistent ends like any dependency that stays down.
func TestDraftBlocksOnInconsistentHistory(t *testing.T) {
	h := &servedHistory{docs: releaseDocs("a", 23), empty: func(offset int) bool { return offset == 10 }}
	s, runner, j := historyRun(t, h)
	awaitingRetry(t, runner, j)
	for range 3 {
		j = retryHistory(t, s, j.ID)
	}
	if j.State != "blocked" || j.Reason != "dependency_unavailable" || runner.calls != 0 {
		t.Errorf("state %q, reason %q, %d runner calls, want blocked dependency_unavailable", j.State, j.Reason, runner.calls)
	}
}

// The session shows only a retry, so the log has to name the cause.
func TestFailedStepLogged(t *testing.T) {
	const secret, key = "document-text-marker", "request-key-marker"
	const cause = "total changed from 23 to 24"
	for name, attempts := range map[string]int{"one attempt": 1, "until blocked": 4} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
			docs := releaseDocs("a", 23)
			for i := range docs {
				docs[i]["title"] = secret
				docs[i]["evidence"].(args)["quotes"] = []string{secret}
			}
			h := &servedHistory{docs: docs}
			failed := 0
			h.before = func(offset int) error {
				if offset == 0 {
					h.docs = docs
				}
				if offset == 10 && failed < attempts {
					failed++
					h.docs = append(slices.Clone(docs), document("late", "2020-01-01", secret, []string{secret}))
				}
				return nil
			}

			s, runner, j := historyRun(t, h)
			if _, err := s.Queue.DB.Exec(t.Context(), `UPDATE research_sessions SET request_key=$2,request=jsonb_set(request,'{idempotencyKey}',to_jsonb($2::text)) WHERE id=$1`, j.ID, key); err != nil {
				t.Fatal(err)
			}
			for n := 1; n <= attempts; n++ {
				if n == 4 {
					if j.State != "blocked" || j.Reason != "dependency_unavailable" {
						t.Errorf("state %q, reason %q after four failures", j.State, j.Reason)
					}
				} else {
					awaitingRetry(t, runner, j)
				}
				if strings.Contains(string(j.Progress), cause) || strings.Contains(j.Reason, cause) {
					t.Error("the session shows the cause")
				}
				if n < attempts {
					j = retryHistory(t, s, j.ID)
				}
			}
			if attempts == 1 {
				if j = retryHistory(t, s, j.ID); j.State != "succeeded" {
					t.Errorf("state %q, reason %q after the retry", j.State, j.Reason)
				}
			}

			errs := 0
			for line := range strings.Lines(logs.String()) {
				var r struct{ Level, Session, Phase, Err string }
				if err := json.Unmarshal([]byte(line), &r); err != nil {
					t.Fatalf("%v in %s", err, line)
				}
				if r.Level != "ERROR" {
					continue
				}
				errs++
				if r.Session != j.ID || r.Phase != "draft" || !strings.Contains(r.Err, cause) {
					t.Errorf("logged %s, want session %s, phase draft and %q", line, j.ID, cause)
				}
			}
			if errs != attempts {
				t.Errorf("%d errors logged for %d failed steps:\n%s", errs, attempts, logs)
			}
			for _, private := range []string{secret, key} {
				if strings.Contains(logs.String(), private) {
					t.Errorf("the log holds %q:\n%s", private, logs)
				}
			}
		})
	}
}

// A new attempt reads every page again, so nothing removed since then survives.
func TestDraftRereadsHistory(t *testing.T) {
	down := func() error { return errors.New("Core request failed") }
	// shrink keeps the first n documents and returns the IDs of the rest.
	shrink := func(h *servedHistory, n int) []string {
		gone := docIDs(h.docs[n:])
		h.docs = h.docs[:n]
		return gone
	}
	check := func(t *testing.T, s Server, j market.Session, gone, keys []string) {
		t.Helper()
		evidence, manifest := published(t, s, j.ID)
		for _, id := range gone {
			quoted := []byte(`"` + id + `"`)
			if bytes.Contains(evidence, quoted) || bytes.Contains(manifest, quoted) {
				t.Errorf("removed document %s is still in the evidence or the sources", id)
				break
			}
		}
		for _, key := range keys {
			if bytes.Contains(evidence, []byte(`"`+key+`":`)) {
				t.Errorf("evidence still has %s from the failed attempt", key)
			}
		}
	}

	t.Run("document blocked between attempts", func(t *testing.T) {
		h := &servedHistory{docs: releaseDocs("a", 23), before: once(20, down)}
		s, runner, j := historyRun(t, h)
		awaitingRetry(t, runner, j)

		gone := []string{h.docs[3]["rawId"].(string)}
		h.docs = slices.Delete(h.docs, 3, 4)
		h.offsets = nil
		j = retryHistory(t, s, j.ID)
		drafted(t, runner, j, docIDs(h.docs))
		if want := []int{0, 10, 20}; !slices.Equal(h.offsets, want) {
			t.Errorf("second attempt read offsets %v, want %v", h.offsets, want)
		}
		check(t, s, j, gone, nil)
	})

	t.Run("fewer pages after a failed read", func(t *testing.T) {
		h := &servedHistory{docs: releaseDocs("a", 23), before: once(20, down)}
		s, runner, j := historyRun(t, h)
		awaitingRetry(t, runner, j)

		gone := shrink(h, 7)
		h.offsets = nil
		j = retryHistory(t, s, j.ID)
		drafted(t, runner, j, docIDs(h.docs))
		if want := []int{0}; !slices.Equal(h.offsets, want) {
			t.Errorf("second attempt read offsets %v, want %v", h.offsets, want)
		}
		check(t, s, j, gone, []string{firstHistory + "-10", firstHistory + "-20"})
	})

	t.Run("fewer pages after an inconsistent last page", func(t *testing.T) {
		h := &servedHistory{docs: releaseDocs("a", 23)}
		h.before = once(20, func() error {
			h.docs = append(h.docs, releaseDocs("old", 1)...)
			return nil
		})
		s, runner, j := historyRun(t, h)
		awaitingRetry(t, runner, j)

		gone := shrink(h, 7)
		j = retryHistory(t, s, j.ID)
		drafted(t, runner, j, docIDs(h.docs))
		check(t, s, j, gone, []string{firstHistory + "-10", firstHistory + "-20"})
	})

	t.Run("job read in full before another failed", func(t *testing.T) {
		first := &servedHistory{docs: releaseDocs("a", 23)}
		second := &servedHistory{docs: releaseDocs("b", 11), before: once(0, down)}
		s, runner, j := historyRun(t, first, second)
		awaitingRetry(t, runner, j)

		gone := shrink(first, 7)
		first.offsets = nil
		j = retryHistory(t, s, j.ID)
		drafted(t, runner, j, slices.Concat(docIDs(first.docs), docIDs(second.docs)))
		if want := []int{0}; !slices.Equal(first.offsets, want) {
			t.Errorf("second attempt read offsets %v of the first job, want %v", first.offsets, want)
		}
		check(t, s, j, gone, []string{firstHistory + "-10", firstHistory + "-20"})
	})
}

// The lost document would be the only one saying that Olle Lind is a person, so
// another document's quote would reach the model.
func TestDraftKeepsGuarantorPrivate(t *testing.T) {
	h := &servedHistory{docs: releaseDocs("a", 23)}
	h.docs[0]["evidence"] = args{"kind": "announcement", "quotes": []string{"Olle Lind tecknar aktier för två miljoner"}, "relations": []args{}}
	h.docs[10]["evidence"] = args{"kind": "announcement", "quotes": []string{"QBIM reports"},
		"relations": []args{relation("Olle Lind", "guarantees_issue", "Olle Lind är garant")}}
	// The guarantor's document moves up to page one, which is already read.
	h.before = once(10, func() error {
		h.docs = slices.Delete(h.docs, 2, 3)
		return nil
	})

	s, runner, j := historyRun(t, h)
	if runner.calls != 0 {
		t.Fatalf("launched after documents changed, input names the guarantor: %t", hasWord(runner.input, "lind"))
	}
	awaitingRetry(t, runner, j)
	j = retryHistory(t, s, j.ID)
	drafted(t, runner, j, docIDs(h.docs))
	if hasWord(runner.input, "lind") {
		t.Error("input names the private guarantor")
	}
}

func TestDraftChecksEveryHistoryPage(t *testing.T) {
	h := &servedHistory{docs: releaseDocs("a", 23), company: func(offset int) string {
		if offset > 0 {
			return "other"
		}
		return "qbim"
	}}
	_, runner, j := historyRun(t, h)
	if runner.calls != 0 || !strings.HasPrefix(j.Reason, "retry") {
		t.Errorf("state %q, reason %q, %d runner calls, offsets %v, want no draft from another company's page",
			j.State, j.Reason, runner.calls, h.offsets)
	}
}
