package source

import (
	"context"
	"log/slog"
	"strings"
	"unicode"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

// tag_terms and the posts text search only recognise bare codes like sv and en.
func normalizeLang(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if i := strings.IndexAny(lang, "-_"); i >= 0 {
		lang = lang[:i]
	}

	return lang
}

// Function words common in one language and rare in the other, and in Danish and Norwegian.
var stopwords = map[string]map[string]bool{
	"sv": set("och", "att", "är", "inte", "jag", "ett", "för", "också", "eller", "från", "hade", "när", "vad", "sig"),
	"en": set("the", "and", "of", "to", "is", "that", "in", "it", "for", "with", "was", "are", "this", "be", "not", "as", "have", "on"),
}

// Below this share of stopwords the text is too short or in another language.
const minStopwordShare = 0.05

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}

	return m
}

// Many sites declare a theme default like en-US whatever they publish, so the content wins when it is clearly sv or en.
func SetLang(_ context.Context, _ *slog.Logger, p domain.RawPost) (domain.RawPost, error) {
	words := strings.FieldsFunc(strings.ToLower(linkTarget.ReplaceAllString(p.Content, "]")), func(r rune) bool {
		return !unicode.IsLetter(r)
	})

	if len(words) == 0 {
		return p, nil
	}

	best, hits := "", 0

	for lang, sw := range stopwords {
		n := 0
		for _, w := range words {
			if sw[w] {
				n++
			}
		}

		if n > hits {
			best, hits = lang, n
		}
	}

	if float64(hits)/float64(len(words)) < minStopwordShare {
		return p, nil
	}

	p.Lang = best

	return p, nil
}
