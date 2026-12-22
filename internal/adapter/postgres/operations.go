package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/jackc/pgx/v5"
)

func (s *StatsStore) Paused(ctx context.Context) (bool, error) {
	var paused bool
	err := s.db.QueryRow(ctx, `SELECT paused FROM ingestion_control WHERE singleton`).Scan(&paused)
	return paused, err
}

func (s *StatsStore) Pause(ctx context.Context, paused bool) error {
	_, err := s.db.Exec(ctx, `UPDATE ingestion_control SET paused=$1 WHERE singleton`, paused)
	return err
}

// Update the supplied caps atomically. Changing either cap preserves today's usage.
func (s *StatsStore) SetLimits(ctx context.Context, provider string, limit, budgetMicros *int) error {
	_, err := s.db.Exec(ctx, `UPDATE provider_limits
 SET daily_limit=coalesce($2,daily_limit), budget_micros=coalesce($3,budget_micros)
 WHERE provider=$1`, provider, limit, budgetMicros)
	return err
}

// Reserve the full request before dispatch. The returned date belongs to the
// reservation even when the response arrives after UTC midnight.
func (s *StatsStore) reserve(ctx context.Context, provider string, amount int64) (time.Time, error) {
	return s.reserveWithAllowance(ctx, provider, amount, 0)
}

func (s *StatsStore) reserveWithAllowance(ctx context.Context, provider string, amount int64, extra int) (time.Time, error) {
	var day time.Time
	err := s.db.QueryRow(ctx, `
		WITH budget AS (
			SELECT * FROM provider_limits WHERE provider=$1 AND daily_limit>0 AND budget_micros >= $2
				AND EXISTS (SELECT FROM ingestion_control WHERE NOT paused) FOR SHARE
		)
		INSERT INTO provider_usage(provider,day,attempts,estimated_micros)
		SELECT provider,(now() AT TIME ZONE 'UTC')::date,1,$2 FROM budget
		ON CONFLICT(provider,day) DO UPDATE SET attempts=provider_usage.attempts+1,
			estimated_micros=provider_usage.estimated_micros+excluded.estimated_micros
		WHERE provider_usage.attempts < (SELECT daily_limit::bigint + $3 FROM budget)
			AND provider_usage.estimated_micros+excluded.estimated_micros <= (SELECT budget_micros FROM budget)
		RETURNING day`, provider, amount, extra).Scan(&day)
	if errors.Is(err, pgx.ErrNoRows) {
		return day, fmt.Errorf("%w: %s paused or at daily limit", port.ErrUnavailable, provider)
	}
	if err != nil {
		return day, fmt.Errorf("%w: reserve %s: %w", port.ErrUnavailable, provider, err)
	}
	return day, nil
}

type limitedTransport struct {
	store    *StatsStore
	provider string
	extra    int
}

func (s *StatsStore) Transport(provider string) http.RoundTripper {
	return limitedTransport{store: s, provider: provider}
}

// Only the explicit review process sees this allowance. The saved limits,
// pause switch and spending cap still apply to normal workers.
func (s *StatsStore) ReviewTransport(extra int) http.RoundTripper {
	return limitedTransport{store: s, provider: "jev", extra: extra}
}

