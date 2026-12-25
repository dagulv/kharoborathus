// Package market maintains the event projection and its durable research queue.
package market

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/coreapi"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	if dsn == "" {
		return nil, errors.New("set MARKET_DATABASE_URL to a dedicated database")
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(ctx, schema); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type Evidence struct {
	Reaction *Reaction `json:"reaction,omitempty"`
	domain.Event
	Posts []Report `json:"posts"`
}
type Report struct {
	ID       string    `json:"id"`
	SourceID string    `json:"sourceId"`
	URL      string    `json:"url"`
	Trusted  bool      `json:"trusted"`
	At       time.Time `json:"at"`
	Title    string    `json:"title"`
	Summary  string    `json:"summary"`
}

func collect(d domain.EventDetail) Evidence {
	e := Evidence{Event: d.Event}
	for _, p := range d.Posts {
		at := p.FetchedAt
		if p.PostedAt != nil {
			at = *p.PostedAt
		}
		e.Posts = append(e.Posts, Report{p.ID, p.SourceID, p.URL, p.Source.Trusted, at, p.Title, p.ShortContent})
		if len(e.Posts) == 12 {
			break
		}
	}
	return e
}

func affected(page coreapi.Page, after int64) (map[string]int64, int64, error) {
	ids := map[string]int64{}
	for _, c := range page.Changes {
		n, err := strconv.ParseInt(c.ID, 10, 64)
		if err != nil || n <= after {
			return nil, 0, errors.New("non-increasing change id")
		}
		after = n
		if c.Kind != domain.ChangeEvent && c.Kind != domain.ChangeEventPost {
			continue
		}
		var row struct{ ID, EventID string }
		if err = json.Unmarshal(c.Data, &row); err != nil {
			return nil, 0, err
		}
		if c.Kind == domain.ChangeEventPost {
			row.ID = row.EventID
		}
		if uuid.Validate(row.ID) != nil {
			return nil, 0, fmt.Errorf("invalid event at change %d", n)
		}
		ids[row.ID] = n
	}
	if page.Cursor != strconv.FormatInt(after, 10) {
		return nil, 0, errors.New("inconsistent feed cursor")
	}
	return ids, after, nil
}

// Sync fetches outside the transaction. Only the reader still at the original
// cursor may commit, and it publishes the whole page or none of it.
func Sync(ctx context.Context, db *pgxpool.Pool, api coreapi.Client) (int, error) {
	var pos int64
	if err := db.QueryRow(ctx, "SELECT pos FROM market_cursor").Scan(&pos); err != nil {
		return 0, err
	}
	page, err := api.Changes(ctx, strconv.FormatInt(pos, 10))
	if err != nil {
		return 0, err
	}
	ids, next, err := affected(page, pos)
	if err != nil || next == pos {
		return 0, err
	}
	// A correction or a duplicate can change the evidence without changing
	// membership. Match only snapshots already in the projection.
	rows, err := db.Query(ctx, `WITH changed AS (
 SELECT (item->>'id')::bigint AS pos,item->>'kind' AS kind,
 CASE WHEN item->>'kind'='duplicate' THEN item->'data'->>'postId' ELSE item->'data'->>'id' END AS ref
 FROM jsonb_array_elements($1::jsonb) item
 )
 SELECT event_id::text,max(pos) FROM changed JOIN market_events ON
 (kind IN ('post','duplicate') AND evidence->'posts' @> jsonb_build_array(jsonb_build_object('id',ref)))
 OR (kind='entity' AND evidence->>'entityId'=ref)
 GROUP BY event_id`, page.Changes)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var rev int64
		if err = rows.Scan(&id, &rev); err != nil {
			return 0, err
		}
		ids[id] = max(ids[id], rev)
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	updates := map[string]Evidence{}
	for id := range ids {
		d, err := api.Event(ctx, id)
		if errors.Is(err, coreapi.ErrMissing) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if len(d.Posts) > 0 {
			updates[id] = collect(d)
		}
	}
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE market_cursor SET pos=$1 WHERE pos=$2", next, pos)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		for id, rev := range ids {
			if e, ok := updates[id]; ok {
				_, err = tx.Exec(ctx, `INSERT INTO market_events(event_id,entity,revision,evidence) VALUES($1,$2,$3,$4)
 ON CONFLICT(event_id) DO UPDATE SET entity=excluded.entity,revision=excluded.revision,
 reaction=CASE WHEN market_events.evidence->'entityId'=excluded.evidence->'entityId' AND market_events.evidence->'startedAt'=excluded.evidence->'startedAt' THEN market_events.reaction END,
 evidence=excluded.evidence,finding=NULL,completed_at=NULL,attempts=0,available_at=now(),lease=NULL
 WHERE market_events.evidence IS DISTINCT FROM excluded.evidence`, id, e.Entity, rev, e)
			} else {
				_, err = tx.Exec(ctx, "DELETE FROM market_events WHERE event_id=$1", id)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	return len(page.Changes), err
}

type Job struct {
	Evidence Evidence
	Revision int64
	Lease    uuid.UUID
}

var ErrIdle = errors.New("no eligible work or daily cap reached")

func Claim(ctx context.Context, db *pgxpool.Pool, entity string, limit int) (Job, error) {
	var j Job
	j.Lease = uuid.New()
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE market_events SET lease=$2, attempts=attempts+1,available_at=now()+interval '10 minutes'
 WHERE event_id=(SELECT event_id FROM market_events WHERE entity=$1 AND finding IS NULL AND attempts<3 AND available_at<=now()
 ORDER BY revision DESC LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING revision,evidence,reaction`, entity, j.Lease).Scan(&j.Revision, &j.Evidence, &j.Evidence.Reaction)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrIdle
		}
		if err != nil {
			return err
		}
		return reserveLaunch(ctx, tx, limit)
	})
	return j, err
}

func Complete(ctx context.Context, db *pgxpool.Pool, j Job, finding any) error {
	tag, err := db.Exec(ctx, `UPDATE market_events SET finding=$4, completed_at=now(),lease=NULL
 WHERE event_id=$1 AND revision=$2 AND lease=$3 AND available_at>now()`, j.Evidence.ID, j.Revision, j.Lease, finding)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("expired or superseded research claim")
	}
	return nil
}

// ReserveLaunch shares the event worker's UTC allowance with standalone research.
func ReserveLaunch(ctx context.Context, db *pgxpool.Pool, limit int) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return reserveLaunch(ctx, tx, limit) })
}

func reserveLaunch(ctx context.Context, db pgx.Tx, limit int) error {
	if limit < 1 {
		return ErrIdle
	}
	tag, err := db.Exec(ctx, `INSERT INTO market_runs(day,launches) VALUES((now() AT TIME ZONE 'UTC')::date,1)
 ON CONFLICT(day) DO UPDATE SET launches=market_runs.launches+1 WHERE market_runs.launches<$1`, limit)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdle
	}
	return nil
}
