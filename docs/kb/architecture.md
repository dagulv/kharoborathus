# Architecture

**Status:** done
**Related:** [trust-model](trust-model.md), [enrich](enrich.md), [entities](entities.md), [backfill](backfill.md), [discovered-ingest](discovered-ingest.md), [search-discovery](search-discovery.md)

## Summary

Kharoborathus collects business and financial news from hand-picked sources, tags it and serves it as a searchable feed. Every worker starts from [main.go](../../cmd/main.go) and runs as an event chain: each step stores its result, then hands the next step an id over a Go channel.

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
| Quality retry | [retry.go](../../internal/core/service/source/retry.go) | Every minute: rechecks up to 20 pending raw posts older than 5 minutes. |
| Enrich | [enrich/run.go](../../internal/core/service/enrich/run.go) | Off peak: summarizes and tags accepted raw posts into `posts`, links entities, and queues links and searches. |
| Discovered ingest | [discovered.go](../../internal/core/service/source/discovered.go) | Fetches queued `discovery_posts` links into raw posts, and creates proposed sources. |
| Search | [search.go](../../internal/adapter/search/search.go) | Searches Brave for events and depth queries, and queues the results Jev keeps. |
| Resync | [resync.go](../../internal/core/service/source/resync.go) | Runs a post an admin resyncs through its path again, from the fetch. |
| Log prune | [prune.go](../../internal/lib/logs/prune.go) | Deletes old `logs` rows at start and daily. |

### Source pipeline

1. `sourceStream` sends each enabled, active source once its `rate` has passed, or at once on a sync.
2. The source's adapter in `port.Fetcher` reads it and sends one post per item:
   - `rss` reads the feed.
   - `page` asks the [extractor](extraction.md) for the listing's links.
3. A backfill goes through `port.Backfiller` instead, with the adapter's own strategies, see [backfill](backfill.md).
4. The lane gives each post its source and language.
5. Claim the raw post by url. A url another sync owns, or one already done, is skipped.
6. Fetch the article through `port.PageFetcher` and the shared [pacer](../../internal/lib/pace/pace.go). A feed item keeps its feed content when the fetch fails.
7. [Extract](extraction.md) the content and fields.
8. Convert to markdown, detect the language and compute the simhash.
9. Save the content on the raw post.
10. The [quality gate](quality-gate.md) marks it accepted, rejected or duplicate.
11. Save the status. Accepted ids go on to [enrich](enrich.md).

## Schema changes

None.

## Defaults

| Parameter | Value | Why |
| --- | --- | --- |
| Pipeline workers per stage | 5 | `workers` in sourced.go. |
| Gap between requests to a host | 5 s | `DomainPace`, one pacer for every adapter and the extractor. |
| Source list refresh | 1 minute | `schedule.RefreshInterval`. |

## Open questions

- None.
