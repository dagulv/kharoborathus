# Request logs

**Status:** done
**Related:** [architecture](architecture.md)

## Summary

Every outbound request, to DeepSeek, Jev, Brave or a scraped site, becomes one row in `logs` with its request, response and the ids of what it was for. Each pipeline step of a raw post becomes one row too. The rows are written by a slog handler, so callers log through a normal `*slog.Logger`.

## Current state

- [handler.go](../../internal/lib/logs/handler.go) is the slog handler. It follows the [slog handler guide](https://github.com/golang/example/blob/master/slog-handler-guide/README.md) and passes `testing/slogtest`.
- [client.go](../../internal/lib/logs/client.go) wraps an `http.Client` so each request logs one record.
- [step.go](../../internal/core/domain/step.go) writes one `step` row per pipeline step through `LogStep`.
- [prune.go](../../internal/lib/logs/prune.go) deletes old rows.
- [main.go](../../cmd/main.go) builds the `calls` logger and hands it to every worker.

## Design

1. `main.go` creates `calls := slog.New(logs.NewHandler(db, l.WithGroup("logs")))`. Insert failures go to that stdout logger.
2. A worker adds the ids it knows: `calls.With("raw_post_id", id)`. Groups nest: `calls.WithGroup("post").With("id", id)` gives `{"post": {"id": ...}}`.
3. Every method that makes a third-party request takes that logger as a parameter, down to the request itself. Nothing is read from the context.
4. The request goes through `logs.Client(client, l, "<type>")`, built per call so it logs to that call's logger.
5. The wrapper logs when the caller closes the response body, or at once when the request fails.

Columns:

- `type` is the record message. One value per client:
  - `deepseek`, `jev` and `brave`.
  - `rss`: feeds.
  - `page`: listings and their older pages.
  - `ingest`: the article fetch of each claimed raw post.
  - `trim`: fetches while the extractor generates a links or pages rule.
  - `homepage`: the admin listing probe.
  - `wordpress`: WordPress archives in a backfill.
  - `step`: one pipeline step of a raw post, see [post trace](../superpowers/specs/2026-11-15-post-trace-design.md). Its `request` and `response` hold the step's input and output.
- `robots` is listed in `domain.LogTypes`, but no client logs it.
- `request` holds method, url and body. Headers are never stored, since they carry the API keys.
- `response` holds the body as far as the caller read it. JSON bodies are stored as JSON so they can be queried, anything else as a string.
- `level` is `INFO`, `WARN` for a 4xx or 5xx status, `ERROR` when no response came. A `step` row is `WARN` when it stopped the post and `ERROR` on an error.
- Each DeepSeek retry is its own request and its own row.
- A domain rule call is a `deepseek` row with a `domain_id` in its metadata.

Writes and retention, chosen as the simplest option for now:

| Choice | Benefit | Drawback |
|---|---|---|
| Synchronous insert in `Handle` | No goroutine, no queue, no lost rows on shutdown. A row exists as soon as the call returns. | Every request waits for an insert. A slow or down database slows or stalls scraping and AI calls. Pool connections are shared with the workers. |
| One insert per request | Simple. | Many small transactions. A batch insert of many rows would cost less. |
| Full bodies | Every prompt and page can be read back. | Pages up to 5 MB and long prompts make the table grow fast. A listing every 15 minutes is about 10 MB a day per source. |
| 30-day retention, `step` rows and domain rule calls kept | The table stays a few GB, and post traces keep their steps and rule call. [prune.go](../../internal/lib/logs/prune.go) deletes older rows at startup and daily, 10,000 per statement. | A trace older than 30 days loses its per-post calls. |

Ways to change it later:

- Asynchronous writes: `Handle` sends the row to a buffered channel, a goroutine inserts in batches with `CopyFrom`. When the buffer is full a row is dropped and counted on stdout.
- Smaller rows: cap stored bodies, or skip the response for `ingest`, whose page is also in `raw_posts.raw_content`.

## Schema changes

In [001_init.sql](../../internal/migrations/001_init.sql):

```sql
CREATE TABLE IF NOT EXISTS logs (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  type TEXT NOT NULL,
  level TEXT NOT NULL,
  request JSONB NOT NULL,
  response JSONB,
  status INT,
  duration_ms BIGINT NOT NULL DEFAULT 0,
  error TEXT,
  metadata JSONB NOT NULL DEFAULT '{}',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS logs_type_created_at_idx ON logs (type, created_at);

CREATE INDEX IF NOT EXISTS logs_metadata_idx ON logs USING gin (metadata jsonb_path_ops);
```

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Write mode | Synchronous | Simplest. See the table above. |
| Retention | 30 days, `step` rows and domain rule calls kept | `retention` in prune.go. Keeps Postgres inside the 30 GB disk. `logs` was 82% of the dev database. |
| Prune batch | 10,000 rows | `pruneBatch`. No long transaction on a large backlog. |

## Open questions

- Body size cap, once the table's growth is known.
