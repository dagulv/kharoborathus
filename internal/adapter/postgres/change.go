package postgres

import (
	"context"
	"fmt"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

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
