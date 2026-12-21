package domain

import (
	"time"

	"github.com/dagulv/kharoborathus/internal/lib/query"
)

// Either side of an event's started_at.
const EventWindow = 7 * 24 * time.Hour

// Counts and times are worked out when served. Sources count across posts and duplicates.
type Event struct {
	ID                 string      `json:"id"`
	EntityID           string      `json:"entityId"`
	Entity             string      `json:"entity"`
	Action             string      `json:"action"`
	StartedAt          time.Time   `json:"startedAt"`
	EarliestAt         time.Time   `json:"earliestAt"` // Can be before startedAt when an earlier post arrives late
	LatestAt           time.Time   `json:"latestAt"`
	PostCount          int         `json:"postCount"`
	DuplicateCount     int         `json:"duplicateCount"`
	SourceCount        int         `json:"sourceCount"`
	TrustedSourceCount int         `json:"trustedSourceCount"` // Trusted now, not when the post arrived
	FirstReport        EventReport `json:"firstReport"`
	// Mean of the posts' links to the entity, nil when none is scored. Duplicates have no vote.
	Sentiment *float64 `json:"sentiment"`
}

// The post or duplicate fetched first.
type EventReport struct {
	URL       string    `json:"url"`
	SourceID  string    `json:"sourceId"`
	DomainURL string    `json:"domainUrl"`
	FetchedAt time.Time `json:"fetchedAt"`
	Duplicate bool      `json:"duplicate"`
}

// A raw post repeating the raw post of PostID, the post in the event.
type EventDuplicate struct {
	ID        string     `json:"id"`
	PostID    string     `json:"postId"`
	URL       string     `json:"url"`
	SourceID  string     `json:"sourceId"`
	DomainURL string     `json:"domainUrl"`
	FetchedAt time.Time  `json:"fetchedAt"`
	Source    PostSource `json:"source"`
}

// Posts carry no content.
type EventDetail struct {
	Event
	Posts      []Post           `json:"posts"`
	Duplicates []EventDuplicate `json:"duplicates"`
}

type EventFilter struct {
	query.Filter

	Entity string `query:"entity"`
	Action string `query:"action"`
	// A keyset cursor: the id of the last event already seen.
	After string `query:"after"`
}
