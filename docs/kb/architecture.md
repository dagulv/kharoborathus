# Architecture

**Status:** done
**Related:** [trust-model](trust-model.md), [enrich](enrich.md), [entities](entities.md), [backfill](backfill.md), [discovered-ingest](discovered-ingest.md), [search-discovery](search-discovery.md)

## Summary

Kharoborathus collects business and financial news from curated and discovered sources. [main.go](../../cmd/main.go) runs the HTTP server and workers. PostgreSQL holds each article’s progress and the work that follows publication.

## Current state

- [main.go](../../cmd/main.go) wires the stores, adapters and workers, and runs them in one errgroup.
- `kharoborathus migrate` runs the files in [internal/migrations](../../internal/migrations). `kharoborathus user add <email>` adds an admin user.
- Discovered ingest starts only when Jev is configured. Search discovery also needs a Brave key.

## Design

### Layout

| Package | Holds |
| --- | --- |
| `internal/core/domain` | Plain types: sources, posts, tags, entities, steps, listings. |
| `internal/core/port` | The interfaces core calls: fetchers, backfillers, the extractor, the LLM, the classifier, page fetching and probing. |
| `internal/core/service` | Business logic: what to fetch when, which posts to keep, how to tag and summarize, and the HTTP routes. |
| `internal/adapter` | Integrations: fetching, HTML extraction, DeepSeek, Jev, Brave and Postgres. |
| `internal/lib` | Small helpers with no business meaning: pacer, pipeline, schedule, logs, config. |

Rules:

- Core holds the business logic. An adapter holds how one integration works, such as feed parsing, the WordPress REST API, pagination or HTML selectors.
- Core does not import adapter packages for integrations. It calls a port, and `main.go` passes the adapter in.
- A port is as small as its caller needs. One method is common.
- Simplicity comes first. A port is added only where it makes core easier to read. Core uses the Postgres stores and the search package directly, since an interface in front of them would add code without making anything clearer.

### Workers

| Worker | Code | Job |
| --- | --- | --- |
| HTTP | [posts/route.go](../../internal/core/service/posts/route.go), [categories/route.go](../../internal/core/service/categories/route.go), [entities/route.go](../../internal/core/service/entities/route.go), [admin/route.go](../../internal/core/service/admin/route.go), [auth/login.go](../../internal/core/service/auth/login.go), [source/route.go](../../internal/core/service/source/route.go) | Serves the public `/posts`, `/categories` and `/entities`. Under `/admin/` it serves login, the admin SPA's reads and writes, sync, backfill, resync and the listing probe. |
| Sources | [sourced.go](../../internal/core/service/source/sourced.go) | Fetches each enabled, active source at its `rate`, and runs backfills in their own lane per adapter. |
| Rule events | [ruled.go](../../internal/core/service/source/ruled.go) | Backfills a domain's page sources when its links or pages rule is saved. |
| Article workers | [worker.go](../../internal/core/service/article/worker.go) | Claim and retry work for fetch, quality and enrichment. |
| Enrich | [run.go](../../internal/core/service/enrich/run.go) | Claims accepted revisions off peak and eligible urgent revisions at peak, summarizes and tags them, links entities and publishes. |
| Discovery | [post.go](../../internal/adapter/search/post.go) | Processes committed events and links independently of publication. |
| Discovered ingest | [discovered.go](../../internal/core/service/source/discovered.go) | Queues fresh links as pending raw posts. |
| Search | [search.go](../../internal/adapter/search/search.go) | Searches Brave for events and depth queries, and queues the results Jev keeps. |
| Resync | [resync.go](../../internal/core/service/source/resync.go) | Queues a new revision before returning HTTP 202. |
| Log prune | [prune.go](../../internal/lib/logs/prune.go) | Deletes old `logs` rows at start and daily. |

### Source pipeline

Live feeds, backfills, discovered links and admin resyncs all write a pending raw post. Three worker pools handle [ingestion](../../internal/core/service/source/ingest.go), [evaluation](../../internal/core/service/source/quality.go) and [enrichment](enrich.md). A retry resumes at the same stage.

1. `sourceStream` sends each enabled, active source once its `rate` has passed, or at once on a sync.
2. The source's adapter in `port.Fetcher` reads it and sends one post per item:
   - `rss` reads the feed.
   - `page` asks the [extractor](extraction.md) for the listing's links.
3. A backfill goes through `port.Backfiller` instead, with the adapter's own strategies, see [backfill](backfill.md).
4. The lane gives each post its source and language.
5. Queue the URL and feed metadata. Already queued or completed URLs are skipped.
6. Fetch the article through `port.PageFetcher` and the shared [pacer](../../internal/lib/pace/pace.go). A feed item keeps its feed content when the fetch fails.
7. [Extract](extraction.md) the content and fields.
8. Convert to markdown, detect the language and compute the simhash.
9. Save the content and mark the revision `extracted`.
10. The [quality gate](quality-gate.md) marks it accepted, rejected or duplicate.
11. [Enrichment](enrich.md) claims accepted revisions and publishes each one in a transaction with its discovery inputs.

## Schema changes

[009_article_flow.sql](../../internal/migrations/009_article_flow.sql) adds revisions, retry deadlines, duplicate release triggers and pending discovery work. Stop old workers before applying the migration with `kharoborathus migrate`, then start the new binary. Old workers do not understand the new states.

The normal lifecycle is `pending → extracted → accepted → published`. A resync increments the revision and keeps the original creation and first fetch times. The last published version stays visible until its replacement commits. The admin view reports the current revision, including failures.

Workers claim due rows with `FOR UPDATE SKIP LOCKED`. The revision identifies the requested content and `claim_id` identifies the worker attempt. Only the current attempt can change that stage. The `next_attempt_at` timestamp controls eligibility. It moves ten minutes ahead on claim, moves to the retry time after an error and resets immediately on success. Idle workers poll every three seconds. Manual source syncs still use a local channel. [Backfills](backfill.md) persist their cursor in PostgreSQL. [Launch controls](launch.md) pause the workers and cap provider usage.

Two triggers in migration 009 keep related rows consistent within the same transaction. The first records the originating link’s outcome when fetch finishes. The second returns suppressed copies to evaluation when an approved revision fails or a replacement revision gets a decision.

## Defaults

| Parameter | Value | Why |
| --- | --- | --- |
| Sourced workers per pool | 5 | `workers` in sourced.go. |
| Gap between requests to a host | 5 s | `DomainPace`, one pacer for every adapter and the extractor. |
| Source list refresh | 1 minute | `schedule.RefreshInterval`. |
