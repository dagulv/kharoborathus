package researchserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode"

	profile "github.com/dagulv/kharoborathus/agents/research"
	"golang.org/x/text/unicode/norm"
)

func encode(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decode[T any](t *testing.T, b []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("err decode %.300s: %v", b, err)
	}
	return v
}

func hasWord(b []byte, word string) bool {
	return slices.Contains(strings.FieldsFunc(strings.ToLower(string(b)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), word)
}

func fold(b []byte) []byte {
	s := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFD.String(string(b)))
	return []byte(strings.NewReplacer("æ", "a", "ø", "o").Replace(strings.ToLower(s)))
}

func inputWork(t *testing.T) *work {
	w := seriesWork(t, nil)
	w.p = Profile{Company: "qbim", Ticker: "QBIM", ISIN: "SE0025667009", Instrument: 2592}
	return w
}

// withPrivate sets the field as an operator does, and saves and reloads the
// profile as a session does.
func withPrivate(t *testing.T, p Profile, names ...string) Profile {
	t.Helper()
	if err := json.Unmarshal(encode(t, args{"private": names}), &p); err != nil {
		t.Fatal(err)
	}
	return decode[Profile](t, encode(t, p))
}

const testbergQuote = "Ett antal av Bolagets befintliga aktieägare, däribland SpectrumOne AB, Vidar Testberg via bolag, samt styrelseledamöter och VD i Bolaget har åtagit sig att teckna aktier motsvarande cirka 39,8 procent av Företrädesemissionen."

func relation(from, typ, quote string) args {
	return args{"from": from, "type": typ, "to": "QBIM", "quote": quote}
}

func role(from, typ, quote string, published bool) args {
	r := relation(from, typ, quote)
	r["issuerPublished"] = published
	return r
}

func document(id, published, title string, quotes []string, relations ...args) args {
	d := args{
		"rawId": id, "revision": 1, "url": "https://example.com/" + id, "title": title,
		"published": nil, "recorded": "2026-12-25T08:00:00+00:00", "digest": "digest-" + id,
		"evidence": args{"kind": "announcement", "quotes": quotes, "relations": relations},
	}
	if published != "" {
		d["published"] = published + "T08:00:00+00:00"
	}
	return d
}

type modelDoc struct {
	RawID, URL, Title string
	Evidence          struct {
		Quotes    []string
		Relations []struct{ From, Type, To string }
	}
}

func TestModelHistory(t *testing.T) {
	report := document("report", "2026-10-02", "QBIM delårsrapport",
		[]string{
			"Niklas Forsberg tillträdde som VD i april",
			"Eva Ek lämnar QBIM efter sommaren",
			"EK tackar för förtroendet",
			"QBIM startar ett projekt i Malmö",
			"Anders Test garanterar två miljoner",
			"Bergs Securities AB garanterar fem miljoner",
			"Karin Bankman tecknar aktier i QBIM",
			"Olle Lind föreslås som ledamot",
			"Goran Aberg önskar QBIM lycka till",
			"Bo Renkjarsoback hälsar QBIM välkommen",
			"Maria Holm ser fram emot uppdraget",
			"Per Dahl lämnar styrelsen",
			"Sven Rask avböjer omval",
		},
		role("Niklas Forsberg", "employed_by", "Niklas Forsberg, VD, QBIM", true),
		role("Niklas Forsberg", "board_member_of", "Niklas Forsberg valdes till ledamot", false),
		relation("Niklas Forsberg", "owns", "Niklas Forsberg äger 12 procent"),
		relation("Olle Lind", "board_member_of", "Olle Lind, ledamot, QBIM"),
		role("Göran Åberg", "board_member_of", "Göran Åberg, ledamot, QBIM", false),
		role("Bo Rénkjærsøbäck", "board_member_of", "Bo Rénkjærsøbäck, ledamot, QBIM", false),
		relation("Anders Test", "guarantees_issue", "Anders Test är garant"),
		relation("Bergs Securities AB", "guarantees_issue", "Bergs Securities AB är garant"),
		relation("Nordgarant A/S", "guarantees_issue", "Nordgarant A/S är garant"),
		relation("Karin Bankman", "invests_in", "Karin Bankman investerar i QBIM"),
		relation("United Spaces", "partners_with", "QBIM samarbetar med United Spaces, säger Ek"),
		relation("Science Park", "partners_with", "QBIM samarbetar med Science Park"),
	)
	headline := document("headline", "2026-09-15", "Eva Ek ny VD för QBIM", []string{"QBIM byter VD under hösten"},
		role("Eva Ek", "employed_by", "Eva Ek, VD, QBIM", false))
	headline["url"] = "https://example.com/eva-ek-ny-vd"
	// Equal to headline once both titles are cleared, but not a copy.
	second := document("second", "2026-09-15", "Eva Ek lämnar QBIM", []string{"Bolaget söker en ersättare"})
	slug := document("slug", "2026-08-20", "QBIM byter ordförande", []string{"QBIM söker ny ordförande"})
	slug["url"] = "https://example.com/goran-aberg-lamnar"
	sameTitle := document("same-title", "2026-10-02", "QBIM delårsrapport", []string{"Kopia med samma rubrik"})
	sameDigest := document("same-digest", "2026-09-01", "Annan rubrik", []string{"Kopia med samma text"},
		role("Sven Rask", "board_member_of", "Sven Rask, ledamot, QBIM", false))
	sameDigest["digest"] = report["digest"]

	w := inputWork(t)
	saved := encode(t, args{"documents": []args{
		document("undated", "", "Odaterad", []string{"Odaterat citat"},
			role("Per Dahl", "board_member_of", "Per Dahl, ledamot, QBIM", false)),
		document("late", "2026-10-03", "Sen", []string{"Sent citat"},
			role("Maria Holm", "employed_by", "Maria Holm, VD, QBIM", false)),
		report, sameTitle, headline, second, sameDigest, slug,
	}})
	w.x.Evidence["history-job"] = slices.Clone(saved)
	docs := decode[struct{ Documents []historyDoc }](t, saved).Documents
	out := encode(t, w.modelHistory(docs))

	for _, name := range []string{
		"eva", "ek", "anders", "test", "karin", "bankman", "olle", "lind", "göran", "goran", "åberg", "aberg",
		"rénkjærsøbäck", "renkjarsoback", "maria", "holm", "per", "dahl", "sven", "rask",
	} {
		if hasWord(out, name) {
			t.Errorf("private name %q in model history", name)
		}
	}
	for _, text := range []string{"valdes till ledamot", "12 procent"} {
		if bytes.Contains(out, []byte(text)) {
			t.Errorf("removed relation left its quote %q", text)
		}
	}

	got := map[string]modelDoc{}
	list := decode[[]modelDoc](t, out)
	for _, d := range list {
		got[d.RawID] = d
	}
	if ids := slices.Sorted(maps.Keys(got)); len(list) != 4 || !slices.Equal(ids, []string{"headline", "report", "second", "slug"}) {
		t.Errorf("%d documents %v, want headline, report, second and slug", len(list), ids)
	}
	if d := got["report"]; d.Title != "QBIM delårsrapport" || d.URL != "https://example.com/report" {
		t.Errorf("report title %q, url %q, want both kept", d.Title, d.URL)
	}
	if d := got["headline"]; d.Title != "" || d.URL != "" {
		t.Errorf("headline title %q, url %q, want both empty", d.Title, d.URL)
	}
	if d := got["slug"]; d.Title != "QBIM byter ordförande" || d.URL != "" {
		t.Errorf("slug title %q, url %q, want only the title", d.Title, d.URL)
	}
	if q := got["headline"].Evidence.Quotes; !slices.Equal(q, []string{"QBIM byter VD under hösten"}) {
		t.Errorf("headline quotes = %q", q)
	}
	wantQuotes := []string{
		"Niklas Forsberg tillträdde som VD i april",
		"QBIM startar ett projekt i Malmö",
		"Bergs Securities AB garanterar fem miljoner",
	}
	if q := got["report"].Evidence.Quotes; !slices.Equal(q, wantQuotes) {
		t.Errorf("report quotes = %q, want %q", q, wantQuotes)
	}
	var relations []string
	for _, r := range got["report"].Evidence.Relations {
		relations = append(relations, r.From+" "+r.Type+" "+r.To)
	}
	wantRelations := []string{
		"Niklas Forsberg employed_by QBIM",
		"Bergs Securities AB guarantees_issue QBIM",
		"Nordgarant A/S guarantees_issue QBIM",
		"Science Park partners_with QBIM",
	}
	if !slices.Equal(relations, wantRelations) {
		t.Errorf("report relations = %q, want %q", relations, wantRelations)
	}

	wantGaps := []string{"history_after_cutoff", "history_undated", "private_party_removed", "private_role_removed"}
	if gaps := slices.Sorted(slices.Values(w.x.Gaps)); !slices.Equal(gaps, wantGaps) {
		t.Errorf("gaps = %v, want %v", gaps, wantGaps)
	}
	if !bytes.Equal(w.x.Evidence["history-job"], saved) {
		t.Error("saved history changed")
	}
}

