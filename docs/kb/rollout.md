# Rollout

**Status:** in progress
**Related:** [index](index.md), [architecture](architecture.md), [source-lifecycle](source-lifecycle.md)

See [launch and recovery](launch.md) for deployment, budgets, monitoring and the pilot.

## Summary

Ships the design in six phases, in build order. Phases 1, 4 and 5 run today, and phase 3 in part. The classifier gate and the source lifecycle jobs are not built. The admin switches that once held features back are gone.

## Current state

- Phases 1, 4 and 5 are built. Phase 3 is partly built.
- Not built: phase 2, the classifier gate, and phase 6, promotion, dormancy and probe.
- The fold into [001_init.sql](../../internal/migrations/001_init.sql) dropped the `switches` table, and the code reads no switches. [main.go](../../cmd/main.go) guards the paid and risky workers by configuration instead.
- Migrations are [001_init.sql](../../internal/migrations/001_init.sql) to [010_operations.sql](../../internal/migrations/010_operations.sql). `kharoborathus migrate` runs them with tern.

## Design

| Phase | Ships | Today |
| --- | --- | --- |
| 1 | [Tag lifecycle](tag-lifecycle.md) and the `enabled` flag on sources | Built. Tags have no gate flag. |
| 2 | [Classifier gate](classifier-gate.md) in shadow mode | Not built. Every post gets the same [quality gate](quality-gate.md). |
| 3 | [Post linking](post-linking.md) | Partly built. The quality gate rejects near duplicates by simhash. Nothing writes `discovery_related_posts`. |
| 4 | [Link extraction](link-extraction.md), [discovered ingest](discovered-ingest.md), proposed sources | Built. Trusted posts queue their outbound links in `discovery_posts`. |
| 5 | [Search discovery](search-discovery.md) | Built. Queries live in `discovery_search_queries`. |
| 6 | Promotion, dormancy and probe from [source lifecycle](source-lifecycle.md) | Not built. Proposed sources wait for review. |

Guards in place of switches:

- Discovered ingest starts only when Jev is configured, through `TYPESAFE_API_KEY`. Without it every discovered page would be accepted.
- Search discovery starts only with Jev and `BRAVE_API_KEY`.
- A search is held back once 322 ran in the last day, or 50 depth searches. It is also held back while 200 links from the last 7 days are pending in `discovery_posts`.
- Only trusted posts queue links or start new searches, see [trust-model](trust-model.md).

Migration rules:

- `001_init.sql` is the baseline. It replaced `schema.sql` and was later folded and reworked.
- A shipped file is never edited. Every schema change is a new numbered file in `internal/migrations`.
- CI verifies a backup, stops the API and migrates before deployment, see [infra](infra.md).
- **Entities, migration 004:** deploy the api right after the migration, outside DeepSeek's off-peak enrich window. A rollback to a pre-entities api needs the steps in [entities](entities.md#deploy-and-rollback).

Monitoring:

- The admin home shows flagged sources, posts in the last 24 hours, searches in the last 24 hours and `discovery_posts` counts by status. See [stats.go](../../internal/adapter/postgres/stats.go).
- A search counts once its results are saved: `searched_at` in the last day and `result` set.

## Schema changes

None. The tables each phase uses are on its own page.

## Defaults

| Parameter | Value | Why |
| --- | --- | --- |
| Searches a day | 322 | `dailySearchBudget`. $50 a month at $5 per 1k queries. |
| Depth searches a day | 50 | `dailyDepthBudget`, inside the 322. |
| Pending links | 200 | `maxPendingResults`. More would age out before ingest. |

## Open questions

- Whether the classifier gate and the source lifecycle jobs are still wanted, and in what form.
