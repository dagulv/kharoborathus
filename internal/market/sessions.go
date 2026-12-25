package market

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var Conflict = errors.New("session conflict")

type Sessions struct{ DB *pgxpool.Pool }
type Session struct {
	ID                         string          `json:"id"`
	State                      string          `json:"state"`
	Phase                      string          `json:"phase"`
	Reason                     string          `json:"reason,omitempty"`
	Created                    time.Time       `json:"created"`
	Updated                    time.Time       `json:"updated"`
	Launched                   bool            `json:"reserved"`
	Manifest                   string          `json:"manifest,omitempty"`
	Request, Profile, Progress json.RawMessage `json:"-"`
	Hash, ProfileHash, Owner   string          `json:"-"`
	Generation                 int64           `json:"-"`
}
type Artifact struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Digest string `json:"sha256"`
	Size   int    `json:"size"`
	Bytes  []byte `json:"-"`
}

const columns = "id,state,phase,reason,created_at,updated_at,launched,coalesce(manifest,''),request,profile,progress,request_hash,profile_hash,coalesce(owner::text,''),generation"

func session(r pgx.Row) (s Session, err error) {
	err = r.Scan(&s.ID, &s.State, &s.Phase, &s.Reason, &s.Created, &s.Updated, &s.Launched, &s.Manifest, &s.Request, &s.Profile, &s.Progress, &s.Hash, &s.ProfileHash, &s.Owner, &s.Generation)
	return
}
func (q Sessions) Get(ctx context.Context, id string) (Session, error) {
	return session(q.DB.QueryRow(ctx, "SELECT "+columns+" FROM research_sessions WHERE id=$1", id))
}
func (q Sessions) Lookup(ctx context.Context, key, hash string) (Session, error) {
	s, e := session(q.DB.QueryRow(ctx, "SELECT "+columns+" FROM research_sessions WHERE request_key=$1", key))
	if e == nil && s.Hash != hash {
		return s, Conflict
	}
	return s, e
}
func audit(ctx context.Context, t pgx.Tx, id string) error {
	_, e := t.Exec(ctx, "INSERT INTO research_events(session_id,state,phase,reason) SELECT id,state,phase,reason FROM research_sessions WHERE id=$1", id)
	return e
}
func (q Sessions) Submit(ctx context.Context, key, hash, profileHash string, request, profile any) (s Session, e error) {
	e = pgx.BeginFunc(ctx, q.DB, func(t pgx.Tx) error {
		var err error
		s, err = session(t.QueryRow(ctx, "INSERT INTO research_sessions(request_key,request_hash,profile_hash,request,profile) VALUES($1,$2,$3,$4,$5) ON CONFLICT(request_key) DO NOTHING RETURNING "+columns, key, hash, profileHash, request, profile))
		if errors.Is(err, pgx.ErrNoRows) {
			s, err = session(t.QueryRow(ctx, "SELECT "+columns+" FROM research_sessions WHERE request_key=$1", key))
			if err == nil && s.Hash != hash {
				return Conflict
			}
			return err
		}
		if err != nil {
			return err
		}
		return audit(ctx, t, s.ID)
	})
	return
}
func (q Sessions) Claim(ctx context.Context) (s Session, e error) {
	e = pgx.BeginFunc(ctx, q.DB, func(t pgx.Tx) error {
		var err error
		s, err = session(t.QueryRow(ctx, `UPDATE research_sessions SET state=CASE WHEN state='cancelling' THEN state ELSE 'running' END,
 updated_at=now(),owner=$1,generation=generation+1,lease_until=now()+interval '60 seconds'
 WHERE id=(SELECT id FROM research_sessions WHERE state IN ('queued','running','waiting','cancelling')
 AND due<=now() AND (lease_until IS NULL OR lease_until<now()) ORDER BY due FOR UPDATE SKIP LOCKED LIMIT 1)
 RETURNING `+columns, uuid.NewString()))
		if err != nil {
			return err
		}
		if _, err = t.Exec(ctx, `INSERT INTO research_steps(session_id,generation,phase,input_hash) SELECT id,generation,phase,encode(sha256(convert_to(progress::text||request_hash||profile_hash,'UTF8')),'hex') FROM research_sessions WHERE id=$1`, s.ID); err != nil {
			return err
		}
		return audit(ctx, t, s.ID)
	})
	return
}