type modelInput struct {
	Issuer         json.RawMessage
	Cutoff         string
	Gaps           []string
	Reports        map[string][]json.RawMessage
	MonthEndPrices []priceRow
	LatestPrice    priceRow
	Insiders       []json.RawMessage
	History        []modelDoc
	Relations      []json.RawMessage
}

type priceRow struct {
	Day   string
	Close json.Number
}

// fiscalRows returns rows newest period first. The oldest period was reported last.
func fiscalRows(kind string, perYear int) []json.RawMessage {
	var rows []json.RawMessage
	for i := range reportRows {
		n := 2026*perYear - i
		reported := daysBefore(i*30 + 30)
		if i == reportRows-1 {
			reported = daysBefore(1)
		}
		rows = append(rows, json.RawMessage(fmt.Sprintf(
			`{"kind":%q,"fiscal_year":%d,"period":%d,"reported_on":%q,"revenues":%d.50}`,
			kind, n/perYear, n%perYear+1, reported, 1000-i)))
	}
	return rows
}

func sameRows(got, want []json.RawMessage) bool {
	return slices.EqualFunc(got, want, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
}

func readInput(t *testing.T, b []byte) (json.RawMessage, modelInput) {
	t.Helper()
	body, ok := bytes.CutPrefix(b, []byte(profile.Session))
	if !ok || profile.Session == "" {
		t.Fatalf("input does not start with the session prompt: %.80q", b)
	}
	return body, decode[modelInput](t, body)
}

func TestDraftInput(t *testing.T) {
	const issuer = `{"ins_id":2592,"name":"QBIM AB","ticker":"QBIM","isin":"SE0025667009"}`
	insiders := []json.RawMessage{
		json.RawMessage(`{"verification_date":"2026-09-20","shares":100,"price":1.50}`),
		json.RawMessage(`{"verification_date":"2026-09-01","shares":200,"price":1.40}`),
	}
	reports := map[string][]json.RawMessage{
		"Year": fiscalRows("Year", 1), "Quarter": fiscalRows("Quarter", 4), "R12": fiscalRows("R12", 4),
	}
	setup := func(t *testing.T) *work {
		w := inputWork(t)
		w.x.Gaps = []string{"R12_older_rows_omitted"}
		w.x.Evidence["directory"] = json.RawMessage(`[{"ins_id":7,"name":"QBIM Other AB","ticker":"QBIMO","isin":"SE0000000007"},` + issuer + `]`)
		for kind, rows := range reports {
			// Saved by report date, not by period.
			last := len(rows) - 1
			w.x.Evidence[kind] = encode(t, slices.Concat(rows[last:], rows[:last]))
		}
		w.x.Evidence["get_prices-0000"] = json.RawMessage(`[{"day":"2026-10-02","close":4},{"day":"2026-08-31","close":3}]`)
		w.x.Evidence["get_prices-0001"] = json.RawMessage(`[{"day":"2026-07-31","close":2},{"day":"2026-07-30","close":1}]`)
		w.x.Evidence["get_insiders-0000"] = encode(t, insiders)
		w.x.Evidence["entity"] = json.RawMessage(`{"name":"entitetsmarkör"}`)
		w.x.Evidence["search_posts"] = json.RawMessage(`[{"title":"inläggsmarkör"}]`)
		w.x.Evidence["search_events"] = json.RawMessage(`[{"title":"händelsemarkör"}]`)
		w.x.Evidence["get_postp1"] = json.RawMessage(`{"text":"hämtadmarkör"}`)
		w.x.Evidence["private-e2"] = json.RawMessage(`{"id":"e2","type":"partners_with","history":[{"quote":"privatmarkör","at":"2026-09-01T08:00:00Z"}]}`)
		source := func(quote, title, url string) args {
			return args{
				"rawId": "r1", "reviewUrl": "https://example.com/review", "assertionId": "a1", "postId": "p1", "revision": 1,
				"quote": quote, "title": title, "url": url, "at": "2026-09-01T08:00:00Z", "statement": "assert",
				"props": args{"stage": "completed"}, "validFrom": nil, "validTo": "2027-01-01", "trusted": true,
			}
		}
		edge := func(id, key, name string, evidence ...args) {
			w.x.Evidence["edge-"+id] = encode(t, args{
				"id": id, "type": "partners_with", "validFrom": nil, "validTo": "2027-01-01", "props": args{"stage": "completed"},
				"support": args{}, "disputed": true, "postCount": 2, "firstAt": "2026-09-01T08:00:00Z", "latestAt": "2026-12-01T08:00:00Z",
				"from":     args{"id": "n1", "key": "qbim", "name": "QBIM AB", "kind": "company"},
				"to":       args{"id": "n2", "key": key, "name": name, "kind": "company"},
				"evidence": evidence,
			})
		}
		edge("e1", "united_spaces", "United Spaces",
			source("QBIM samarbetar med United Spaces", "Nytt samarbete", "https://example.com/avtal"),
			source("United Spaces välkomnar QBIM, säger Ek", "Nytt samarbete", "https://example.com/avtal"))
		edge("e3", "science_park", "Science Park",
			source("QBIM samarbetar med Science Park", "Eva Ek om avtalet", "https://example.com/park"),
			source("QBIM samarbetar med Science Park", "Nytt avtal", "https://example.com/eva-ek-om-avtalet"))
		return w
	}
	// Several jobs are concatenated, so the newest is not always first.
	documents := func(t *testing.T, quotes []string) []historyDoc {
		return decode[[]historyDoc](t, encode(t, []args{
			document("middle", "2026-09-15", "Mellan", quotes),
			document("newest", "2026-10-01", "Nyast", quotes, role("Eva Ek", "employed_by", "Eva Ek, VD, QBIM", false)),
			document("oldest", "2026-09-01", "Äldst", quotes),
		}))
	}

	t.Run("snapshot", func(t *testing.T) {
		b, err := setup(t).draftInput(documents(t, []string{"QBIM växer i Malmö", "Eva Ek lämnar QBIM"}))
		if err != nil {
			t.Fatal(err)
		}
		body, in := readInput(t, b)

		wantKeys := []string{"cutoff", "gaps", "history", "insiders", "issuer", "latestPrice", "monthEndPrices", "relations", "reports"}
		if keys := slices.Sorted(maps.Keys(decode[map[string]json.RawMessage](t, body))); !slices.Equal(keys, wantKeys) {
			t.Errorf("keys = %v, want %v", keys, wantKeys)
		}
		if string(in.Issuer) != issuer {
			t.Errorf("issuer = %s, want %s", in.Issuer, issuer)
		}
		if in.Cutoff != "2026-10-02" {
			t.Errorf("cutoff = %q", in.Cutoff)
		}
		for _, g := range []string{"R12_older_rows_omitted", "private_role_removed", "private_party_removed"} {
			if !slices.Contains(in.Gaps, g) {
				t.Errorf("missing gap %s in %v", g, in.Gaps)
			}
		}
		for kind, n := range map[string]int{"Year": 5, "Quarter": 8, "R12": 4} {
			if !sameRows(in.Reports[kind], reports[kind][:n]) {
				t.Errorf("%s reports = %s, want %s", kind, in.Reports[kind], reports[kind][:n])
			}
		}
		slices.SortFunc(in.MonthEndPrices, func(a, b priceRow) int { return strings.Compare(a.Day, b.Day) })
		if want := []priceRow{{"2026-07-31", "2"}, {"2026-08-31", "3"}, {"2026-10-02", "4"}}; !slices.Equal(in.MonthEndPrices, want) {
			t.Errorf("month-end prices = %v, want %v", in.MonthEndPrices, want)
		}
		if want := (priceRow{"2026-10-02", "4"}); in.LatestPrice != want {
			t.Errorf("latest price = %v, want %v", in.LatestPrice, want)
		}
		if !sameRows(in.Insiders, insiders) {
			t.Errorf("insiders = %s, want %s", in.Insiders, insiders)
		}
		if len(in.History) != 3 || slices.Contains(in.Gaps, "history_missing") {
			t.Errorf("%d history documents, gaps %v, want 3 without history_missing", len(in.History), in.Gaps)
		}

		if len(in.Relations) != 1 {
			t.Fatalf("relations = %s, want only e1", in.Relations)
		}
		edge := decode[map[string]json.RawMessage](t, in.Relations[0])
		if keys := slices.Sorted(maps.Keys(edge)); !slices.Equal(keys, []string{"evidence", "from", "id", "to", "type"}) {
			t.Errorf("relation keys = %v", keys)
		}
		for key, want := range map[string]string{
			"id": `"e1"`, "type": `"partners_with"`,
			"from": `{"key":"qbim","name":"QBIM AB"}`, "to": `{"key":"united_spaces","name":"United Spaces"}`,
		} {
			if string(edge[key]) != want {
				t.Errorf("relation %s = %s, want %s", key, edge[key], want)
			}
		}
		wantEvidence := []map[string]string{{
			"quote": "QBIM samarbetar med United Spaces", "title": "Nytt samarbete",
			"url": "https://example.com/avtal", "at": "2026-09-01T08:00:00Z",
		}}
		if got := decode[[]map[string]any](t, edge["evidence"]); !bytes.Equal(encode(t, got), encode(t, wantEvidence)) {
			t.Errorf("relation evidence = %s, want %v", edge["evidence"], wantEvidence)
		}

		for _, text := range []string{"entitetsmarkör", "inläggsmarkör", "händelsemarkör", "hämtadmarkör", "privatmarkör"} {
			if bytes.Contains(body, []byte(text)) {
				t.Errorf("%q in the model input", text)
			}
		}
		for _, name := range []string{"eva", "ek"} {
			if hasWord(body, name) {
				t.Errorf("private name %q in the model input", name)
			}
		}
	})

	t.Run("private list", func(t *testing.T) {
		logs := captureLogs(t)
		w := setup(t)
		w.p = withPrivate(t, w.p, "Vidar Testberg")
		docs := documents(t, []string{testbergQuote, "QBIM växer i Malmö"})
		docs[0].Title, docs[1].URL = "Vidar Testberg tecknar aktier", "https://example.com/testberg-tecknar"
		b, err := w.draftInput(docs)
		if err != nil {
			t.Fatal(err)
		}
		_, in := readInput(t, b)
		if len(in.History) != 3 {
			t.Errorf("%d history documents, want 3", len(in.History))
		}
		for _, d := range in.History {
			if !slices.Equal(d.Evidence.Quotes, []string{"QBIM växer i Malmö"}) {
				t.Errorf("%s quotes = %q", d.RawID, d.Evidence.Quotes)
			}
		}
		for place, text := range map[string][]byte{"model input": b, "gaps": encode(t, w.x.Gaps), "logs": logs.Bytes()} {
			for _, name := range []string{"vidar", "testberg"} {
				if hasWord(text, name) {
					t.Errorf("private name %q in the %s", name, place)
				}
			}
		}
	})

	t.Run("private list gap", func(t *testing.T) {
		const gap = "private_party_removed"
		docs := decode[[]historyDoc](t, encode(t, []args{document("report", "2026-09-15", "Rapport", []string{"QBIM växer i Malmö"})}))
		for name, build := range map[string]func(*work) ([]byte, error){
			"with history":    func(w *work) ([]byte, error) { return w.draftInput(docs) },
			"without history": func(w *work) ([]byte, error) { return w.encodeInput(docs, []historyDoc{}) },
		} {
			for _, names := range [][]string{nil, {}, {"Vidar Testberg"}} {
				w := setup(t)
				w.p = withPrivate(t, w.p, names...)
				b, err := build(w)
				if err != nil {
					t.Fatal(err)
				}
				if _, in := readInput(t, b); slices.Contains(in.Gaps, gap) != (len(names) > 0) {
					t.Errorf("%s, private %q: gaps = %v", name, names, in.Gaps)
				}
			}
		}
	})

	t.Run("no insiders", func(t *testing.T) {
		w := setup(t)
		delete(w.x.Evidence, "get_insiders-0000")
		b, err := w.draftInput(nil)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte(`"insiders":[]`)) {
			t.Error("insiders is not an empty list")
		}
	})

	for name, docs := range map[string][]args{
		"no history":          nil,
		"no history in scope": {document("undated", "", "Odaterad", nil), document("late", "2026-10-03", "Sen", nil)},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := setup(t).draftInput(decode[[]historyDoc](t, encode(t, docs)))
			if err != nil {
				t.Fatal(err)
			}
			if _, in := readInput(t, b); len(in.History) != 0 || !slices.Contains(in.Gaps, "history_missing") {
				t.Errorf("%d history documents, gaps %v, want none and history_missing", len(in.History), in.Gaps)
			}
		})
	}

	t.Run("omits older history", func(t *testing.T) {
		var quotes []string
		for i := range 150 {
			quotes = append(quotes, fmt.Sprintf("%03d %s", i, strings.Repeat("x", 396)))
		}
		b, err := setup(t).draftInput(documents(t, quotes))
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > 96000 {
			t.Errorf("input is %d bytes, want at most 96000", len(b))
		}
		_, in := readInput(t, b)
		if len(in.History) != 1 || in.History[0].RawID != "newest" || !slices.Equal(in.History[0].Evidence.Quotes, quotes) {
			t.Errorf("%d history documents, want only the newest, intact", len(in.History))
		}
		for _, g := range []string{"history_omitted_middle", "history_omitted_oldest"} {
			if !slices.Contains(in.Gaps, g) {
				t.Errorf("missing gap %s in %v", g, in.Gaps)
			}
		}
		if slices.Contains(in.Gaps, "history_omitted_newest") {
			t.Error("newest document reported as omitted")
		}
	})

	t.Run("too large without history", func(t *testing.T) {
		w := setup(t)
		w.x.Evidence["get_insiders-0000"] = encode(t, []args{{"verification_date": "2026-09-20", "source": strings.Repeat("x", 100<<10)}})
		if b, err := w.draftInput(nil); err == nil {
			t.Errorf("got %d bytes, want an error", len(b))
		}
	})
}

