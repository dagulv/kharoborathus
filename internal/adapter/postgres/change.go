package postgres

import (
	"context"
	"fmt"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

type ChangeStore struct {
	db *database.Database
}

func NewChangeStore(db *database.Database) ChangeStore {
	return ChangeStore{
		db: db,
	}
}

// Pending changes have a NULL pos and never match.
func (s *ChangeStore) ListChanges(ctx context.Context, after int64, limit int) ([]domain.Change, error) {
	rows, err := s.db.Query(ctx, `
		SELECT pos::text, kind, op, created_at, data
		FROM changes
		WHERE pos > $1
		ORDER BY pos
		LIMIT $2
		`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("err query changes after %d: %w", after, err)
	}

	changes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c domain.Change, err error) {
		err = row.Scan(&c.ID, &c.Kind, &c.Op, &c.At, &c.Data)
		return
	})
	if err != nil {
		return nil, fmt.Errorf("err scan changes after %d: %w", after, err)
	}

	return changes, nil
}

// record inserts a pending change. The changes_flush trigger gives it its position and snapshot at commit.
func record(ctx context.Context, tx pgx.Tx, kind, op, ref string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO changes (kind, op, ref) VALUES ($1, $2, $3)`, kind, op, ref); err != nil {
		return fmt.Errorf("err record %s %s %s: %w", kind, op, ref, err)
	}

	return nil
}

// recordRemoved snapshots the row now, so call it before the delete.
func recordRemoved(ctx context.Context, tx pgx.Tx, kind, ref string, extra map[string]any) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO changes (kind, op, ref, data)
		VALUES ($1, $2, $3, change_data($1, $3) || COALESCE($4::jsonb, '{}'))
		`, kind, domain.OpRemoved, ref, extra); err != nil {
		return fmt.Errorf("err record %s removed %s: %w", kind, ref, err)
	}

	return nil
}
