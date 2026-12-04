package domain

import "time"

// Either side of an event's started_at.
const EventWindow = 7 * 24 * time.Hour
