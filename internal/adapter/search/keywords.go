package discovery

import (
	"strings"
	"unicode/utf8"
)

const (
	maxTagKeys       = 300
	maxMentions      = 5
	maxMentionQuery  = 100
	maxMentionEntity = 80
	maxMentionAction = 30
)

type Mention struct {
	Entity string `json:"entity"`
	Action string `json:"action"`
	Query  string `json:"query"`
}

func groundMentions(mentions []Mention, article string) []Mention {
	text := strings.ToLower(article)
	seen := make(map[string]bool)
	out := make([]Mention, 0, len(mentions))

	for _, k := range mentions {
		k.Entity = collapse(k.Entity)
		k.Action = TagKey(k.Action)
		k.Query = collapse(k.Query)

		entity := strings.ToLower(k.Entity)
		query := strings.ToLower(k.Query)

		switch {
		case k.Entity == "" || k.Action == "" || k.Query == "":
			continue
		case utf8.RuneCountInString(k.Entity) > maxMentionEntity,
			utf8.RuneCountInString(k.Action) > maxMentionAction,
			utf8.RuneCountInString(k.Query) > maxMentionQuery:
			continue
		case !strings.Contains(text, entity) || !strings.Contains(query, entity):
			continue
		case seen[query]:
			continue
		}

		seen[query] = true
		out = append(out, k)

		if len(out) == maxMentions {
			break
		}
	}

	return out
}

func collapse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func TagKey(s string) string {
	return strings.NewReplacer(" ", "_", "-", "_").Replace(strings.ToLower(collapse(s)))
}
