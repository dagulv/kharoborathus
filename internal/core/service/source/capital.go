package source

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxQuote         = 400
	maxCapitalQuotes = 4
)

var (
	// Authorisation, share count and subscription.
	capitalKinds = []*regexp.Regexp{
		regexp.MustCompile(`(?i)bemyndiga|authori[sz]`),
		regexp.MustCompile(`(?i)antalet aktier|antal aktier|number of shares|utestående aktier|finns(?: det)? totalt [\d ]*\d aktier`),
		regexp.MustCompile(`(?i)tecknades|tecknats|subscribed`),
	}
	// A size that only counts for an authorisation.
	relativeNumber = regexp.MustCompile(`(?i)\b\d+(?:[.,]\d+)?(?: ?%| (?:procent|percent|miljoner|million)\b)`)
	// Five digits or more, written in groups.
	groupedNumber = regexp.MustCompile(`\b(?:\d{2,3}(?:[ .,]\d{3})+|\d(?:[ .,]\d{3}){2,})\b`)
	abbreviations = []string{"f.d.", "bl.a.", "t.ex.", "s.k.", "dvs.", "ca.", "nr.", "no.", "approx.", "inkl.", "kl.", "resp.", "max."}
)

// capitalQuotes picks sentences on authorisations and share counts that no quote in have covers.
func capitalQuotes(body string, have []string) []string {
	candidates := []string{}
	for _, s := range sentences(body) {
		q := capitalExcerpt(strings.TrimRight(s, ".!?"))
		covered := func(h string) bool { return strings.Contains(normalizeEvidence(h), q) }
		if utf8.RuneCountInString(q) < 20 || slices.ContainsFunc(have, covered) || slices.Contains(candidates, q) {
			continue
		}
		candidates = append(candidates, q)
	}

	picked := make([]bool, len(candidates))
	for _, kind := range capitalKinds {
		if i := slices.IndexFunc(candidates, kind.MatchString); i >= 0 {
			picked[i] = true
		}
	}
	count := 0
	for _, p := range picked {
		if p {
			count++
		}
	}
	quotes := []string{}
	for i, q := range candidates {
		if !picked[i] {
			if count >= maxCapitalQuotes {
				continue
			}
			count++
		}
		quotes = append(quotes, q)
	}
	return quotes
}

// A period before a lower-case word, after a listed abbreviation or after an
// initial ends nothing.
func sentences(body string) []string {
	out := []string{}
	start := 0
	for i := 0; i+1 < len(body); i++ {
		if !strings.ContainsRune(".!?", rune(body[i])) || body[i+1] != ' ' {
			continue
		}
		next, _ := utf8.DecodeRuneInString(body[i+2:])
		word := body[strings.LastIndexByte(body[:i], ' ')+1 : i+1]
		first, size := utf8.DecodeRuneInString(word)
		initial := body[i] == '.' && unicode.IsUpper(first) && size == len(word)-1
		if unicode.IsLower(next) || initial || slices.Contains(abbreviations, strings.ToLower(word)) {
			continue
		}
		out = append(out, body[start:i+1])
		start = i + 2
	}
	return append(out, body[min(start, len(body)):])
}

// capitalExcerpt returns the sentence, or the words around the closest keyword
// and number when it is too long. Empty means it does not qualify.
func capitalExcerpt(s string) string {
	lo, hi := -1, -1
	numbers := groupedNumber.FindAllStringIndex(s, -1)
	for kindIndex, kind := range capitalKinds {
		sizes := numbers
		if kindIndex == 0 {
			sizes = slices.Concat(numbers, relativeNumber.FindAllStringIndex(s, -1))
		}
		for _, k := range kind.FindAllStringIndex(s, -1) {
			for _, n := range sizes {
				from, to := min(k[0], n[0]), max(k[1], n[1])
				if lo < 0 || to-from < hi-lo {
					lo, hi = from, to
				}
			}
		}
	}
	if lo < 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxQuote {
		return s
	}

	words := strings.Split(s, " ")
	i, j := strings.Count(s[:lo], " "), strings.Count(s[:hi], " ")
	size := utf8.RuneCountInString(strings.Join(words[i:j+1], " "))
	if size > maxQuote {
		return ""
	}
	fits := func(word string) bool {
		n := utf8.RuneCountInString(word) + 1
		if size+n > maxQuote {
			return false
		}
		size += n
		return true
	}
	for grew := true; grew; {
		grew = false
		if i > 0 && fits(words[i-1]) {
			i, grew = i-1, true
		}
		if j+1 < len(words) && fits(words[j+1]) {
			j, grew = j+1, true
		}
	}
	return strings.Join(words[i:j+1], " ")
}
