package discovery

import (
	"context"
	"errors"
	"log/slog"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// QueuePost persists the model output with publication. Discovery needs no
// further AI call, even if the process exits immediately after commit.
func QueuePost(ctx context.Context, tx pgx.Tx, postID, rawID string, events []Mention, linked []domain.LinkedEntity) error {
	linked, err := discoveryLinks(ctx, tx, linked)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO post_discovery (post_id, raw_post_id, events, linked)
		VALUES ($1, $2, COALESCE($3::jsonb, '[]'), COALESCE($4::jsonb, '[]'))
		ON CONFLICT (post_id) DO UPDATE
		SET raw_post_id = EXCLUDED.raw_post_id, events = EXCLUDED.events, linked = EXCLUDED.linked,
			next_attempt_at = now(), retry_count = 0, last_error = NULL
		`, postID, rawID, events, linked)
	return err
}

// Discovery only does database work. Hold the job lock through commit and use
// a savepoint so a failed attempt can still record its retry deadline.
func (s *Store) DiscoverNext(ctx context.Context, l, calls *slog.Logger, join func(context.Context, pgx.Tx, domain.Post, bool, []ResolvedMention) ([]string, error)) (bool, error) {
	var post domain.Post
	var rawID string
	var events []Mention
	var linked []domain.LinkedEntity
	var found Found
	var failure error
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT j.raw_post_id, j.events, j.linked, p.id, p.source_id, p.domain_id, p.content, p.posted_at,p.fetched_at
			FROM post_discovery j JOIN posts p ON p.id = j.post_id
			WHERE j.next_attempt_at <= now()
			ORDER BY j.next_attempt_at LIMIT 1 FOR UPDATE OF j SKIP LOCKED
			`).Scan(&rawID, &events, &linked, &post.ID, &post.SourceID, &post.DomainID, &post.Content, &post.PostedAt, &post.FetchedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		failure = pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var e error
			found, e = Discover(ctx, inner, post, events, linked)
			if e != nil {
				return e
			}
			_, e = join(ctx, inner, post, found.trusted, found.Mentions)
			return e
		})
		if failure != nil {
			_, err = tx.Exec(ctx, `
				UPDATE post_discovery SET retry_count = retry_count + 1, last_error = $2,
					next_attempt_at = now() + make_interval(mins => 1 << least(retry_count, 6))
				WHERE post_id = $1
				`, post.ID, failure.Error())
		} else {
			_, err = tx.Exec(ctx, `DELETE FROM post_discovery WHERE post_id = $1`, post.ID)
		}
		return err
	})
	if err != nil || post.ID == "" {
		return false, err
	}
	step := calls.With("raw_post_id", rawID, "step", domain.StepDiscover)
	if failure != nil {
		domain.LogStep(ctx, step, domain.OutcomeError, failure.Error(), nil, nil)
		l.Error("discover post", "post", post.ID, "err", failure)
		return true, nil
	}
	for _, e := range found.Unmatched {
		l.Info("dropped event without a linked entity", "entity", e.Entity, "action", e.Action)
	}
	domain.LogStep(ctx, step, domain.OutcomePassed, "", nil, map[string]any{"queries": found.Queries, "links": len(found.Links)})
	return true, nil
}
