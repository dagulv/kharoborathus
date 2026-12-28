package researchserver

import (
	"fmt"
	"slices"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

const listQuery = "https://mfn.se/beq/a/qbim"

// releaseIntake is n archived releases. Every other one also has a public post.
func releaseIntake(prefix string, n int) []args {
	items := make([]args, n)
	for i := range items {
		items[i] = args{"url": fmt.Sprintf("%s/%s-%02d", listQuery, prefix, i), "status": "enqueued",
			"rawId": fmt.Sprintf("%s-raw-%02d", prefix, i), "rawStatus": "rejected", "archived": true}
		if i%2 == 0 {
			items[i]["publicPostId"] = fmt.Sprintf("%s-post-%02d", prefix, i)
		}
	}
	return items
}

// releaseWork reads the jobs "job0", "job1" and so on, one for each query.
func releaseWork(t *testing.T, fetched *[]string, queries ...string) (*work, stubTools) {
	t.Helper()
	tools := stubTools{
		"get_entity": func(args) (any, error) {
			return domain.PublicEntity{VerifiedIssuers: []domain.RegistryIssuer{{Instrument: 1, Ticker: "T", ISIN: "SE0000000001"}}}, nil
		},
		"search_posts":  func(args) (any, error) { return []args{}, nil },
		"search_events": func(args) (any, error) { return []args{}, nil },
	}
	for _, op := range []string{"get_trace", "get_raw_post", "get_post"} {
		tools[op] = func(a args) (any, error) {
			*fetched = append(*fetched, fmt.Sprint(op, " ", a["id"]))
			return args{}, nil
		}
	}
	w := seriesWork(t, tools)
	w.r.Cutoff = ""
	w.p.Queries = queries
	for i := range queries {
		w.x.Jobs = append(w.x.Jobs, Job{ID: fmt.Sprintf("job%d", i), State: "filtered"})
	}
	return w, tools
}

// perRelease is what the snapshot fetches for one job's intake.
func perRelease(items []args) (calls []string) {
	for _, it := range items {
		calls = append(calls, fmt.Sprint("get_trace ", it["rawId"]), fmt.Sprint("get_raw_post ", it["rawId"]))
		if id, ok := it["publicPostId"]; ok {
			calls = append(calls, fmt.Sprint("get_post ", id))
		}
	}
	slices.Sort(calls)
	return calls
}

func TestReleaseListSnapshot(t *testing.T) {
	list := releaseIntake("list", 44)
	// A release that never reached the archive is skipped too.
	list[1]["archived"] = false
	ordinary := releaseIntake("news", 3)
	// Found by both jobs, so the ordinary job's rules still fetch it.
	shared := append(slices.Clone(ordinary), list[0])

	for _, tc := range []struct {
		name    string
		queries []string
		intake  [][]args
		want    []string
	}{
		{"release list", []string{listQuery}, [][]args{list}, nil},
		{"ordinary job", []string{"QBIM"}, [][]args{ordinary}, perRelease(ordinary)},
		{"list before ordinary", []string{listQuery, "QBIM"}, [][]args{list, shared}, perRelease(shared)},
		{"ordinary before list", []string{"QBIM", listQuery}, [][]args{ordinary, list}, perRelease(ordinary)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fetched []string
			w, _ := releaseWork(t, &fetched, tc.queries...)
			w.j.Phase = "snapshot"
			for i, items := range tc.intake {
				w.x.Evidence[fmt.Sprintf("job-job%d", i)] = encode(t, args{"intake": items})
			}
			if err := w.snapshot(); err != nil {
				t.Fatal(err)
			}
			slices.Sort(fetched)
			if !slices.Equal(fetched, tc.want) {
				t.Errorf("%d calls %v, want %d %v", len(fetched), fetched, len(tc.want), tc.want)
			}
			if len(w.x.Gaps) != 0 || w.j.Phase != "series" {
				t.Errorf("phase %q, gaps %v", w.j.Phase, w.x.Gaps)
			}
		})
	}
}

func TestReleaseListGaps(t *testing.T) {
	missing := releaseIntake("list", 44)
	missing[3]["archived"], missing[3]["publicPostId"] = false, ""

	for _, tc := range []struct {
		name, query, state string
		results, kept      int
		intake             []args
		want               []string
	}{
		{"one release too many", listQuery, "filtered", 61, 60, releaseIntake("list", 60), []string{"releases_truncated_job0"}},
		{"exactly the limit", listQuery, "filtered", 60, 60, releaseIntake("list", 60), nil},
		{"short list", listQuery, "filtered", 44, 44, releaseIntake("list", 44), nil},
		// The relevance filter dropping results is not truncation.
		{"ordinary search", "QBIM", "filtered", 10, 3, releaseIntake("news", 3), nil},
		{"rejected list", listQuery, "rejected", 0, 0, nil, []string{"rejected_job0"}},
		{"release not archived", listQuery, "filtered", 44, 44, missing, []string{"missing_job0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fetched []string
			w, tools := releaseWork(t, &fetched, tc.query)
			w.j.Phase = "intake"
			tools["get_discovery"] = func(args) (any, error) {
				job := args{"company": "t", "instrument": 1, "query": tc.query, "state": tc.state, "intake": tc.intake}
				if tc.state == "filtered" {
					results, kept := []args{}, []int{}
					for i := range tc.results {
						results = append(results, args{"url": fmt.Sprintf("%s/r-%02d", listQuery, i), "title": "Release"})
					}
					for i := range tc.kept {
						kept = append(kept, i)
					}
					job["results"], job["keptIndexes"] = results, kept
				}
				return job, nil
			}
			if err := w.intake(); err != nil {
				t.Fatal(err)
			}
			if w.j.Phase != "relations" {
				t.Fatalf("phase %q after intake", w.j.Phase)
			}
			if err := w.snapshot(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(w.x.Gaps, tc.want) {
				t.Errorf("gaps = %v, want %v", w.x.Gaps, tc.want)
			}
		})
	}
}
