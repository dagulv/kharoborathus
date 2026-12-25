package market

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// QuoteWindow pairs adjusted closes for an instrument and benchmark at
// identical endpoints. Identity and provenance come from the data supplier.
type QuoteWindow struct {
	EventID    string    `json:"eventId"`
	EntityID   string    `json:"entityId"`
	Instrument string    `json:"instrument"`
	Benchmark  string    `json:"benchmark"`
	Source     string    `json:"source"`
	Before     time.Time `json:"before"`
	After      time.Time `json:"after"`
	StockStart float64   `json:"stockStart"`
	StockEnd   float64   `json:"stockEnd"`
	IndexStart float64   `json:"indexStart"`
	IndexEnd   float64   `json:"indexEnd"`
}

type Reaction struct {
	QuoteWindow
	StockReturn     float64 `json:"stockReturn"`
	BenchmarkReturn float64 `json:"benchmarkReturn"`
	AbnormalReturn  float64 `json:"abnormalReturn"`
}

func Measure(q QuoteWindow) (Reaction, error) {
	if uuid.Validate(q.EventID) != nil || uuid.Validate(q.EntityID) != nil || strings.TrimSpace(q.Instrument) == "" || strings.TrimSpace(q.Benchmark) == "" || strings.TrimSpace(q.Source) == "" || q.Before.IsZero() || !q.Before.Before(q.After) {
		return Reaction{}, errors.New("invalid identifiers, provenance or quote interval")
	}
	for _, v := range []float64{q.StockStart, q.StockEnd, q.IndexStart, q.IndexEnd} {
		if !(v > 0) || math.IsInf(v, 0) {
			return Reaction{}, errors.New("prices must be finite and positive")
		}
	}
	stock, index := q.StockEnd/q.StockStart-1, q.IndexEnd/q.IndexStart-1
	if math.IsInf(stock, 0) || math.IsInf(index, 0) {
		return Reaction{}, errors.New("invalid return")
	}
	return Reaction{q, stock, index, stock - index}, nil
}

// ImportReaction accepts one window per event. Replace a measurement only
// when it changes, and require a new investigation if the inputs differ.
func ImportReaction(ctx context.Context, db *pgxpool.Pool, input io.Reader) error {
	var q QuoteWindow
	dec := json.NewDecoder(input)
	dec.DisallowUnknownFields()
	if dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("expected one quote window")
	}
	r, err := Measure(q)
	if err != nil {
		return err
	}
	var matched bool
	err = db.QueryRow(ctx, `WITH target AS (
 SELECT event_id FROM market_events WHERE event_id=$1 AND evidence->>'entityId'=$2
 AND (evidence->>'startedAt')::timestamptz > $3 AND (evidence->>'startedAt')::timestamptz <= $4 FOR UPDATE
 ), changed AS (
 UPDATE market_events SET reaction=$5,finding=NULL,completed_at=NULL,lease=NULL,attempts=0,available_at=now()
 WHERE event_id IN (SELECT event_id FROM target) AND reaction IS DISTINCT FROM $5::jsonb
 ) SELECT EXISTS(SELECT FROM target)`, q.EventID, q.EntityID, q.Before, q.After, r).Scan(&matched)
	if err != nil {
		return err
	}
	if !matched {
		return errors.New("no matching market event, entity and time window")
	}
	return nil
}
