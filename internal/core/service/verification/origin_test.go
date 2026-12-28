package verification

import (
	"strings"
	"testing"
)

func TestReference(t *testing.T) {
	const base = "https://issuer.example/"
	longest := base + strings.Repeat("a", 1000-len(base))
	for _, raw := range []string{"https://issuer.example", base + "releases?id=1", longest} {
		if !Reference(raw) {
			t.Error("rejected", raw)
		}
	}
	for _, raw := range []string{"", "http://issuer.example/", "https:///releases", "issuer.example/releases", "https://user@issuer.example/", base + "#top", base + "%zz", longest + "a"} {
		if Reference(raw) {
			t.Error("accepted", raw)
		}
	}
}

func TestOrigin(t *testing.T) {
	const origin = "https://issuer.example/releases"
	if !Origin(origin+"/issue", origin) {
		t.Fatal("canonical origin rejected")
	}
	for _, raw := range []string{origin + "/../fake", origin + "/%2e%2e/fake", origin + "/%252e%252e/fake", "https://issuer.example.evil/releases/fake", origin + "-other/fake"} {
		if Origin(raw, origin) {
			t.Fatal(raw)
		}
	}
}

func TestIssuerName(t *testing.T) {
	is := func(s string) bool { return IssuerName(s, "q_sales", "QBIM", "QBIM AB") }
	for _, s := range []string{"qbim", "qbim ab", "qbim aktiebolag", "Q Sales", "QBIM AB (publ)", "Qbim Aktiebolag (publ)", "QBIM (publ)"} {
		if !is(s) {
			t.Error("rejected", s)
		}
	}
	for _, s := range []string{"", "(publ)", "AB", "AB (publ)", "United Spaces", "q_sales", "Q Sales Aktiebolag", "QBIM Group AB", "QBIM Group AB (publ)", "QBIM Norge AS"} {
		if is(s) {
			t.Error("accepted", s)
		}
	}
	for _, x := range []struct{ s, name string }{
		{"Nederman Holding Aktiebolag (publ)", "Nederman Holding AB"},
		{"Nederman Holding AB", "Nederman Holding Aktiebolag"},
		{"Nederman Holding AB", "Nederman Holding AB (publ)"},
	} {
		if !IssuerName(x.s, "nederman", "NMAN", x.name) {
			t.Errorf("rejected %q for %q", x.s, x.name)
		}
	}
	// An issuer missing from the registry has no names.
	for _, s := range []string{"(publ)", "AB", "AB (publ)", "Aktiebolag"} {
		if IssuerName(s, "", "", "") {
			t.Errorf("accepted %q for an unknown issuer", s)
		}
	}
}
