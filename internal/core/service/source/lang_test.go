package source

import (
	"context"
	"log/slog"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func TestNormalizeLang(t *testing.T) {
	cases := map[string]string{"sv-SE": "sv", "en_us": "en", "EN": "en", " sv ": "sv", "": ""}

	for in, want := range cases {
		if got := normalizeLang(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

const englishArticle = `Volvo Cars has signed an agreement to buy the Northvolt battery plant in Gothenburg. The deal covers the site and around 300 employees, who will move over to the carmaker. The price is 1.2 billion kronor and it will be paid in cash when the deal closes in the fourth quarter. According to the company, the plant will be used to make battery cells for its coming electric models. The shares rose three percent in early trading.`

const norwegianArticle = `Equinor har inngått en avtale om å kjøpe en andel i et havvindprosjekt utenfor kysten av Polen. Selskapet sier at kjøpet styrker posisjonen i Østersjøen og gir økt kapasitet fra og med neste år. Prisen er ikke offentliggjort, men analytikere anslår at den ligger på flere milliarder kroner. Aksjen steg med to prosent i tidlig handel på Oslo Børs etter nyheten.`

func TestSetLang(t *testing.T) {
	cases := map[string]struct{ declared, content, want string }{
		"swedish declared en":      {"en", article, "sv"},
		"swedish undeclared":       {"", article, "sv"},
		"english undeclared":       {"", englishArticle, "en"},
		"english declared sv":      {"sv", englishArticle, "en"},
		"norwegian keeps declared": {"no", norwegianArticle, "no"},
		"too short keeps declared": {"de", "Volvo Cars", "de"},
	}

	for name, c := range cases {
		p, err := SetLang(context.Background(), slog.Default(), domain.RawPost{Lang: c.declared, Content: c.content})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if p.Lang != c.want {
			t.Errorf("%s: got %q, want %q", name, p.Lang, c.want)
		}
	}
}
