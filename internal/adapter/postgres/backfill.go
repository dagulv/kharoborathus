package postgres

import (
	"context"
	"errors"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/jackc/pgx/v5"
)

func (s *SourceStore) QueueBackfill(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO backfill_jobs(source_id) VALUES($1) ON CONFLICT DO NOTHING`, id)
	return err
}

// The session lock covers one adapter, never a transaction across HTTP calls.
// A process exit releases the lock. The next reader starts on the last saved cursor.
func (s *SourceStore) Backfill(ctx context.Context, adapter string, read func(domain.Source, port.Archive) error) (bool, error) {
	return s.db.Exclusive(ctx, "archive/"+adapter, func() (bool, error) {
		var id string
		var a port.Archive
		err := s.db.QueryRow(ctx, `
		SELECT j.source_id,j.page,j.next_url FROM backfill_jobs j JOIN sources s ON s.id=j.source_id
		WHERE s.adapter=$1 AND s.enabled AND s.status='active' AND s.deleted_at IS NULL AND j.ready_at<=now()
		ORDER BY j.ready_at LIMIT 1`, adapter).Scan(&id, &a.Page, &a.NextURL)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		source, err := s.GetSource(ctx, id)
		if err != nil {
			return false, err
		}
		finished := false
		a.Save = func(items []domain.RawPost, page int, url string) error {
			return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
				// A source can be disabled while the archive is being read.
				var eligible bool
				if err := tx.QueryRow(ctx, `SELECT enabled AND status='active' AND deleted_at IS NULL FROM sources WHERE id=$1 FOR SHARE`, id).Scan(&eligible); err != nil {
					return err
				}
				if !eligible {
					return errors.New("paused inactive archive")
				}
				for _, p := range items {
					p.SourceID = id
					if p.Lang == "" {
						p.Lang = source.Lang
					}
					if _, _, err := enqueue(ctx, tx, p); err != nil {
						return err
					}
				}
				if page == 0 {
					finished = true
					_, err := tx.Exec(ctx, `DELETE FROM backfill_jobs WHERE source_id=$1`, id)
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE backfill_jobs SET page=$2,next_url=$3,last_error=NULL WHERE source_id=$1`, id, page, url)
				return err
			})
		}
		err = read(source, a)
		if finished && err == nil {
			return true, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err != nil && !(errors.Is(err, port.ErrNoArchive) && a.Page == 1) {
			_, saveErr := s.db.Exec(ctx, `UPDATE backfill_jobs SET last_error=$2,ready_at=now()+interval '10 minutes' WHERE source_id=$1`, id, err.Error())
			return true, errors.Join(err, saveErr)
		}
		_, err = s.db.Exec(ctx, `DELETE FROM backfill_jobs WHERE source_id=$1`, id)
		return true, err
	})
}