func TestPrivateNames(t *testing.T) {
	const growth = "QBIM växer i Malmö"
	node := func(name, kind string) args {
		return args{"id": name, "key": strings.ReplaceAll(strings.ToLower(name), " ", "_"), "name": name, "kind": kind}
	}
	edge := func(from args, typ, quote string) args {
		return args{
			"id": "e", "type": typ, "from": from, "to": node("QBIM AB", "company"),
			"quote": quote, "at": "2026-09-01T08:00:00Z",
			"evidence": []args{{"quote": quote, "url": "https://example.com/avtal", "at": "2026-09-01T08:00:00Z"}},
		}
	}
	eva, niklas := node("Eva Ek", "person"), node("Niklas Forsberg", "person")
	to := func(r args, org string) args {
		r["to"] = org
		return r
	}
	news := func(title string, quotes []string, relations ...args) args {
		return document("news", "2026-09-15", title, append(quotes, growth), relations...)
	}
	const both = "Niklas Forsberg, VD, och Eva Ek, CFO, QBIM"
	muller := news("QBIM byter CFO", []string{"Eva Mu\u0308ller avgår"}, role("Eva M\u00fcller", "employed_by", "Eva M\u00fcller, CFO, QBIM", false))
	muller["url"] = "https://example.com/eva-muller-avgar"
	const sentence, trading, rights = "QBIM är ett bolag inom byggteknik", "Handel sker via Spotlight", "Teckning med företräde för aktieägare"
	testberg := news("QBIM är ett bolag", []string{sentence, trading, "Vidar Testberg ökar sitt ägande", "Testberg ökar sitt ägande"},
		relation("Vidar Testberg via bolag", "guarantees_issue", "Vidar Testberg via bolag garanterar två miljoner"))
	testberg["url"] = "https://example.com/qbim-ar-ett-bolag"
	acquired := to(relation("QBIM", "acquires", "QBIM förvärvar Nordbygg"), "Nordbygg")

	type privacy struct {
		name            string
		private         []string
		doc             args
		edges           map[string]args
		absent, present []string
	}
	cases := []privacy{
		{
			name: "CEO title of another person",
			doc: news("QBIM delårsrapport", []string{both, "Niklas Forsberg presenterar rapporten"},
				role("Niklas Forsberg", "employed_by", both, true), role("Eva Ek", "employed_by", both, true)),
			absent: []string{"eva", "ek", "cfo"}, present: []string{"Niklas Forsberg presenterar rapporten"},
		},
		{
			name: "CEO title before the name",
			doc: news("QBIM delårsrapport", []string{"Niklas Forsberg presenterar rapporten"},
				role("Niklas Forsberg", "employed_by", "VD Niklas Forsberg", true)),
			edges:   map[string]args{"edge-e1": edge(niklas, "employed_by", "Niklas Forsberg leder QBIM")},
			present: []string{"Niklas Forsberg presenterar rapporten", "Niklas Forsberg leder QBIM"},
		},
		{
			name: "CEO of another company",
			doc: news("QBIM delårsrapport", []string{"Eva Ek kommenterar"},
				to(role("Eva Ek", "employed_by", "Eva Ek, VD, Other AB", true), "Other AB")),
			absent: []string{"eva", "ek"},
		},
		{
			name: "board member of another company",
			doc: news("QBIM delårsrapport", []string{"Eva Ek kommenterar"},
				to(role("Eva Ek", "board_member_of", "Eva Ek, ledamot, Other AB", true), "Other AB")),
			absent: []string{"eva", "ek"},
		},
		{
			name: "only on a public edge",
			doc:  news("Eva Ek lämnar QBIM", []string{"Eva Ek avgår"}),
			edges: map[string]args{
				"edge-e1": edge(eva, "board_member_of", "Eva Ek sitter i styrelsen"),
				"edge-e2": edge(node("United Spaces", "company"), "partners_with", "QBIM och United Spaces, säger Ek"),
			},
			absent: []string{"eva", "ek"},
		},
		{
			name:   "only in private edge history",
			doc:    news("QBIM delårsrapport", []string{"Eva Ek avgår"}),
			edges:  map[string]args{"private-e1": {"current": nil, "history": []args{edge(eva, "board_member_of", "Ledamot")}}},
			absent: []string{"eva", "ek"},
		},
		{
			name:   "only in a private current edge",
			doc:    news("QBIM delårsrapport", []string{"Eva Ek avgår"}),
			edges:  map[string]args{"private-e1": {"current": edge(eva, "board_member_of", "Ledamot"), "history": []args{}}},
			absent: []string{"eva", "ek"},
		},
		{name: "accents", doc: muller, absent: []string{"eva", "muller"}, present: []string{"QBIM byter CFO"}},
		{
			name:   "surname first",
			doc:    news("Ek lämnar", []string{"Ek avgår"}, role("Ek, Eva", "employed_by", "Ek, Eva, CFO, QBIM", false)),
			absent: []string{"eva", "ek"},
		},
		{
			name: "role from the issuer",
			doc: news("QBIM delårsrapport", []string{"Eva Ek avgår"},
				to(relation("QBIM AB (publ)", "employed_by", "QBIM AB (publ) anställer Eva Ek"), "Eva Ek")),
			absent: []string{"eva", "ek"},
		},
		{
			name: "role between organisations",
			doc: news("QBIM delårsrapport", nil,
				role("Nordstyrelse AB", "board_member_of", "Nordstyrelse AB, ledamot, QBIM", true)),
			absent: []string{"nordstyrelse"},
		},
		{
			name: "organisation in a role at the issuer",
			doc: news("Nordstyrelse AB väljs in", []string{"Nordstyrelse AB avgår", "Qbim AB tecknar avtal med Kund AB"},
				to(relation("Nordstyrelse AB", "board_member_of", "Nordstyrelse AB, ledamot"), "QBIM AB (publ)")),
			absent: []string{"nordstyrelse"}, present: []string{"Qbim AB tecknar avtal med Kund AB"},
		},
		{
			name: "surname like an organisation form",
			doc: news("Anna Bank väljs in", []string{"Anna Bank väljs in"},
				relation("Anna Bank", "board_member_of", "Anna Bank, ledamot, QBIM")),
			absent: []string{"anna", "bank"},
		},
		{
			name: "CEO title after a colon",
			doc: news("QBIM delårsrapport", []string{"Niklas Forsberg presenterar rapporten"},
				role("Niklas Forsberg", "employed_by", "VD: Niklas Forsberg", true)),
			present: []string{"Niklas Forsberg presenterar rapporten"},
		},
		{
			name: "CEO of the issuer's long name",
			doc: news("QBIM delårsrapport", []string{"Niklas Forsberg, VD, Qbim Aktiebolag"},
				to(role("Niklas Forsberg", "employed_by", "Niklas Forsberg, VD, Qbim Aktiebolag", true), "Qbim Aktiebolag")),
			present: []string{"Niklas Forsberg, VD, Qbim Aktiebolag"},
		},
		{
			name: "CEO in a contact block",
			doc: news("QBIM delårsrapport", []string{"Niklas Forsberg presenterar rapporten"},
				to(role("Niklas Forsberg", "employed_by", "kontakta: Niklas Forsberg, VD, Qbim Aktiebolag", true), "Qbim Aktiebolag")),
			present: []string{"Niklas Forsberg presenterar rapporten"},
		},
		{
			name: "name with ordinary words", doc: testberg,
			absent:  []string{"vidar", "testberg"},
			present: []string{`"title":"QBIM är ett bolag"`, `"url":"https://example.com/qbim-ar-ett-bolag"`, sentence, trading},
		},
		{
			name: "party without a name",
			doc: news("QBIM delårsrapport", []string{rights},
				relation("befintliga aktieägare", "invests_in", "befintliga aktieägare tecknar aktier")),
			absent: []string{"befintliga"}, present: []string{rights, "private_party_removed"},
		},
		{
			name: "role holder in lower case",
			doc: news("Ek väljs in", []string{"Ek väljs in"},
				relation("eva ek", "board_member_of", "eva ek, ledamot, QBIM")),
			absent: []string{"eva", "ek"},
		},
		{
			name: "company on a saved edge",
			doc: news("Bergs Securities garanterar emissionen", []string{"Bergs Securities garanterar fem miljoner"},
				relation("Bergs Securities", "guarantees_issue", "Bergs Securities är garant")),
			edges: map[string]args{"edge-e1": edge(node("Bergs Securities", "company"), "certified_adviser_for", "Bergs Securities är rådgivare")},
			present: []string{
				`"title":"Bergs Securities garanterar emissionen"`, "Bergs Securities garanterar fem miljoner",
				"Bergs Securities är garant", "Bergs Securities är rådgivare",
			},
		},
		{
			name:    "acquired company",
			doc:     news("QBIM förvärvar Nordbygg", []string{"Nordbygg omsätter tio miljoner"}, acquired),
			present: []string{`"title":"QBIM förvärvar Nordbygg"`, "Nordbygg omsätter tio miljoner", `"to":"Nordbygg","quote":"QBIM förvärvar Nordbygg"`},
		},
		{
			name: "company acquired by a person",
			doc: news("QBIM delårsrapport", []string{"Nordbygg omsätter tio miljoner", "Ek förvärvar Nordbygg"},
				to(relation("Eva Ek", "acquires", "Eva Ek förvärvar Nordbygg"), "Nordbygg")),
			absent: []string{"eva", "ek"}, present: []string{"Nordbygg omsätter tio miljoner"},
		},
	}
	marco := []string{"deMarco kommenterar"}
	cases = append(cases,
		privacy{
			name: "role holder with an inner capital",
			doc: news("QBIM delårsrapport", marco,
				relation("Eva deMarco", "board_member_of", "Eva deMarco, ledamot, QBIM")),
			absent: []string{"demarco"},
		},
		privacy{
			name: "role holder with a lower-case surname",
			doc: news("QBIM delårsrapport", []string{"Ek kommenterar"},
				relation("Eva ek", "board_member_of", "Eva ek, ledamot, QBIM")),
			absent: []string{"ek"},
		},
		privacy{
			name: "owner with an inner capital",
			doc: news("QBIM delårsrapport", marco,
				relation("Eva deMarco", "owns", "Eva deMarco äger 12 procent")),
			absent: []string{"demarco"},
		},
		privacy{
			name:   "edge person with an inner capital",
			doc:    news("QBIM delårsrapport", marco),
			edges:  map[string]args{"edge-e1": edge(node("Eva deMarco", "person"), "board_member_of", "Ledamot i QBIM")},
			absent: []string{"demarco"},
		},
	)
	bergs := func() args {
		return news("Bergs Securities garanterar emissionen", []string{"Bergs Securities garanterar fem miljoner"},
			relation("Bergs Securities", "guarantees_issue", "Bergs Securities är garant"))
	}
	for name, typ := range map[string]string{
		"Bergs Securities AB":         "certified_adviser_for",
		"Bergs Securities Aktiebolag": "issuing_agent_for",
		"Bergs Securities (publ)":     "certified_adviser_for",
		"Bergs Securities AB (publ)":  "issuing_agent_for",
	} {
		cases = append(cases, privacy{
			name:  "guarantor on a saved edge as " + name,
			doc:   bergs(),
			edges: map[string]args{"edge-e1": edge(node(name, "company"), typ, "Rådgivare åt QBIM")},
			present: []string{
				`"title":"Bergs Securities garanterar emissionen"`, "Bergs Securities garanterar fem miljoner",
				"Bergs Securities är garant", "Rådgivare åt QBIM",
			},
		})
	}
	cases = append(cases,
		privacy{name: "guarantor without a saved edge", doc: bergs(), absent: []string{"bergs", "securities"}},
		privacy{
			name:   "guarantor with another company on a saved edge",
			doc:    bergs(),
			edges:  map[string]args{"edge-e1": edge(node("Bergs Securities Norge AB", "company"), "certified_adviser_for", "Rådgivare åt QBIM")},
			absent: []string{"bergs", "securities"},
		},
		privacy{
			name: "guarantor named like a supplier",
			doc: news("QBIM delårsrapport", []string{"Eva Ek garanterar"},
				relation("Eva Ek", "guarantees_issue", "Eva Ek är garant")),
			edges:  map[string]args{"edge-e1": edge(node("Eva Ek AB", "company"), "supplies", "Leverantör till QBIM")},
			absent: []string{"eva", "ek", "garanterar", "garant"},
		},
		privacy{
			name: "person and company of the same name on saved edges",
			doc: news("QBIM delårsrapport", []string{"Ek kommenterar"},
				relation("Eva Ek", "guarantees_issue", "Eva Ek är garant")),
			edges: map[string]args{
				"edge-e1": edge(node("Eva Ek AB", "company"), "certified_adviser_for", "Rådgivare åt QBIM"),
				"edge-e2": edge(eva, "board_member_of", "Ledamot i QBIM"),
			},
			absent: []string{"eva", "ek"},
		},
	)
	listed := func() args {
		d := news("Testberg tecknar aktier i QBIM", []string{testbergQuote, "Testberg ökar sitt ägande", "SpectrumOne AB tecknar aktier"})
		d["url"] = "https://example.com/vidar-testberg-tecknar"
		return d
	}
	slug := news("QBIM genomför emissionen", nil)
	slug["url"] = "https://example.com/vidar-testberg-tecknar"
	cases = append(cases,
		privacy{
			name: "listed person", private: []string{"Vidar Testberg"}, doc: listed(),
			absent: []string{"vidar", "testberg"}, present: []string{`"url":"","title":""`, "SpectrumOne AB tecknar aktier"},
		},
		privacy{
			name: "same person without a list", doc: listed(),
			present: []string{testbergQuote, "Testberg ökar sitt ägande", `"title":"Testberg tecknar aktier i QBIM"`, `"url":"https://example.com/vidar-testberg-tecknar"`},
		},
		privacy{
			name: "listed person only in the URL", private: []string{"Vidar Testberg"}, doc: slug,
			absent: []string{"vidar", "testberg"}, present: []string{`"url":"","title":"QBIM genomför emissionen"`},
		},
		privacy{
			name: "listed person on another edge", private: []string{"Vidar Testberg"}, doc: news("QBIM delårsrapport", nil),
			edges:  map[string]args{"edge-e1": edge(node("United Spaces", "company"), "partners_with", "QBIM och United Spaces, säger Testberg")},
			absent: []string{"testberg"},
		},
		privacy{
			name: "listed CEO published by the issuer", private: []string{"Eva Ek", "Niklas Forsberg"},
			doc: news("Forsberg om QBIM", []string{"Niklas Forsberg presenterar rapporten", "Forsberg är nöjd", "Ek avgår"},
				role("Niklas Forsberg", "employed_by", "Niklas Forsberg, VD, QBIM", true)),
			edges:  map[string]args{"edge-e1": edge(niklas, "employed_by", "Niklas Forsberg leder QBIM")},
			absent: []string{"niklas", "forsberg", "ek"},
		},
		privacy{
			name: "listed name with other accents", private: []string{" goran aberg "},
			doc:    news("QBIM delårsrapport", []string{"Göran Åberg tecknar aktier", "A\u030abergs aktier är sålda"}),
			absent: []string{"goran", "aberg", "abergs"},
		},
		privacy{
			name: "listed name in lower case", private: []string{"Eva ek"},
			doc:    news("QBIM delårsrapport", []string{"Ek tecknar aktier"}),
			absent: []string{"ek"},
		},
	)
	for _, holder := range []string{"Eva Ek (Nordic Capital)", "Eva Ek, Ek Invest AB"} {
		cases = append(cases, privacy{
			name: holder,
			doc: news("Eva Ek väljs in", []string{"Eva Ek väljs in"},
				relation(holder, "board_member_of", holder+", ledamot, QBIM")),
			absent: []string{"eva", "ek"},
		})
	}
	for _, quote := range []string{
		"Eva Ek, VD-assistent, QBIM", "Eva Ek, tidigare VD, QBIM", "Eva Ek, CFO, QBIM", "Eva Ek, vVD, QBIM",
		"Eva Ek, avgående VD, QBIM", "Eva Ek, tillförordnad VD, QBIM", "Eva Ek, vice VD, QBIM",
		"Eva Ek, former CEO, QBIM", "Eva Ek, acting CEO, QBIM", "Eva Ek, interim CEO, QBIM", "Eva Ek, deputy CEO, QBIM",
		"Tf Eva Ek, VD, QBIM", "T.f. VD Eva Ek", "Stf VD Eva Ek", "F.d. VD Eva Ek",
		"VD, Eva Ek", "Niklas Forsberg, bolagets VD, Eva Ek, CFO", "Kontakt: Niklas Forsberg, QBIM:s VD, Eva Ek, CFO",
		"CFO, Eva Ek, VD, Niklas Forsberg",
	} {
		cases = append(cases, privacy{
			name:   quote,
			doc:    news("QBIM delårsrapport", []string{"Eva Ek kommenterar"}, role("Eva Ek", "employed_by", quote, true)),
			absent: []string{"eva", "ek"},
		})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := inputWork(t)
			w.p = withPrivate(t, w.p, c.private...)
			w.x.Evidence["directory"] = json.RawMessage(`[{"ins_id":2592,"name":"QBIM AB","ticker":"QBIM","isin":"SE0025667009"}]`)
			for _, kind := range []string{"Year", "Quarter", "R12"} {
				w.x.Evidence[kind] = json.RawMessage(`[]`)
			}
			for key, e := range c.edges {
				w.x.Evidence[key] = encode(t, e)
			}
			b, err := w.draftInput(decode[[]historyDoc](t, encode(t, []args{c.doc})))
			if err != nil {
				t.Fatal(err)
			}
			body, _ := readInput(t, b)
			for _, name := range c.absent {
				if hasWord(body, name) || hasWord(fold(body), name) {
					t.Errorf("private name %q in %s", name, body)
				}
			}
			for _, text := range append(c.present, growth) {
				if !bytes.Contains(body, []byte(text)) {
					t.Errorf("missing %q in %s", text, body)
				}
			}
		})
	}
}

