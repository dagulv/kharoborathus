package domain

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/dagulv/kharoborathus/internal/lib/query"
)

// Shared by raw_posts and discovery_posts.
const (
	StatusPending   = "pending"
	StatusAccepted  = "accepted"
	StatusRejected  = "rejected"
	StatusDuplicate = "duplicate"
	StatusFailed    = "failed"
	StatusMissing   = "missing"
)

type RawPost struct {
	ID         string     `json:"id"`
	SourceID   string     `json:"sourceId"`
	URL        string     `json:"url"`
	Lang       string     `json:"lang"`
	DomainID   string     `json:"domainId"`
	RawContent string     `json:"rawContent"` // Different types depending on type of source, e.g. HTML etc.
	Content    string     `json:"content"`
	Simhash    *int64     `json:"-"`      // NULL when the content has no words
	Status     string     `json:"status"` // pending | accepted | rejected | duplicate | failed | missing
	RetryCount int        `json:"retryCount"`
	CreatedAt  time.Time  `json:"createdAt"`
	FetchedAt  *time.Time `json:"fetchedAt"` // First time content arrived, NULL until then
	Urgency    *float64   `json:"urgency"`   // Jev's score, NULL when the check did not run
	RushedAt   *time.Time `json:"rushedAt"`  // When enrich claimed a peak slot, NULL if never
	Title      string     `json:"title"`
	Authors    []string   `json:"authors"`
	PostedAt   *time.Time `json:"postedAt"`
	// The original of a duplicate, nil otherwise. A duplicate from before the pointer existed may have none.
	DuplicateOf *string `json:"duplicateOf"`
	// The discovery_posts row this url came from, empty for sourced posts.
	DiscoveryPostID string `json:"discoveryPostId"`
	// The url after redirects, set by the fetch step and never stored.
	FinalURL string `json:"-"`
	// Passes the date window and quality check, for an admin resync of a rejected post. Never stored.
	Override bool `json:"-"`
}

// An admin's request to run a raw post through step 1 again.
type Resync struct {
	RawPostID string
	Override  bool
}

type PostSource struct {
	Trusted bool   `json:"trusted"`
	Status  string `json:"status"`
	Origin  string `json:"origin"` // OriginManual | OriginDiscovered
}

type Post struct {
	ID           string   `json:"id"`
	SourceID     string   `json:"sourceId"`
	URL          string   `json:"url"`
	Lang         string   `json:"lang"`
	DomainID     string   `json:"domainId"` // Used for icon/brand and link, resolved from url
	DomainURL    string   `json:"domainUrl"`
	Title        string   `json:"title"`
	ShortContent string   `json:"shortContent"`      // Plain text short content, llm summary of content
	Content      string   `json:"content,omitempty"` // Markdown content, left out of lists
	Tags         []string `json:"tags"`
	Entities     []string `json:"entities"` // Keys of enabled, active linked entities
	Events       []string `json:"events"`   // Ids of public events, by started_at
	// Raw posts that repeat this post's raw post.
	DuplicateCount int        `json:"duplicateCount"`
	PostedAt       *time.Time `json:"postedAt"`
	Authors        []string   `json:"authors"`
	CreatedAt      time.Time  `json:"createdAt"`
	FetchedAt      time.Time  `json:"fetchedAt"`
	Source         PostSource `json:"source"`
	Simhash        *int64     `json:"-"`
}

var ErrInvalidFilter = errors.New("invalid filter")

type PostFilter struct {
	query.Filter

	Tags       []string `query:"tag"`
	Categories []string `query:"category"`
	Entities   []string `query:"entity"`
	// One event id. Hidden and unknown events list nothing.
	Event string `query:"event"`
	// Entity links scored below this are ignored. Unscored legacy links always count.
	MinRelevance int
	// A keyset cursor: the id of the last post already seen. Only valid with the default order.
	After string `query:"after"`
}

type SourceDiscoveredByPost struct {
	SourceID string `json:"sourceId"`
	PostID   string `json:"postId"`
}

type DiscoverySearchQuery struct {
	ID               string          `json:"id"`
	NormalizedEntity string          `json:"normalizedEntity"`
	Action           string          `json:"action"`
	Query            string          `json:"query"`
	SearchedAt       *time.Time      `json:"searchedAt"`
	Result           json.RawMessage `json:"result"`
	CreatedAt        time.Time       `json:"createdAt"`
}

type DiscoverySearchQueryPost struct {
	QueryID string `json:"queryId"`
	PostID  string `json:"postId"`
}

type DiscoveryPost struct {
	ID                     string     `json:"id"`
	URL                    string     `json:"url"`
	FromPostID             string     `json:"fromPostId"`
	DiscoverySearchQueryID *string    `json:"discoverySearchQueryId"` // NULL for links found in a post, or once the query is deleted
	Status                 string     `json:"status"`                 // pending | accepted | rejected | duplicate | failed
	CreatedAt              time.Time  `json:"createdAt"`
	CheckedAt              *time.Time `json:"checkedAt"`
}

type DiscoveryRelatedPost struct {
	FromPostID string         `json:"fromPostId"`
	ToPostID   string         `json:"toPostId"`
	Relation   string         `json:"relation"` // discovered | duplicate_of | same_event | follows_up | translation_of
	Metadata   map[string]any `json:"metadata"`
	CreatedAt  time.Time      `json:"createdAt"`
}