// Peak, uncached prices rounded up in microdollars. Unknown usage keeps
// the full reservation, including network failures and interrupted streams.
func charge(provider string, body []byte) int64 {
	var data struct {
		Usage struct {
			Input      int64  `json:"input_tokens"`
			Output     *int64 `json:"output_tokens"`
			CacheRead  int64  `json:"cache_read_input_tokens"`
			CacheWrite int64  `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &data) != nil {
		return 0
	}
	u := data.Usage
	if u.Input <= 0 || u.Input > 2000000 {
		return 0
	}
	if provider == "jev" {
		return (42*u.Input + 999) / 1000
	}
	if u.Output == nil || *u.Output < 0 || *u.Output > 400000 || u.CacheRead < 0 || u.CacheWrite < 0 || u.CacheRead > 2000000 || u.CacheWrite > 2000000 {
		return 0
	}
	return (3*(u.Input+u.CacheRead+u.CacheWrite) + 12*(*u.Output) + 9) / 10
}

type replayBody struct {
	io.Reader
	io.Closer
}

// The overview uses the same reservation as the outgoing request.
func reservationMicros(provider string) int64 {
	switch provider {
	case "jev":
		return 50000
	case "brave":
		return 5000
	default:
		return 320000 // DeepSeek Flash with up to 4096 output tokens.
	}
}

func (t limitedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	hold := reservationMicros(t.provider)
	if t.provider == "jev" {
		if r.ContentLength < 0 || r.ContentLength > 1<<20 {
			if r.Body != nil {
				r.Body.Close()
			}
			return nil, fmt.Errorf("jev request exceeds pilot size limit")
		}
	}
	day, err := t.store.reserveWithAllowance(r.Context(), t.provider, hold, t.extra)
	if err != nil {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, err
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil || res.StatusCode != http.StatusOK || t.provider == "brave" {
		return res, err
	}
	// These JSON APIs are non-streaming. Preserve the response for the SDK and logger.
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		res.Body.Close()
		return nil, err
	}
	res.Body = replayBody{io.MultiReader(bytes.NewReader(body), res.Body), res.Body}
	if cost := charge(t.provider, body); cost > 0 {
		// If the update fails, the original reservation remains charged.
		_, _ = t.store.db.Exec(r.Context(), `UPDATE provider_usage SET estimated_micros=estimated_micros-$3+$4
		WHERE day=$1 AND provider=$2`, day, t.provider, hold, cost)
	}
	return res, nil
}

func (s *StatsStore) SampleSize(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `INSERT INTO database_samples VALUES(date_trunc('hour',now()),pg_database_size(current_database())) ON CONFLICT DO NOTHING`)
	return err
}

func (s *StatsStore) operations(ctx context.Context, st *domain.Stats) error {
	err := s.db.QueryRow(ctx, `
 SELECT
		(SELECT count(*) FROM public_posts WHERE created_at>=date_trunc('day',now(),'UTC')),
		(SELECT count(*) FROM raw_posts WHERE created_at>now()-interval '24 hours'),
		(SELECT count(DISTINCT metadata->>'raw_post_id') FROM logs WHERE type='step' AND metadata->>'step'='fetch' AND metadata->>'outcome'='passed' AND created_at>now()-interval '24 hours'),
		(SELECT count(*) FROM raw_posts WHERE revision_at>now()-interval '24 hours' AND status<>'pending' AND content IS NOT NULL),
		(SELECT count(*) FROM raw_posts WHERE revision_at>now()-interval '24 hours' AND status IN ('accepted','published')),
		paused,pg_database_size(current_database()),
		(SELECT bytes FROM database_samples WHERE sampled_at BETWEEN now()-interval '26 hours' AND now()-interval '24 hours' ORDER BY sampled_at DESC LIMIT 1),
		(SELECT count(*) FROM public_posts WHERE created_at>now()-interval '1 hour'),
		(SELECT count(*) FROM post_discovery),
		(SELECT count(*) FROM backfill_jobs),
		(SELECT count(*) FROM backfill_jobs WHERE last_error IS NOT NULL),
		(SELECT count(*) FROM raw_posts WHERE revision_at>now()-interval '24 hours' AND status='failed')
		FROM ingestion_control`).Scan(&st.PostsUTC, &st.NewArticles, &st.Fetched, &st.Extracted, &st.Accepted, &st.Paused, &st.Bytes, &st.PreviousBytes, &st.PostsHour, &st.DiscoveryQueue, &st.Backfills, &st.BackfillErrors, &st.Failed)
	if err != nil {
		return err
	}
	st.Queues = map[string]domain.Queue{}
	rows, err := s.db.Query(ctx, `SELECT status,count(*),count(*) FILTER(WHERE retry_count>0 OR last_error IS NOT NULL),
		greatest(0,extract(epoch FROM now()-min(revision_at)))::bigint
		FROM raw_posts WHERE status IN ('pending','extracted','accepted') GROUP BY status`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var q domain.Queue
		if err := rows.Scan(&key, &q.Count, &q.Retrying, &q.Age); err != nil {
			return err
		}
		st.Queues[key] = q
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows, err = s.db.Query(ctx, `
		SELECT l.provider,l.daily_limit,l.budget_micros,coalesce(u.attempts,0),coalesce(u.estimated_micros,0),
		(SELECT count(*) FROM logs WHERE type=l.provider AND created_at>=date_trunc('day',now(),'UTC') AND (error IS NOT NULL OR status>=400))
		FROM provider_limits l LEFT JOIN provider_usage u ON u.provider=l.provider AND u.day=(now() AT TIME ZONE 'UTC')::date ORDER BY l.provider`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p domain.Provider
		if err = rows.Scan(&p.Name, &p.Limit, &p.BudgetMicros, &p.Used, &p.EstimatedMicros, &p.Errors); err != nil {
			return err
		}
		p.ReservationMicros = reservationMicros(p.Name)
		st.Providers = append(st.Providers, p)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows, err = s.db.Query(ctx, `
		SELECT s.url,count(*),count(*) FILTER(WHERE r.status IN ('accepted','published')),
			count(*) FILTER(WHERE r.status='duplicate'),count(*) FILTER(WHERE r.status='failed')
		FROM raw_posts r JOIN sources s ON s.id=r.source_id
		WHERE r.revision_at>now()-interval '24 hours' AND r.status NOT IN ('pending','extracted')
		GROUP BY s.url ORDER BY count(*) DESC,s.url LIMIT 30`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a domain.SourceRate
		if err = rows.Scan(&a.URL, &a.Total, &a.Accepted, &a.Duplicates, &a.Failed); err != nil {
			return err
		}
		st.Rates = append(st.Rates, a)
	}
	return rows.Err()
}

func (s *StatsStore) Enabled(ctx context.Context, provider string) (bool, error) {
	var enabled bool
	err := s.db.QueryRow(ctx, `SELECT daily_limit>0 AND budget_micros>0 FROM provider_limits WHERE provider=$1`, provider).Scan(&enabled)
	return enabled, err
}
