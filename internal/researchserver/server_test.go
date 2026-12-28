package researchserver

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func TestPrivateProfile(t *testing.T) {
	base := inputWork(t).p
	before := struct {
		Company, Ticker, ISIN, Lang              string
		Instrument                               int64
		Queries                                  []string
		AllowDiscovery, AllowDraft, AllowHistory bool
		Case                                     map[string]any
	}{Company: base.Company, Ticker: base.Ticker, ISIN: base.ISIN, Instrument: base.Instrument}
	hash := domain.CaseHash(base)
	if hash != domain.CaseHash(before) {
		t.Error("profile without private names changed its hash")
	}
	one, two := domain.CaseHash(withPrivate(t, base, "Eva Ek")), domain.CaseHash(withPrivate(t, base, "Eva Ek", "Olle Lind"))
	if one == hash || two == hash || one == two {
		t.Error("changed private names kept the profile hash")
	}

	var many []string
	for i := range 51 {
		many = append(many, fmt.Sprintf("Vidar Testberg %d", i))
	}
	for name, private := range map[string][]string{
		"no names":            {},
		"two bytes":           {"Ek", "Ö"},
		"150 bytes":           {strings.Repeat("é", 75)},
		"150 bytes and space": {"  " + strings.Repeat("e", 150) + "  "},
		"50 names":            many[:50],
		"issuer in the name":  {"Eva Qbim"},
	} {
		if _, err := Profiles([]Profile{withPrivate(t, base, private...)}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, private := range map[string][]string{
		"empty":                {"Vidar Testberg", ""},
		"blank":                {"Vidar Testberg", " \t "},
		"one byte":             {"Vidar Testberg", " E "},
		"151 bytes":            {"Vidar Testberg", strings.Repeat("e", 151)},
		"76 characters":        {"Vidar Testberg", strings.Repeat("é", 76)},
		"51 names":             many,
		"ticker":               {"Vidar Testberg", "qbim"},
		"issuer":               {"Vidar Testberg", " Qbim AB "},
		"issuer's long name":   {"Vidar Testberg", "Qbim Aktiebolag"},
		"issuer's public name": {"Vidar Testberg", "QBIM AB (publ)"},
	} {
		_, err := Profiles([]Profile{withPrivate(t, base, private...)})
		if !errors.Is(err, Invalid) {
			t.Errorf("%s: error %v, want %v", name, err, Invalid)
			continue
		}
		// researchd logs the error.
		if strings.Contains(err.Error(), "Testberg") {
			t.Errorf("%s: private name in the error %q", name, err)
		}
	}
}
