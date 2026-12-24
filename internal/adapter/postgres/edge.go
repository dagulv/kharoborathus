package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrGraphRetry = errors.New("graph candidates changed during resolution")

func PostTime(p domain.Post) time.Time {
	t := p.FetchedAt
	if t.IsZero() {
		t = p.CreatedAt
	}
	if p.PostedAt != nil && !p.PostedAt.After(t) {
		t = *p.PostedAt
	}
	return t.UTC()
}

func previousKeys(ctx context.Context, tx pgx.Tx, postID string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT e.key FROM edge_assertions a JOIN entities e ON e.id IN (a.from_id,a.to_id)
 WHERE a.post_id=$1 AND (a.superseded_at IS NULL OR a.reason='hidden') ORDER BY e.key`, postID)
	if err != nil {
		return nil, fmt.Errorf("err prior graph keys: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type family struct{ From, Type, To string }

func (f family) name() string { return f.From + "/" + f.Type + "/" + f.To }

type graphBatch struct {
	ctx               context.Context
	tx                pgx.Tx
	at                time.Time
	edges, assertions []string
	merged            map[string]string
}

func beginGraph(ctx context.Context, tx pgx.Tx, families []family) (*graphBatch, error) {
	slices.SortFunc(families, func(a, b family) int { return strings.Compare(a.name(), b.name()) })
	for _, f := range families {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('edge/'||$1))`, f.name()); err != nil {
			return nil, fmt.Errorf("err lock graph: %w", err)
		}
	}
	b := &graphBatch{ctx: ctx, tx: tx, edges: []string{}, assertions: []string{}, merged: map[string]string{}}
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&b.at); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *graphBatch) finish() error {
	_, err := syncGraphChanges(b.ctx, b.tx, b.edges, b.assertions, b.merged)
	return err
}

func assertionKey(a domain.Assertion) string {
	data, _ := json.Marshal([]any{a.PostID, a.Type, a.Qualifier, a.Statement, a.ValidFrom, a.ValidTo, a.Props})
	return string(data)
}

// WriteEdges runs after entity resolution in the publication transaction.
func WriteEdges(ctx context.Context, tx pgx.Tx, post domain.Post, revision int64, trusted bool, claims []domain.ValidatedAssertion) error {
	return reconcilePost(ctx, tx, post, revision, trusted, claims, false)
}

func reconcilePost(ctx context.Context, tx pgx.Tx, post domain.Post, revision int64, trusted bool, claims []domain.ValidatedAssertion, hidden bool) error {
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(post.Content)))
	grouped := map[family][]domain.Assertion{}
	for _, c := range claims {
		k := family{c.From, c.Type, c.To}
		grouped[k] = append(grouped[k], domain.Assertion{ID: uuid.NewString(), Type: c.Type, Qualifier: c.Qualifier, PostID: post.ID, PostRevision: revision, SourceID: post.SourceID, Trusted: trusted, Quote: c.Quote, Statement: c.Statement, Props: c.Props, ValidFrom: c.ValidFrom, ValidTo: c.ValidTo, PublishedAt: PostTime(post), BodyDigest: digest})
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT f.key,a.type,t.key FROM edge_assertions a JOIN entities f ON f.id=a.from_id JOIN entities t ON t.id=a.to_id
 WHERE a.post_id=$1 AND (a.superseded_at IS NULL OR a.reason='hidden')`, post.ID)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[family])
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, ok := grouped[k]; !ok {
			grouped[k] = nil
		}
	}
	if len(grouped) == 0 {
		return nil
	}
	keys = keys[:0]
	for k := range grouped {
		keys = append(keys, k)
	}
	b, err := beginGraph(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, k := range keys {
		current, err := b.load(k)
		if err != nil {
			return err
		}
		keep := make([]domain.Assertion, 0, len(current))
		for _, a := range current {
			if a.PostID != post.ID || (!hidden && a.BodyDigest == digest) {
				keep = append(keep, a)
				continue
			}
			reason := "revised"
			if hidden && a.BodyDigest == digest {
				reason = "hidden"
			}
			if err := b.retire(a, reason); err != nil {
				return err
			}
		}
		if !hidden {
			restored, err := b.restore(k, post.ID, digest, post.Content)
			if err != nil {
				return err
			}
			keep = append(keep, restored...)
			keep = append(keep, grouped[k]...)
		}
		if err := b.project(k, current, keep); err != nil {
			return fmt.Errorf("err project %s: %w", k.name(), err)
		}
	}
	return b.finish()
}
