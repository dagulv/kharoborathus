# Source lifecycle

**Status:** in progress
**Related:** [trust-model](trust-model.md), [discovered-ingest](discovered-ingest.md), [backfill](backfill.md), [rollout](rollout.md)

## Summary

Sources move through `proposed`, `active` and `flagged`. Discovered domains start proposed and wait for your review. `enabled` is your manual switch on top of the status. Covers the README TODO "Automatically add sources".

## Current state

- [Discovered ingest](discovered-ingest.md) creates proposed sources through `CreateProposed` in [source.go](../../internal/adapter/postgres/source.go).
- `POST /admin/sources/{id}/review` in [admin/sources.go](../../internal/core/service/admin/sources.go) approves or disables a source.
- The admin Sources page lists flagged sources with Keep and Disable. It shows the status of every source. It has no button to approve a proposed one.
- The admin home counts flagged sources, see [stats.go](../../internal/adapter/postgres/stats.go).
- `GET /admin/listing` probes a url before you add it, see [listing.go](../../internal/adapter/fetcher/listing.go).
- Not built: anything that sets `flagged`, automatic promotion, dormancy and the probe of dormant sources.

## Design

States:

| Status | Fetched at its `rate` | Posts trusted | Enters by |
| --- | --- | --- | --- |
| `proposed` | No | No | A discovered link from a domain with no source |
| `active` | When enabled | When enabled | Added in admin, or approved in review |
| `flagged` | No | No | Nothing yet |

A source is fetched when `enabled = true` and `status = 'active'`. After creation, only a review changes `enabled`.

1. **Propose.** After extraction and the date window, discovered ingest looks up the domain's oldest usable source. If there is none, it creates one with `adapter = 'page'`, `url` set to the domain's base URL, `enabled = true` and `status = 'proposed'`. A `source_discovered_by_post` row records the post the link came from.
2. **Add by hand.** The admin probes the url first. A feed url gives itself. A page gives the feeds it links to, or else the feeds at common paths, and last the page itself. Each feed is fetched and parsed. A site-wide url also reports a WordPress archive. The new source is `active` and enabled, and a backfill is queued.
3. **Review.** Approving sets `enabled = true` and `status = 'active'`. A source that was proposed then gets a backfill, since this is its first scrape. Disabling sets `enabled = false` and keeps the status, so a flagged source is reviewed again before it runs.

Rules:

- A domain whose sources are all disabled or deleted is blocked. Discovered ingest fails its links before any fetch.
- Deleted sources stay disabled through a check constraint.
- Probe, feed, listing and article fetches go through the private address guard in [safehttp](../../internal/lib/safehttp/client.go), since discovered domains choose where they point.
- A probed page that redirects to another site gives the page adapter on the given url.

## Schema changes

In [001_init.sql](../../internal/migrations/001_init.sql):

- `sources.enabled BOOLEAN NOT NULL DEFAULT false`, with `CHECK (deleted_at IS NULL OR NOT enabled)`.
- `sources.status TEXT NOT NULL DEFAULT 'active'`: `proposed`, `active` or `flagged`.
- `source_discovered_by_post (source_id, post_id)`.

[002_post_trace.sql](../../internal/migrations/002_post_trace.sql) makes `sources.lang` nullable.

## Defaults

| Parameter | Value | Why |
| --- | --- | --- |
| Feed links tried per page | 10 | `maxFeedLinks` in listing.go. |
| Common feed paths | `/feed`, `/rss`, `/rss.xml`, `/feed.xml`, `/atom.xml`, `/index.xml` | `feedPaths` in listing.go. |
| Probe timeout | 1 minute | `probeTimeout`. The admin waits for every request. |
| Rate for a new source | 15 minutes | Column default for proposed sources. The admin form starts at 15 too. |

## Open questions

- What sets `flagged`. The shadow gate that flagged sources was dropped.
- Automatic promotion of proposed sources. Its evidence table, `link_events`, is gone, so the evidence needs a new design.
- Dormancy and the probe of silent sources. `fetch_failures`, `status_changed_at` and the `dormant` status were dropped.
- An approve button for proposed sources on the admin Sources page.
