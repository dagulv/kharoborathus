package verification

import (
	"net/url"
	"path"
	"strings"
)

func Reference(s string) bool {
	u, err := url.Parse(s)
	return err == nil && len(s) <= 1000 && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

func IssuerName(s, company, ticker, name string) bool {
	s, ticker = issuerForm(s), issuerForm(ticker)
	return s != "" && (s == ticker || s == ticker+" ab" || s == issuerForm(name) || s == issuerForm(strings.ReplaceAll(company, "_", " ")))
}

func issuerForm(s string) string {
	s = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(s), "(publ)"))
	if base, ok := strings.CutSuffix(s, " aktiebolag"); ok {
		return base + " ab"
	}
	return s
}

// Only canonical paths under the registered publisher prefix are eligible.
func Origin(raw, origin string) bool {
	u, err := url.Parse(raw)
	if err != nil || !Reference(raw) || !strings.HasPrefix(raw, origin+"/") || strings.Contains(u.Path, "\\") || strings.Contains(u.Path, "%") {
		return false
	}
	return path.Clean(u.Path) == strings.TrimSuffix(u.Path, "/")
}
