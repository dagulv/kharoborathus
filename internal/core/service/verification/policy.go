// Package verification classifies exact, attributable statements. Identity and
// source checks are separate prerequisites, enforced by the Core transaction.
package verification

import (
	"regexp"
	"strings"
)

const Version = "issuer-v3"

const hedges = "may|might|plans?|intends?|will|could|kan|avser|planerar|ska|skall|if|rykte|rumour"

var denial = regexp.MustCompile("(?i)\\b(never|no longer|not|denies|inte|aldrig|förnekar|ingen|ej)\\b")
var speculative = regexp.MustCompile("(?i)\\b(" + hedges + "|om)\\b")

func Role(role, issuer, other, quote, body string) string {
	var verbs []string
	switch role {
	case "partners_with":
		verbs = []string{"samarbetar med", "har ingått ett samarbete med", "partners with", "has partnered with", "collaborates with"}
	case "issuing_agent_for":
		verbs = []string{"är emissionsinstitut för", "is issuing agent for", "is the issuing agent for"}
	case "certified_adviser_for":
		verbs = []string{"är certified adviser för", "is certified adviser for", "is the certified adviser for", "is certified advisor for"}
	case "employed_by":
		verbs = []string{"är vd för", "is ceo of", "is the ceo of"}
	default:
		return "rejected"
	}
	if quote == "" || !strings.Contains(body, quote) || !strings.Contains(quote, other) {
		return "rejected"
	}
	if v := label(role, issuer, other, quote, body); v != "" {
		return v
	}
	// Never approve a fragment cut out of a denial, forecast or attributed rumour.
	i := strings.Index(body, quote)
	start := strings.LastIndexAny(body[:i], ".!?\n") + 1
	end := i + len(quote)
	if !strings.HasSuffix(quote, ".") {
		if n := strings.IndexAny(body[end:], ".!?\n"); n >= 0 {
			end += n
		} else {
			end = len(body)
		}
	}
	norm := func(s string) string {
		return strings.ToLower(strings.Join(strings.Fields(strings.Trim(s, " .\n\t")), " "))
	}
	sentence := norm(body[start:end])
	if denial.MatchString(sentence) {
		return "denied"
	}
	if speculative.MatchString(sentence) {
		return "rejected"
	}
	if sentence != norm(quote) || strings.Count(body, quote) != 1 {
		return "ambiguous"
	}
	for _, v := range verbs {
		if sentence == norm(other+" "+v+" "+issuer) || role == "partners_with" && sentence == norm(issuer+" "+v+" "+other) {
			return "verified"
		}
	}
	return "ambiguous"
}