const fence = " id=$1 AND owner=$2 AND generation=$3 AND lease_until>now() "

func (q Sessions) Renew(ctx context.Context, s Session) error {
	tag, e := q.DB.Exec(ctx, "UPDATE research_sessions SET lease_until=now()+interval '60 seconds' WHERE "+fence+" AND state='running'", s.ID, s.Owner, s.Generation)
	if e == nil && tag.RowsAffected() != 1 {
		return Conflict
	}
	return e
}
func (q Sessions) Reserve(ctx context.Context, s Session, limit int) error {
	return pgx.BeginFunc(ctx, q.DB, func(t pgx.Tx) error {
		tag, e := t.Exec(ctx, "UPDATE research_sessions SET launched=true WHERE "+fence+" AND state='running' AND NOT launched", s.ID, s.Owner, s.Generation)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return Conflict
		}
		return reserveLaunch(ctx, t, limit)
	})
}
func (q Sessions) Control(ctx context.Context, id, op string) error {
	return pgx.BeginFunc(ctx, q.DB, func(t pgx.Tx) error {
		s, e := session(t.QueryRow(ctx, "SELECT "+columns+" FROM research_sessions WHERE id=$1 FOR UPDATE", id))
		if e != nil {
			return e
		}
		state := "queued"
		switch op {
		case "cancel":
			switch s.State {
			case "cancelled", "cancelling":
				return nil
			case "succeeded", "failed":
				return Conflict
			case "running":
				state = "cancelling"
			default:
				state = "cancelled"
			}
		case "resume":
			if s.State != "blocked" || s.Reason == "launch_unknown" {
				return Conflict
			}
		default:
			return Conflict
		}
		if _, e = t.Exec(ctx, "UPDATE research_sessions SET state=$2,reason='',updated_at=now(),due=now() WHERE id=$1", id, state); e != nil {
			return e
		}
		return audit(ctx, t, id)
	})
}
func (q Sessions) Save(ctx context.Context, s Session, progress any, wait time.Duration, stage []Artifact, published string) error {
	return pgx.BeginFunc(ctx, q.DB, func(t pgx.Tx) error {
		var current string
		if e := t.QueryRow(ctx, "SELECT state FROM research_sessions WHERE "+fence+" FOR UPDATE", s.ID, s.Owner, s.Generation).Scan(&current); e != nil {
			return e
		}
		if current == "cancelling" {
			s.State = "cancelled"
			s.Manifest = ""
			stage = nil
			published = ""
		}
		for _, a := range stage {
			if _, e := t.Exec(ctx, "INSERT INTO research_artifacts(session_id,id,kind,digest,size,staged) VALUES($1,$2,$3,$4,$5,$6)", s.ID, a.ID, a.Kind, a.Digest, a.Size, a.Bytes); e != nil {
				return e
			}
		}
		if published != "" {
			if _, e := t.Exec(ctx, "UPDATE research_artifacts SET staged=NULL WHERE session_id=$1 AND id=$2", s.ID, published); e != nil {
				return e
			}
		}
		if _, e := t.Exec(ctx, `UPDATE research_sessions SET state=$2,phase=$3,reason=$4,progress=$5,due=now()+$6*interval '1 second',updated_at=now(),owner=NULL,lease_until=NULL,manifest=nullif($7,'') WHERE id=$1`, s.ID, s.State, s.Phase, s.Reason, progress, wait.Seconds(), s.Manifest); e != nil {
			return e
		}
		if _, e := t.Exec(ctx, "UPDATE research_steps SET completed=now() WHERE session_id=$1 AND generation=$2", s.ID, s.Generation); e != nil {
			return e
		}
		return audit(ctx, t, s.ID)
	})
}
func (q Sessions) Artifacts(ctx context.Context, id string, pending bool) ([]Artifact, error) {
	rows, e := q.DB.Query(ctx, `SELECT id,kind,digest,size,staged FROM research_artifacts WHERE session_id=$1 AND (staged IS NOT NULL)=$2 ORDER BY id`, id, pending)
	if e != nil {
		return nil, e
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Artifact])
}
