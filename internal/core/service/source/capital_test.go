package source

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	beforeCapital = "Bolaget utvecklar teknik för fastigheter i Norden."
	afterCapital  = "Kontoret ligger i Malmö."
)

// capitalBody puts the sentences between two that never qualify.
func capitalBody(sentences ...string) string {
	return beforeCapital + " " + strings.Join(sentences, " ") + " " + afterCapital
}

// capitalExcerpts also checks what holds for every result.
func capitalExcerpts(t *testing.T, body string, have []string) []string {
	t.Helper()
	got := capitalQuotes(body, have)
	for _, q := range got {
		if n := utf8.RuneCountInString(q); n < 20 || n > 400 || !utf8.ValidString(q) || !strings.Contains(body, q) {
			t.Errorf("invalid excerpt of %d characters: %q", n, q)
		}
	}
	return got
}

// wantSentences matches results to whole sentences, in any order and with or
// without the closing period.
func wantSentences(t *testing.T, got []string, want ...string) {
	t.Helper()
	trim := func(in []string) []string {
		out := []string{}
		for _, s := range in {
			out = append(out, strings.TrimRight(strings.TrimSpace(s), ".!?"))
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(trim(got), trim(want)) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCapitalQuotes(t *testing.T) {
	for name, sentence := range map[string]string{
		"authorisation":       "Styrelsen i Qbim har idag, med stöd av bemyndigandet från årsstämman den 1 juni 2026, beslutat om en riktad nyemission av högst 8 000 000 aktier.",
		"share count":         "Genom Emissionen ökar antalet aktier i Qbim med högst 8 000 000 aktier, från 87 527 382 aktier till högst 95 527 382 aktier.",
		"subscription":        "Sammantaget tecknades därmed 21 881 845 aktier i Företrädesemissionen, motsvarande en emissionslikvid om 6 126 916,60 SEK före emissionskostnader.",
		"english":             "The board resolved, under the authorisation from the AGM, to issue 8,000,000 shares.",
		"american spelling":   "The board used the authorization to issue 8,000,000 new shares.",
		"number of shares":    "After the issue the Number of Shares amounts to 95,527,382.",
		"subscribed":          "In total 21,881,845 shares were subscribed in the rights issue.",
		"upper case":          "BEMYNDIGANDET AVSER HÖGST 30 000 000 AKTIER I BOLAGET.",
		"dot grouping":        "Antalet aktier uppgår därefter till 95.527.382 stycken.",
		"five digits":         "Bemyndigandet utnyttjas för att ge ut 10 000 nya aktier.",
		"no closing period":   "Bemyndigandet utnyttjas för att ge ut 8 000 000 nya aktier",
		"subscription ending": "Utanför företrädesrätten tecknades 1 250 000 aktier.",
		"authorise verb":      "Stämman beslöt bemyndiga styrelsen att besluta om nyemission av aktier motsvarande högst 30 000 000 nya aktier.",
		"authorised":          "The board is authorised to issue up to 30,000,000 new shares.",
		"authorize":           "The meeting resolved to authorize the board to issue 30,000,000 new shares.",
		"antal aktier":        "Antal aktier i Bolaget uppgår till 95 527 382.",
	} {
		t.Run(name, func(t *testing.T) {
			body := capitalBody(sentence)
			if name == "no closing period" {
				body = beforeCapital + " " + sentence
			}
			wantSentences(t, capitalExcerpts(t, body, nil), sentence)
		})
	}

	for name, body := range map[string]string{
		"empty":                  "",
		"no share count":         capitalBody("Utspädningen uppgår till cirka 8,4 procent av antalet aktier."),
		"no keyword":             capitalBody("Nettoomsättningen uppgick till 12 345 678 kronor under perioden."),
		"four grouped digits":    capitalBody("Bemyndigandet utnyttjas för att ge ut 9 999 nya aktier."),
		"number is not grouped":  capitalBody("Bemyndigandet utnyttjas för att ge ut 8000000 nya aktier."),
		"split across sentences": capitalBody("Styrelsen har utnyttjat bemyndigandet.", "Emissionen omfattar 8 000 000 aktier."),
		// Only a single capital letter is an initial.
		"two capitals end a sentence": capitalBody("Bemyndigandet gäller Qbim AB.", "Emissionen omfattar 8 000 000 aktier."),
	} {
		t.Run(name, func(t *testing.T) {
			if got := capitalExcerpts(t, body, nil); len(got) != 0 {
				t.Errorf("got %q, want none", got)
			}
		})
	}
}

func TestCapitalQuotesWording(t *testing.T) {
	for name, sentence := range map[string]string{
		"percent of share capital": "Stämman beslöt bemyndiga styrelsen att besluta om nyemission motsvarande högst 20 procent av aktiekapitalet.",
		"millions of shares":       "Styrelsen bemyndigas att emittera högst 30 miljoner aktier.",
		"outstanding shares":       "Totalt antal utestående aktier uppgår till 95 527 382.",
		"shares in total":          "I Bolaget finns totalt 95 527 382 aktier.",
		"subscribed to a percent":  "Emissionen har tecknats till 72,9 procent, motsvarande 21 881 845 aktier.",
		"percent sign":             "Styrelsen bemyndigas att öka aktiekapitalet med högst 20 %.",
		"decimal millions":         "Styrelsen bemyndigas att emittera högst 1,5 miljoner aktier.",
		"english millions":         "The board is authorised to issue up to 30 million new shares.",
		"english percent":          "The board is authorised to increase the share capital by 10 percent.",
	} {
		t.Run(name, func(t *testing.T) {
			wantSentences(t, capitalExcerpts(t, capitalBody(sentence), nil), sentence)
		})
	}

	// Unchanged by the new wording: the count itself is the number.
	t.Run("short share count", func(t *testing.T) {
		const sentence = "Antal aktier: 415 218"
		wantSentences(t, capitalExcerpts(t, beforeCapital+" "+sentence, nil), sentence)
	})

	for name, sentence := range map[string]string{
		"authorisation without a number": "Styrelsen bemyndigas att vidta smärre justeringar.",
		"authorisation with a date":      "Styrelsen bemyndigas att vidta smärre justeringar före den 1 juni 2026.",
		"percent of a share count":       "Antalet aktier ökar med 20 procent till följd av emissionen.",
		"millions of shares counted":     "Antalet aktier ökar med 30 miljoner till följd av emissionen.",
		"millions in total":              "I Bolaget finns totalt 30 miljoner aktier.",
		"english share count":            "The number of shares increases by 30 million after the issue.",
		"percent subscribed":             "Emissionen har tecknats till 72,9 procent av aktieägarna.",
		"millions subscribed":            "Företrädesemissionen tecknades till cirka 30 miljoner kronor.",
		"english percent subscribed":     "The rights issue was subscribed to 72 percent by the owners.",
		"percent without keyword":        "Utdelningen motsvarar högst 20 procent av aktiekapitalet.",
	} {
		t.Run(name, func(t *testing.T) {
			if got := capitalExcerpts(t, capitalBody(sentence), nil); len(got) != 0 {
				t.Errorf("got %q, want none", got)
			}
		})
	}
}

// The new wording counts towards the three kinds, so one of each is picked first.
func TestCapitalQuotesNewWordingKinds(t *testing.T) {
	const (
		auth1 = "Det första bemyndigandet avser 10 000 000 aktier."
		auth2 = "Det andra bemyndigandet avser 20 000 000 aktier."
		auth3 = "Det tredje bemyndigandet avser 30 000 000 aktier."
		auth4 = "Det fjärde bemyndigandet avser 40 000 000 aktier."
		count = "I Bolaget finns totalt 95 527 382 aktier."
		sub   = "Emissionen har tecknats till 72,9 procent, motsvarande 21 881 845 aktier."
	)
	wantSentences(t, capitalExcerpts(t, capitalBody(auth1, auth2, auth3, auth4, count, sub), nil), auth1, auth2, count, sub)
}

func TestCapitalQuotesKeepSentencesWhole(t *testing.T) {
	for name, sentence := range map[string]string{
		"decimals":          "Med stöd av bemyndigandet emitteras 8 000 000 aktier, motsvarande cirka 8,4 procent och 1,6 MSEK före kostnader.",
		"f.d. before word":  "Säljaren av det f.d. dotterbolaget har med stöd av bemyndigandet fått 8 000 000 aktier.",
		"f.d. before title": "Teckning har skett av bolagets f.d. VD med stöd av bemyndigandet om 8 000 000 aktier.",
		"f.d. after number": "Med stöd av bemyndigandet får 8 000 000 aktier tecknas av f.d. anställda i koncernen.",
		"inkl.":             "Emissionen sker med stöd av bemyndigandet, inkl. 8 000 000 aktier.",
		"kl.":               "Styrelsen har med stöd av bemyndigandet beslutat kl. 08.00 om 8 000 000 aktier.",
		"resp.":             "Med stöd av bemyndigandet får Anna resp. Bertil Testsson teckna 8 000 000 aktier.",
		"max.":              "Styrelsen får med stöd av bemyndigandet emittera max. 8 000 000 aktier.",
		"initial":           "Bemyndigandet utnyttjas så att Anna M. Svensson får teckna 8 000 000 aktier.",
		"non-ASCII initial": "Bemyndigandet utnyttjas så att Per Å. Testsson får teckna 8 000 000 aktier.",
		"two initials":      "Bemyndigandet utnyttjas så att J. A. Testsson får teckna 8 000 000 aktier.",
	} {
		t.Run(name, func(t *testing.T) {
			wantSentences(t, capitalExcerpts(t, capitalBody(sentence), nil), sentence)
		})
	}
}

func TestCapitalQuotesAlreadyQuoted(t *testing.T) {
	const (
		sentence = "Bemyndigandet utnyttjas för att ge ut 8 000 000 nya aktier."
		other    = "Genom emissionen blir antalet aktier 95 527 382 stycken."
	)
	body := capitalBody(sentence, other)
	for _, c := range []struct {
		name string
		have []string
		want []string
	}{
		{"nothing quoted", []string{}, []string{sentence, other}},
		{"same sentence", []string{sentence}, []string{other}},
		{"inside a longer quote", []string{beforeCapital + " " + sentence}, []string{other}},
		{"other whitespace", []string{"Bemyndigandet  utnyttjas för att\nge ut 8 000 000\tnya aktier."}, []string{other}},
		// The quote is inside the sentence, not the sentence inside the quote.
		{"only a part quoted", []string{"Bemyndigandet utnyttjas för att ge ut"}, []string{sentence, other}},
		{"both quoted", []string{sentence, other}, []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantSentences(t, capitalExcerpts(t, body, c.have), c.want...)
		})
	}
}

func TestCapitalQuotesLongSentence(t *testing.T) {
	const phrase = "med stöd av bemyndigandet beslutat om 8 000 000 aktier"
	// About 440 characters without a period or a keyword.
	filler := strings.Repeat("och överväganden kring åtgärder ", 14)
	for name, sentence := range map[string]string{
		"middle": "Styrelsen har " + filler + phrase + " " + filler + "enligt planen.",
		"start":  "Styrelsen har " + phrase + " " + filler + filler + "enligt planen.",
		"end":    "Styrelsen har " + filler + filler + phrase + ".",
	} {
		t.Run(name, func(t *testing.T) {
			got := capitalExcerpts(t, capitalBody(sentence), nil)
			if len(got) != 1 || !strings.Contains(got[0], phrase) {
				t.Errorf("got %q, want one excerpt with %q", got, phrase)
			}
		})
	}

	// sized is a matching sentence of exactly n characters.
	sized := func(n int) string {
		const head = "Med stöd av bemyndigandet ges 8 000 000 aktier ut "
		return head + strings.Repeat("å", n-utf8.RuneCountInString(head)-1) + "."
	}
	t.Run("400 characters", func(t *testing.T) {
		s := sized(400)
		wantSentences(t, capitalExcerpts(t, capitalBody(s), nil), s)
	})
	t.Run("over 400 characters", func(t *testing.T) {
		got := capitalExcerpts(t, capitalBody(sized(402)), nil)
		if len(got) != 1 || !strings.Contains(got[0], "bemyndigandet ges 8 000 000 aktier") {
			t.Errorf("got %q", got)
		}
	})
	t.Run("number far from the keyword", func(t *testing.T) {
		got := capitalExcerpts(t, capitalBody("Bemyndigandet gäller "+filler+filler+"för 8 000 000 aktier."), nil)
		if len(got) > 1 {
			t.Errorf("got %q", got)
		}
	})
}

func TestCapitalQuotesAtMostFour(t *testing.T) {
	const (
		auth1  = "Det första bemyndigandet avser 10 000 000 aktier."
		auth2  = "Det andra bemyndigandet avser 20 000 000 aktier."
		auth3  = "Det tredje bemyndigandet avser 30 000 000 aktier."
		auth4  = "Det fjärde bemyndigandet avser 40 000 000 aktier."
		auth5  = "Det femte bemyndigandet avser 50 000 000 aktier."
		count1 = "Därefter är antalet aktier 87 527 382 stycken."
		count2 = "Senare är antalet aktier 95 527 382 stycken."
		count3 = "Slutligen är antalet aktier 96 000 000 stycken."
		count4 = "Efter registrering är antalet aktier 97 000 000 stycken."
		sub    = "I företrädesemissionen tecknades 21 881 845 aktier."
	)
	for _, c := range []struct {
		name      string
		sentences []string
		want      []string
	}{
		{"each kind, then text order", []string{auth1, auth2, auth3, auth4, count1, sub}, []string{auth1, auth2, count1, sub}},
		{"authorisation and subscription last", []string{count1, count2, count3, count4, sub, auth1}, []string{count1, count2, sub, auth1}},
		{"one kind", []string{auth1, auth2, auth3, auth4, auth5}, []string{auth1, auth2, auth3, auth4}},
		{"exactly four", []string{auth1, auth2, count1, sub}, []string{auth1, auth2, count1, sub}},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantSentences(t, capitalExcerpts(t, capitalBody(c.sentences...), nil), c.want...)
		})
	}

	t.Run("quoted sentences leave room", func(t *testing.T) {
		body := capitalBody(auth1, auth2, auth3, auth4, count1, sub)
		wantSentences(t, capitalExcerpts(t, body, []string{auth1, count1}), auth2, auth3, auth4, sub)
	})
}
