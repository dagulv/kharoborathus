package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// SetCaseOrigin accepts only curated attributions. Empty publisher and group retire one.
func SetCaseOrigin(ctx context.Context, tx pgx.Tx, scope, id, publisher, group, source string) error {
	if (scope != "post" && scope != "source") || (publisher == "") != (group == "") || strings.TrimSpace(source) == "" {
		return errors.New("invalid case origin")
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT CASE WHEN $1::text='post' THEN EXISTS(SELECT FROM posts WHERE id=$2)
 ELSE EXISTS(SELECT FROM sources WHERE id=$2) END`, scope, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return pgx.ErrNoRows
	}
	if _, err := tx.Exec(ctx, `UPDATE case_origins SET retired_at=clock_timestamp() WHERE scope=$1 AND subject=$2 AND retired_at IS NULL`, scope, id); err != nil {
		return err
	}
	if group == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO case_origins(scope,subject,publisher,independence_group,provenance,recorded_at)
 VALUES($1,$2,$3,$4,$5,clock_timestamp())`, scope, id, publisher, group, source)
	return err
}
