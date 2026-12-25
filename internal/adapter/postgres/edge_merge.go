package postgres

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// Both endpoint locks are held. Read old and destination families under one
// ordered lock set so a simultaneous article cannot race the fold.
func mergeGraph(ctx context.Context, tx pgx.Tx, from, to string, ids, kinds map[string]string) error {
	// A verified identity or reviewed endpoint must not silently change owner.
	var reviewed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM verified_issuers WHERE company=$1)
 OR EXISTS(SELECT FROM edges WHERE relation_key='reviewed-research' AND (from_entity=$1 OR to_entity=$1))`, from).Scan(&reviewed); err != nil {
		return err
	}
	if reviewed {
		return domain.ErrEntityBoundary
	}
	if err := validateIdentifierMerge(ctx, tx, from, to, kinds[to]); err != nil {
		if errors.Is(err, ErrIdentifierConflict) {
			return domain.ErrEntityBoundary
		}
		return err
	}
	if err := transferIdentifiers(ctx, tx, from, to); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT f.key,a.type,t.key,f.kind,t.kind
 FROM edge_assertions a JOIN entities f ON f.id=a.from_id JOIN entities t ON t.id=a.to_id
 WHERE a.superseded_at IS NULL AND (a.from_id=$1 OR a.to_id=$1)`, ids[from])
	if err != nil {
		return err
	}
	type endpoints struct{ From, Type, To, FromKind, ToKind string }
	old, err := pgx.CollectRows(rows, pgx.RowToStructByPos[endpoints])
	if err != nil || len(old) == 0 {
		return err
	}
	var locks []family
	byTarget := map[family][]family{}
	for _, o := range old {
		src := family{o.From, o.Type, o.To}
		if o.From == from {
			o.From, o.FromKind = to, kinds[to]
		} else {
			o.To, o.ToKind = to, kinds[to]
		}
		if o.From != o.To && !domain.EdgeTypes[o.Type].Allows(o.FromKind, o.ToKind) {
			return domain.ErrEntityBoundary
		}
		left, right := domain.SortTwoWay(o.Type, o.From, o.To)
		dst := family{left, o.Type, right}
		locks = append(locks, src, dst)
		byTarget[dst] = append(byTarget[dst], src)
	}
	b, err := beginGraph(ctx, tx, locks)
	if err != nil {
		return err
	}
	for dst, sources := range byTarget {
		all, err := b.load(dst)
		if err != nil {
			return err
		}
		for _, src := range sources {
			moving, err := b.load(src)
			if err != nil {
				return err
			}
			if len(moving) == 0 {
				return ErrGraphRetry
			}
			all = append(all, moving...)
		}
		if dst.From == dst.To {
			for _, a := range all {
				if err := b.retire(a, "self-link"); err != nil {
					return err
				}
			}
			if err := b.project(dst, all, nil); err != nil {
				return err
			}
			continue
		}
		created := map[string]time.Time{}
		for _, a := range all {
			if _, ok := created[a.EdgeID]; a.EdgeID == "" || ok {
				continue
			}
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM edges WHERE id=$1`, a.EdgeID).Scan(&at); err != nil {
				return fmt.Errorf("err load occurrence age: %w", err)
			}
			created[a.EdgeID] = at
		}
		slices.SortStableFunc(all, func(a, b domain.Assertion) int {
			return cmp.Or(created[a.EdgeID].Compare(created[b.EdgeID]), cmp.Compare(a.EdgeID, b.EdgeID))
		})
		next := slices.Clone(all)
		for i, a := range next {
			if a.FromID == ids[from] {
				next[i].FromID = ids[to]
			}
			if a.ToID == ids[from] {
				next[i].ToID = ids[to]
			}
		}
		if err := b.project(dst, all, next); err != nil {
			return err
		}
	}
	return b.finish()
}