// A one-word party is a company if the issuer's release list also has its legal
// name. Core flags only roles as issuer published, so no flag is set here.
func TestOneWordCompany(t *testing.T) {
	const (
		growth    = "QBIM växer i Malmö"
		guarantee = "därutöver har SpectrumOne i egenskap av huvudägare ingått ett garantiåtagande om resterande 27,6 procent"
		bareRel   = "SpectrumOne guarantees_issue QBIM"
		gap       = "private_party_removed"
	)
	listed := []string{listQuery}
	full := func(name string) args {
		return relation(name, "proposed_investor_in", name+" avser att teckna aktier")
	}
	bare := relation("SpectrumOne", "guarantees_issue", guarantee)
	// under moves a document to the release list.
	under := func(d args) args {
		d["url"] = listQuery + "/" + d["rawId"].(string)
		return d
	}
	release := func(relations ...args) args {
		return under(document("release", "2026-09-15", "QBIM genomför en företrädesemission", []string{guarantee, growth}, relations...))
	}
	node := func(name, kind string) args {
		return args{"id": name, "key": strings.ReplaceAll(strings.ToLower(name), " ", "_"), "name": name, "kind": kind}
	}
	edge := func(from args, typ, quote string) args {
		return args{
			"id": "e", "type": typ, "from": from, "to": node("QBIM AB", "company"),
			"evidence": []args{{"quote": quote, "url": "https://example.com/avtal", "at": "2026-09-01T08:00:00Z"}},
		}
	}
	input := func(t *testing.T, queries, private []string, edges map[string]args, docs ...args) (json.RawMessage, modelInput) {
		t.Helper()
		w := inputWork(t)
		w.p.Queries = queries
		w.p = withPrivate(t, w.p, private...)
		w.x.Evidence["directory"] = json.RawMessage(`[{"ins_id":2592,"name":"QBIM AB","ticker":"QBIM","isin":"SE0025667009"}]`)
		for _, kind := range []string{"Year", "Quarter", "R12"} {
			w.x.Evidence[kind] = json.RawMessage(`[]`)
		}
		for key, e := range edges {
			w.x.Evidence[key] = encode(t, e)
		}
		b, err := w.draftInput(decode[[]historyDoc](t, encode(t, docs)))
		if err != nil {
			t.Fatal(err)
		}
		return readInput(t, b)
	}
	sent := func(in modelInput) (quotes, relations []string) {
		for _, d := range in.History {
			quotes = append(quotes, d.Evidence.Quotes...)
			for _, r := range d.Evidence.Relations {
				relations = append(relations, r.From+" "+r.Type+" "+r.To)
			}
		}
		return quotes, relations
	}
	kept := func(t *testing.T, body []byte, in modelInput) {
		t.Helper()
		quotes, relations := sent(in)
		if !slices.Contains(quotes, guarantee) || !slices.Contains(relations, bareRel) {
			t.Errorf("want the guarantee quote and relation in %s", body)
		}
	}
	hidden := func(t *testing.T, body []byte, names ...string) {
		t.Helper()
		for _, name := range names {
			if hasWord(body, name) || hasWord(fold(body), name) {
				t.Errorf("private name %q in %s", name, body)
			}
		}
		if !bytes.Contains(body, []byte(growth)) {
			t.Errorf("missing %q in %s", growth, body)
		}
	}

	t.Run("issuer release", func(t *testing.T) {
		doc := under(document("release", "2026-09-15", "QBIM genomför en företrädesemission", []string{guarantee, testbergQuote, growth},
			full("SpectrumOne AB"), bare, full("Vidar Testberg via bolag")))
		body, in := input(t, listed, nil, nil, doc)
		quotes, relations := sent(in)
		if want := []string{guarantee, growth}; !slices.Equal(quotes, want) {
			t.Errorf("quotes = %q, want %q", quotes, want)
		}
		if want := []string{"SpectrumOne AB proposed_investor_in QBIM", bareRel}; !slices.Equal(relations, want) {
			t.Errorf("relations = %q, want %q", relations, want)
		}
		hidden(t, body, "vidar", "testberg")
		if !slices.Contains(in.Gaps, gap) {
			t.Errorf("gaps = %v", in.Gaps)
		}
	})

	for _, name := range []string{
		"SpectrumOne AB", "SPECTRUMONE AB", "spectrumone ab", "SpectrumOne AB (publ)", "SpectrumOne AB(publ)",
		"SpectrumOne (publ)", "SpectrumOne Aktiebolag", "SpectrumOne Aktiebolag (publ)", "SpectrumOne ASA",
		"SpectrumOne AS", "SpectrumOne AS (publ)", "SpectrumOne Oyj", "SpectrumOne Ltd", "SpectrumOne Limited",
	} {
		t.Run("full form "+name, func(t *testing.T) {
			body, in := input(t, listed, nil, nil, release(full(name), bare))
			kept(t, body, in)
			// isCompany does not know every form, so only AB asserts no gap.
			if name == "SpectrumOne AB" && slices.Contains(in.Gaps, gap) {
				t.Errorf("gaps = %v", in.Gaps)
			}
		})
	}

	t.Run("full form as the other party", func(t *testing.T) {
		owns := relation("QBIM", "owns", "QBIM äger aktier i bolaget")
		owns["to"] = "SpectrumOne AB"
		body, in := input(t, listed, nil, nil, release(owns, bare))
		kept(t, body, in)
	})

	t.Run("release list after another query", func(t *testing.T) {
		body, in := input(t, []string{"QBIM", listQuery}, nil, nil, release(full("SpectrumOne AB"), bare))
		kept(t, body, in)
	})

	for _, order := range []string{"first", "last"} {
		t.Run("full form in another document, "+order, func(t *testing.T) {
			issuer := under(document("issuer", "2026-09-10", "Teckningsåtaganden", nil, full("SpectrumOne AB")))
			news := document("news", "2026-09-15", "Garantiåtagande", []string{guarantee, growth}, bare)
			docs := []args{issuer, news}
			if order == "last" {
				docs = []args{news, issuer}
			}
			body, in := input(t, listed, nil, nil, docs...)
			kept(t, body, in)
		})
	}

	t.Run("saved edge quote", func(t *testing.T) {
		const quote = "QBIM och United Spaces, säger SpectrumOne"
		edges := map[string]args{"edge-e1": edge(node("United Spaces", "company"), "partners_with", quote)}
		body, in := input(t, listed, nil, edges, release(full("SpectrumOne AB"), bare))
		if len(in.Relations) != 1 || !bytes.Contains(body, []byte(quote)) {
			t.Errorf("missing saved edge quote in %s", body)
		}
	})

	t.Run("guard: two words", func(t *testing.T) {
		doc := release(full("Eva Ek AB"), relation("Eva Ek", "guarantees_issue", "Eva Ek är garant"))
		body, _ := input(t, listed, nil, nil, doc)
		hidden(t, body, "eva", "ek")
	})

	t.Run("guard: surname in a longer company name", func(t *testing.T) {
		doc := release(full("Eva Ek AB"), relation("Ek", "guarantees_issue", "Ek är garant"))
		body, _ := input(t, listed, nil, nil, doc)
		hidden(t, body, "ek")
	})

	for _, typ := range []string{"board_member_of", "employed_by"} {
		t.Run("guard: role holder "+typ, func(t *testing.T) {
			holder := relation("SpectrumOne", typ, "SpectrumOne, ledamot, QBIM")
			body, _ := input(t, listed, nil, nil, release(full("SpectrumOne AB"), bare, holder))
			hidden(t, body, "spectrumone")
		})
	}

	testberg := func(relations ...args) args {
		return under(document("release", "2026-09-15", "Testberg tecknar aktier", []string{"Testberg ökar sitt ägande", growth},
			append([]args{full("Testberg AB"), relation("Testberg", "guarantees_issue", "Testberg är garant")}, relations...)...))
	}
	t.Run("guard: word of a private person", func(t *testing.T) {
		body, _ := input(t, listed, nil, nil, testberg(full("Vidar Testberg")))
		hidden(t, body, "vidar", "testberg")
	})
	t.Run("guard: word of a person on a saved edge", func(t *testing.T) {
		edges := map[string]args{"edge-e1": edge(node("Vidar Testberg", "person"), "board_member_of", "Ledamot i QBIM")}
		body, _ := input(t, listed, nil, edges, testberg())
		hidden(t, body, "vidar", "testberg")
	})

	for _, name := range []string{"SpectrumOne", "spectrumone"} {
		t.Run("guard: private list "+name, func(t *testing.T) {
			body, _ := input(t, listed, []string{name}, nil, release(full("SpectrumOne AB"), bare))
			hidden(t, body, "spectrumone")
		})
	}

	for _, url := range []string{
		"https://example.com/news", "https://mfn.se/beq/a/other/news", "https://mfn.se/beq/a/qbim-other/news",
		listQuery, listQuery + "/../other/news", "http://mfn.se/beq/a/qbim/news",
	} {
		t.Run("guard: full form at "+url, func(t *testing.T) {
			// The flag must not stand in for the address.
			outside := document("news", "2026-09-10", "Teckningsåtaganden", nil,
				role("SpectrumOne AB", "proposed_investor_in", "SpectrumOne AB avser att teckna aktier", true))
			outside["url"] = url
			body, _ := input(t, listed, nil, nil, outside, release(bare))
			hidden(t, body, "spectrumone")
		})
	}

	for name, queries := range map[string][]string{"no queries": nil, "search query": {"QBIM"}} {
		t.Run("guard: "+name, func(t *testing.T) {
			flagged := role("SpectrumOne AB", "proposed_investor_in", "SpectrumOne AB avser att teckna aktier", true)
			body, _ := input(t, queries, nil, nil, release(flagged, bare))
			hidden(t, body, "spectrumone")
		})
	}

	t.Run("guard: full form only in a quote", func(t *testing.T) {
		doc := release(bare)
		doc["evidence"].(args)["quotes"] = []string{"SpectrumOne AB tecknar aktier", guarantee, growth}
		body, _ := input(t, listed, nil, nil, doc)
		hidden(t, body, "spectrumone")
	})

	for _, name := range []string{"SpectrumOne Holding", "SpectrumOne Capital AB", "SpectrumOne Norge AB", "SpectrumTwo AB"} {
		t.Run("guard: other name "+name, func(t *testing.T) {
			body, _ := input(t, listed, nil, nil, release(full(name), bare))
			hidden(t, body, "spectrumone")
		})
	}

	for _, key := range []string{"edge-e1", "private-e1"} {
		t.Run("guard: person on a saved "+key, func(t *testing.T) {
			saved := edge(node("SpectrumOne", "person"), "board_member_of", "Ledamot i QBIM")
			if key == "private-e1" {
				saved = args{"current": saved, "history": []args{}}
			}
			body, _ := input(t, listed, nil, map[string]args{key: saved}, release(full("SpectrumOne AB"), bare))
			hidden(t, body, "spectrumone")
		})
	}

	// wordRelease has word in its title, URL, quote and a bare relation.
	wordRelease := func(word string, extra ...args) args {
		d := under(document("release", "2026-09-15", word+" garanterar emissionen", []string{word + " tecknar aktier", growth},
			append([]args{full(word + " AB"), relation(word, "guarantees_issue", word+" är garant")}, extra...)...))
		d["url"] = listQuery + "/" + string(fold([]byte(word))) + "-garanterar"
		return d
	}
	personEdge := func(key, name string) map[string]args {
		saved := edge(node(name, "person"), "board_member_of", "Ledamot i QBIM")
		if key == "private-e1" {
			saved = args{"current": saved, "history": []args{}}
		}
		return map[string]args{key: saved}
	}

	t.Run("guard: word without a known person", func(t *testing.T) {
		body, in := input(t, listed, nil, nil, wordRelease("Vidar"))
		quotes, relations := sent(in)
		if !slices.Contains(quotes, "Vidar tecknar aktier") || !slices.Contains(relations, "Vidar guarantees_issue QBIM") {
			t.Errorf("want the quote and the bare relation in %s", body)
		}
		for _, text := range []string{`"title":"Vidar garanterar emissionen"`, "/vidar-garanterar"} {
			if !bytes.Contains(body, []byte(text)) {
				t.Errorf("missing %q in %s", text, body)
			}
		}
	})

	for _, tc := range []struct {
		name, word string
		private    []string
		edges      map[string]args
		extra      []args
	}{
		{name: "other relation party", word: "Vidar", extra: []args{full("Vidar Testberg")}},
		{name: "party written surname first", word: "Vidar", extra: []args{full("Testberg, Vidar")}},
		{name: "unpublished role holder", word: "Vidar",
			extra: []args{role("Vidar Testberg", "board_member_of", "Vidar Testberg, ledamot, QBIM", false)}},
		{name: "published role holder", word: "Vidar",
			extra: []args{role("Vidar Testberg", "board_member_of", "Vidar Testberg, ledamot, QBIM", true)}},
		{name: "published board member's surname", word: "Ek",
			extra: []args{role("Eva Ek", "board_member_of", "Eva Ek, ledamot, QBIM", true)}},
		{name: "private list", word: "Vidar", private: []string{"Vidar Testberg"}},
		{name: "private list middle name", word: "Vidar", private: []string{"Eva Vidar Testberg"}},
		{name: "person on a saved edge-e1", word: "Vidar", edges: personEdge("edge-e1", "Vidar Testberg")},
		{name: "person on a saved private-e1", word: "Vidar", edges: personEdge("private-e1", "Vidar Testberg")},
		{name: "upper case word", word: "VIDAR", private: []string{"Vidar Testberg"}},
		{name: "upper case person", word: "Vidar", private: []string{"VIDAR TESTBERG"}},
		{name: "accent only on the person", word: "Hakan", private: []string{"Håkan Testberg"}},
		{name: "accent only on the company", word: "Håkan", private: []string{"Hakan Testberg"}},
	} {
		t.Run("known name: "+tc.name, func(t *testing.T) {
			body, _ := input(t, listed, tc.private, tc.edges, wordRelease(tc.word, tc.extra...))
			hidden(t, body, string(fold([]byte(tc.word))))
		})
	}

	t.Run("known name: party in another document", func(t *testing.T) {
		other := document("news", "2026-09-10", "Teckningsåtaganden", nil, full("Vidar Testberg"))
		body, _ := input(t, listed, nil, nil, wordRelease("Vidar"), other)
		hidden(t, body, "vidar")
	})

	t.Run("guard: longer company name with the word", func(t *testing.T) {
		body, in := input(t, listed, nil, nil, release(full("SpectrumOne AB"), full("SpectrumOne Invest AB"), bare))
		kept(t, body, in)
	})

	for _, name := range []string{"SpectrumOne As", "SpectrumOne as"} {
		t.Run("not a legal form: "+name, func(t *testing.T) {
			body, _ := input(t, listed, nil, nil, release(full(name), bare))
			hidden(t, body, "spectrumone")
		})
	}

	t.Run("person named As", func(t *testing.T) {
		const quote = "Eva As tecknar aktier"
		doc := under(document("release", "2026-09-15", "Eva garanterar emissionen", []string{quote, growth},
			relation("Eva As", "guarantees_issue", "Eva As är garant")))
		body, _ := input(t, listed, nil, nil, doc)
		hidden(t, body, "eva")
	})
}

