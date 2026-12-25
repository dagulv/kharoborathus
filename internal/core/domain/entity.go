package domain

import (
	"time"

	"github.com/dagulv/kharoborathus/internal/lib/query"
)

// A link at or above it, or unscored, counts as relevant.
const RelevantThreshold = 50

const PersonKind = "person"

var EntityKinds = []string{"company", "organization", "technology", "product", "strategy", "concept", PersonKind}

type Entity struct {
	Key       string              `json:"key"`
	Name      string              `json:"name"`
	Kind      string              `json:"kind"`
	Status    string              `json:"status"` // proposed | active
	Enabled   bool                `json:"enabled"`
	Focus     bool                `json:"focus"`
	Terms     map[string][]string `json:"terms"` // lang to terms
	Tags      []string            `json:"tags"`
	Strength  int                 `json:"strength"` // Posts relevantly linked in the last 30 days, from any source
	CreatedAt time.Time           `json:"createdAt"`
}

// What the public API shows of an entity. Status, focus and enabled stay internal.
type PublicEntity struct {
	VerifiedIssuers []RegistryIssuer    `json:"verifiedIssuers,omitempty"`
	Edges           []EdgePreview       `json:"edges,omitzero"`
	ID              string              `json:"id"`
	Key             string              `json:"key"`
	Name            string              `json:"name"`
	Kind            string              `json:"kind"`
	Terms           map[string][]string `json:"terms"` // lang to terms
	Tags            []string            `json:"tags"`
	Strength        int                 `json:"strength"` // Posts relevantly linked in the last 30 days, from any source
}

// An entity a post was linked to.
type LinkedEntity struct {
	Key       string   `json:"key"`
	Status    string   `json:"status"`
	Focus     bool     `json:"focus"`
	Names     []string `json:"names"`     // Lowercased name and terms
	Aliases   []string `json:"aliases"`   // Alias keys
	Term      string   `json:"term"`      // The extracted term that grounded it in this post
	Relevance *int     `json:"relevance"` // The link's relevance, nil when unscored
}

func (l LinkedEntity) IsRelevant() bool {
	return Relevant(l.Relevance)
}

// Unscored links count as relevant.
func Relevant(relevance *int) bool {
	return relevance == nil || *relevance >= RelevantThreshold
}

type EntityFilter struct {
	query.Filter

	Kind     string `query:"kind"`
	Tag      string `query:"tag"`
	Category string `query:"category"`
}
