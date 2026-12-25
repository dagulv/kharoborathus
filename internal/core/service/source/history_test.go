package source

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
)

type historyModel struct {
	port.LLM
	calls int
	kind  string
}

func (m *historyModel) Unmarshal(_ context.Context, _ *slog.Logger, _ port.Request, out any) error {
	m.calls++
	*out.(*historicalEvidence) = historicalEvidence{Kind: m.kind, Quotes: []string{strings.Split(article, ".")[0], "unsupported claim that is absent"}, Relations: []historicalRelation{
		{"Volvo Cars", "acquires", "Northvolt", strings.Split(article, ".")[0]},
		{"Volvo Cars", "owns", "Imaginary", strings.Split(article, ".")[0]},
	}}
	return nil
}

func TestHistoricalCompanyIntake(t *testing.T) {
	for _, tc := range []struct {
		name, kind        string
		parent            bool
		days, calls, docs int
	}{
		{"stale news", "announcement", true, 8, 0, 0},
		{"recent", "announcement", false, 6, 0, 0},
		{"irrelevant", "other", false, 9, 1, 0},
		{"filing", "report", false, 45, 1, 1},
		{"disclosure", "announcement", false, 120, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := discoveredSetup(t)
			ctx := t.Context()
			m := &historyModel{kind: tc.kind}
			f.d.Service.HistoryLLM = m
			srv := pageServer(t)
			url := srv.URL + "/a"
			f.ex.postedAt = time.Now().AddDate(0, 0, -tc.days)
			ds := discovery.NewStore(f.db)
			id, err := ds.QueueResearch(ctx, discovery.Approval{Company: "volvo_cars", Instrument: 1, Lang: "sv", Query: "Volvo Cars"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.parent {
				f.queue(t, url)
			} else {
				if err := ds.SaveResults(ctx, id, []discovery.SearchResult{{URL: url}}); err != nil {
					t.Fatal(err)
				}
				if _, err := ds.SaveKept(ctx, discovery.SearchItem{ID: id}, []int{0}, []string{url}); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := f.next(ctx, slog.Default()); !ok || err != nil {
				t.Fatal(ok, err)
			}
			if m.calls != tc.calls || f.count(t, "select count(*) from research_documents") != tc.docs {
				t.Fatalf("calls=%d docs=%d", m.calls, f.count(t, "select count(*) from research_documents"))
			}
			status := domain.StatusRejected
			if tc.days < 7 {
				status = domain.StatusAccepted
			}
			if f.count(t, "select count(*) from raw_posts where url=$1 and status=$2", url, status) != 1 {
				t.Fatal("unexpected news status")
			}
			if tc.docs == 0 {
				return
			}
			raw, err := ds.History(ctx, id)
			if err != nil || !strings.Contains(string(raw), "acquires") || strings.Contains(string(raw), "Imaginary") || strings.Contains(string(raw), "unsupported claim") {
				t.Fatal(string(raw), err)
			}
			if f.count(t, "select count(*) from posts where url=$1", url) != 0 || f.count(t, "select count(*) from edges") != 0 {
				t.Fatal("published research")
			}
			for _, instrument := range []int64{1, 2} {
				shared, err := ds.QueueResearch(ctx, discovery.Approval{Company: "volvo_cars", Instrument: instrument, Lang: "sv", Query: "Volvo Cars report"})
				if err != nil {
					t.Fatal(err)
				}
				if err := ds.SaveResults(ctx, shared, []discovery.SearchResult{{URL: url}}); err != nil {
					t.Fatal(err)
				}
				if _, err := ds.SaveKept(ctx, discovery.SearchItem{ID: shared}, []int{0}, []string{url}); err != nil {
					t.Fatal(err)
				}
				if got, err := ds.History(ctx, shared); err != nil || strings.Contains(string(got), "acquires") != (instrument == 1) {
					t.Fatal("shared URL scope", string(got), err)
				}
			}
			if tc.kind == "report" {
				_, err = f.db.Exec(ctx, "update raw_posts set revision=revision+1 where url=$1", url)
			} else {
				_, err = f.db.Exec(ctx, `INSERT INTO sources(domain_id,adapter,url,enabled) SELECT domain_id,'rss',url,false FROM research_documents`)
			}
			if err != nil {
				t.Fatal(err)
			}
			if raw, err = ds.History(ctx, id); err != nil || strings.Contains(string(raw), "acquires") {
				t.Fatal("stale or blocked evidence", string(raw), err)
			}
		})
	}
}

func TestHistoricalRoles(t *testing.T) {
	const text = "Qbim announced its quarterly results. Certified Adviser: Bergs Securities AB"
	e := historicalEvidence{Kind: "report", Quotes: []string{text}, Relations: []historicalRelation{
		{"Qbim", "partners_with", "Bergs Securities AB", "Certified Adviser: Bergs Securities AB"},
		{"Qbim", "owns", "Other AB", "Other AB is not mentioned in this article."},
	}}
	if !e.validate("qbim", "", text) || len(e.Relations) != 1 || e.Relations[0].Type != "certified_adviser_for" || e.Relations[0].From != "Bergs Securities AB" {
		t.Fatal(e)
	}
	if e.validate("qbi", "", text) {
		t.Fatal("partial issuer match")
	}
	r := historicalRelation{From: "SpectrumOne", To: "Qbim", Type: "invests_in", Quote: "SpectrumOne har lämnat ett garantiåtagande."}
	if r.supportedRole(r.From) {
		t.Fatal("guarantee treated as investment")
	}
}
