package domain

import (
	"encoding/json"
	"time"
)

const (
	ChangePost       = "post"
	ChangeEntity     = "entity"
	ChangePostEntity = "post_entity"
	ChangeSource     = "source"
	ChangeTag        = "tag"
	ChangeEvent      = "event"
	ChangeEventPost  = "event_post"
	ChangeDuplicate  = "duplicate"

	OpCreated = "created"
	OpUpdated = "updated"
	OpRemoved = "removed"

	OriginManual     = "manual"
	OriginDiscovered = "discovered"
)

type Change struct {
	ID   string          `json:"id"` // pos as text
	Kind string          `json:"kind"`
	Op   string          `json:"op"`
	At   time.Time       `json:"at"`
	Data json.RawMessage `json:"data"`
}
