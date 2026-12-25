package casework

import (
	"cmp"
	"slices"
	"strings"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

// English/Swedish pairs are controlled search vocabulary. Analyst text stays local.
type topic struct{ section, key, ask, types, en, sv, owner string }

var topics = []topic{
	{"cover", "issuer", "Which issuer and reporting currency?", "", "issuer shares", "emittent aktier", "step3"},
	{"contents", "presentation", "Reconcile the headline figures and dates", "", "", "", "step4"},
	{"ownership", "ownership", "Which capital and voting shares changed?", "owns", "ownership voting", "ägare röster", ""},
	{"ownership", "leadership", "Who served when?", "board_member_of employed_by founded holds_office", "management board", "ledning styrelse", ""},
	{"ownership", "insiders", "Check incentives, top ten owners, insider trades over 12 months and short positions", "", "insider incentives short", "insyn incitament blankning", "step3"},
	{"business_model", "contracts", "Which customers, suppliers and partners are documented?", "supplies partners_with certified_adviser_for issuing_agent_for", "customer contract supplier supply agreement", "kund avtal leverantör", ""},
	{"business_model", "transactions", "What was announced, agreed or completed?", "acquires invests_in subsidiary_of", "acquisition subsidiary", "förvärv dotterbolag", ""},
	{"business_model", "economics", "What is recurring, concentrated or capital intensive?", "", "recurring segment margin revenue", "återkommande segment marginal omsättning", "step3"},
	{"market", "competitors", "Which competitors are named?", "competes_with", "competitors competition", "konkurrenter konkurrens", ""},
	{"market", "size", "Cross-check market size, geography, cycle and barriers independently", "", "market growth barriers", "marknad tillväxt inträdeshinder", "step3"},
	{"financials", "drivers", "Compare KPI definitions, guidance and consensus", "", "guidance consensus cash flow", "prognos konsensus kassaflöde", "step3"},
	{"valuation", "inputs", "Source peer, pricing power, risk and capital structure inputs", "", "debt pricing risk", "skuld pris risk", "step3"},
	{"valuation", "model", "Reconcile multiples, DCF and implied expectations", "", "", "", "step4"},
	{"recommendation", "risks", "Which risks have documented events?", "sues fines", "lawsuit fine risk", "stämning böter risk", ""},
	{"recommendation", "triggers", "Verify release dates and catalysts", "", "release outlook", "rapport utsikter", "step3"},
	{"recommendation", "review", "Independent challenge, scenarios, decision and disclosures", "", "", "", "step4"},
}

func Questions(r domain.CaseRequest) []domain.CaseQuestion {
	var out []domain.CaseQuestion
	add := func(key, section, claim, side, owner, period, types, en, sv string, priority int) {
		q := domain.CaseQuestion{Key: key, Section: section, Claim: claim, NextQuestion: claim, Driver: r.Driver, Side: side, Owner: owner, Period: period, Types: strings.Fields(types), Priority: priority, Status: "open", Gap: "no_hits"}
		for _, l := range r.Languages {
			if l == "sv" {
				q.Terms = append(q.Terms, strings.Fields(sv)...)
			} else {
				q.Terms = append(q.Terms, strings.Fields(en)...)
			}
		}
		if owner != "" && len(q.Terms) == 0 {
			q.Status = "deferred"
			q.Gap = "later_analysis"
		}
		out = append(out, q)
	}
	for _, t := range topics {
		add(t.key, t.section, t.ask, "neutral", t.owner, "", t.types, t.en, t.sv, 4)
	}
	seen := map[string]bool{}
	for _, c := range append([]string{r.Debate}, r.Claims...) {
		k := domain.CaseHash(strings.ToLower(strings.Join(strings.Fields(c), " ")))[:16]
		if seen[k] {
			continue
		}
		seen[k] = true
		add(k+"-support", "investment", c, "support", "", "", "", c+" "+r.Driver, "", 3)
		add(k+"-challenge", "investment", c, "challenge", "", "", "", r.Countercase+" "+r.Falsifier, "", 2)
		// Analyst questions are searched verbatim locally regardless of template language.
		out[len(out)-2].Terms = strings.Fields(c + " " + r.Driver)
		out[len(out)-1].Terms = strings.Fields(r.Countercase + " " + r.Falsifier)
	}
	if len(r.Periods) < 11 {
		add("calendar", "financials", "Verify fiscal calendar, three annual and eight quarterly periods", "neutral", "step3", "", "", "annual quarterly", "årsredovisning delårsrapport", 3)
	}
	for _, p := range r.Periods {
		add(p.Kind+p.End, "financials", p.Label, "neutral", "step3", p.End, "", "annual quarterly", "årsredovisning delårsrapport", 3)
	}
	for _, v := range r.Thresholds {
		key := domain.CaseHash(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		add(key, "recommendation", v.Test, v.Kind, "step4", v.Date, "", "", "", 4)
	}
	sortQuestions(out)
	return out
}
func sortQuestions(q []domain.CaseQuestion) {
	const order = "cover contents investment ownership business_model market financials valuation recommendation"
	slices.SortFunc(q, func(a, b domain.CaseQuestion) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(strings.Index(order, a.Section), strings.Index(order, b.Section)), cmp.Compare(a.Key, b.Key))
	})
}