// A sentence the capital rule adds is an ordinary quote to the private list.
func TestCapitalQuotePrivate(t *testing.T) {
	const (
		added = "Styrelsen beslutar, med stöd av bemyndigandet, att Test Testsson tecknar 8 000 000 aktier."
		kept  = "Antalet aktier uppgår därefter till 95 527 382."
	)
	history := func(names ...string) (json.RawMessage, modelInput) {
		w := inputWork(t)
		w.p = withPrivate(t, w.p, names...)
		w.x.Evidence["directory"] = json.RawMessage(`[{"ins_id":2592,"name":"QBIM AB","ticker":"QBIM","isin":"SE0025667009"}]`)
		for _, kind := range []string{"Year", "Quarter", "R12"} {
			w.x.Evidence[kind] = json.RawMessage(`[]`)
		}
		doc := document("issue", "2026-09-15", "QBIM genomför en riktad emission", []string{added, kept})
		b, err := w.draftInput(decode[[]historyDoc](t, encode(t, []args{doc})))
		if err != nil {
			t.Fatal(err)
		}
		return readInput(t, b)
	}

	if body, _ := history(); !bytes.Contains(body, []byte(added)) {
		t.Fatalf("missing quote without a list: %s", body)
	}
	body, in := history("Test Testsson")
	for _, name := range []string{"test", "testsson"} {
		if hasWord(body, name) || hasWord(fold(body), name) {
			t.Errorf("private name %q in %s", name, body)
		}
	}
	if bytes.Contains(body, []byte("tecknar 8 000 000")) || !bytes.Contains(body, []byte(kept)) {
		t.Errorf("wrong quotes in %s", body)
	}
	if !slices.Contains(in.Gaps, "private_party_removed") {
		t.Errorf("gaps = %v", in.Gaps)
	}
}
