# Events

**Status:** done
**Related:** [change-feed](change-feed.md), [quality-gate](quality-gate.md), [post-linking](post-linking.md), [search-discovery](search-discovery.md), [trust-model](trust-model.md), [entities](entities.md), [roadmap](roadmap.md)

## Summary

An event groups the posts about one entity and one action within a window, such as Volvo Cars and `reports_earnings` in one week. A duplicate keeps a pointer to the raw post it repeats. Both are served in the public API and in the change feed. See [the design](../superpowers/specs/2026-12-04-events-design.md).

## Current state

- [008_events.sql](../../internal/migrations/008_events.sql): `raw_posts.duplicate_of`, `events`, `event_posts`, `discovery_search_queries.event_id` and the snapshot functions.
- [event.go](../../internal/adapter/postgres/event.go): `Join`, `Backfill`, `foldEvents`, `ListPublic` and `GetPublic`.
- [raw_post.go](../../internal/adapter/postgres/raw_post.go): `BackfillDuplicates`. [article_work.go](../../internal/adapter/postgres/article_work.go) handles `FindDuplicate` and `FinishQuality`.
- [change.go](../../internal/adapter/postgres/change.go): `recordDuplicate` and the reconcile steps for the three new kinds.
- [events/route.go](../../internal/core/service/events/route.go): the public `GET /events` and `GET /events/{id}`.
- [event.go](../../internal/core/domain/event.go): `Event`, `EventDetail` and `EventWindow`.
- [main.go](../../cmd/main.go): runs both backfills at start, before `Reconcile`.

An event mention is what enrich extracts from one post: an entity, an action and a query. The DeepSeek field stays `events`.

## Design

[Private people](edges.md) cannot start or join events. Discovery, backfill, search execution and the shared public event predicate check stored identities. The feed also excludes person events and memberships.

### Duplicates

1. `FindDuplicate` selects the earliest accepted or published revision from the last seven days within three bits of the article’s simhash.
2. `FinishQuality` checks again under a transaction lock before saving status, urgency and the representative ID.
3. Resync clears the pointer. When the original fails or its replacement gets a decision, the database returns its copies to quality evaluation.
4. Copies appear with their original once it has a published post.

### Membership

`Join` runs in the discovery transaction after `Discover`, on the mentions `Discover` resolved.

1. Skip a mention whose link is not relevant. Relevant is 50 or more, or no score.
2. Skip a disabled entity.
3. Take the post time `t`. It is `posted_at`, or `fetched_at` when the post is undated or dated after its fetch.
4. Take the advisory lock on the entity and action.
5. Find the event of that pair with `abs(started_at - t)` at most 7 days. The window is inclusive. The closest `started_at` wins, then the earlier one.
6. With no match, a trusted post creates an event with `started_at = t`. An untrusted post does nothing.
7. Insert the `event_posts` row.
8. Set `event_id` on the post's search queries of that entity and action, when it is empty. A query whose action is a tag merged into this one counts too.

Rules:

- `started_at` never moves.
- Two events of one pair start more than 7 days apart.
- Membership is never removed, except by a merge.
- `Join` returns the ids of the events the post is in.
- A post can join several events, or none.
- Only a trusted post starts an event, see [trust-model](trust-model.md).
- Old and backfilled posts start events too. `t` sets the window, not the clock.
- A duplicate never joins, never votes and never adds tags or entities.

### Merges

1. An entity merge moves every event of the old entity to the target. A tag merge moves every event with the old action to the target tag.
2. A tag merge locks the old tag and both actions' event pairs first.
3. `foldEvents` then walks each affected pair in `started_at` order. An event within 7 days of the last kept event folds into it. The result does not depend on merge order.
4. A folded event records `event removed` with `mergedInto` before anything moves.
5. Each moved post records `event_post created` on the survivor and `event_post removed` on the old event. A post already in the survivor only records the removal.
6. The survivor records `event updated`.
7. A moved event records `event updated` only if it survives. A folded event has only `event removed`.
8. The queries of a folded event move to the survivor.
9. A tag merge does not rewrite `discovery_search_queries.action`.
10. A rare deadlock between a merge and a `Join` that creates an event is accepted. Postgres aborts one and a failed discovery job retries independently.

### API

Public, like the other read routes. Only events whose entity and action tag are enabled and active are served.

- `GET /events`: filters `entity`, `action`, `limit` and `after`. Newest `startedAt` first. `after` is the id of the last event seen. An unknown or malformed one gives 400. There is no offset.
- `GET /events/{id}`: the event, its posts and its duplicates. Posts come newest first, as in `GET /posts?event=`. Posts carry no content. The detail has no paging. A removed, hidden or malformed id gives 404.
- `GET /posts?event=<id>`: the posts of one event.
- `GET /posts` and `GET /posts/{id}`: each post gains `events`, the ids of its public events, and `duplicateCount`.

An event has these fields, worked out when served:

- `id`, `entityId`, `entity`, `action` and `startedAt`.
- `postCount` and `duplicateCount`.
- `sourceCount`: distinct sources across posts and duplicates.
- `trustedSourceCount`: of those, the sources trusted now.
- `firstReport`: the post or duplicate fetched first, with `url`, `sourceId`, `domainUrl`, `fetchedAt` and `duplicate`.
- `earliestAt` and `latestAt`: the earliest and latest post time. `earliestAt` can be before `startedAt` when an earlier article arrives late.
- `sentiment`: the mean sentiment toward the entity over the posts, one vote per post. Null when no link has a score.

### Backfill

Both run at api start, one after the other, before `Reconcile`. Each takes a session advisory lock on its own connection and is safe to rerun.

1. `BackfillDuplicates` looks for an accepted or published match in the seven days preceding each legacy duplicate. Unmatched rows keep a null pointer.
2. `Backfill` replays the stored mentions of each post in order of `t`, with today's trust and relevance. Mentions come from non-depth `discovery_search_query_posts` rows. A pair already in an event is skipped.
3. A query's action resolves through `tag_aliases`, as `Discover` does. So merged tags keep their history.
4. A query whose posts split across events gets the event of its first post. Aliased queries are linked by `Join`.

Posts that never reached a search query have no stored mentions and join no event.

## Schema changes

All in [008_events.sql](../../internal/migrations/008_events.sql):

- `raw_posts.duplicate_of`, with a partial index. It is `ON DELETE SET NULL`.
- `events`: `id`, `entity`, `action`, `started_at`, `created_at`, `updated_at`.
- `event_posts`: `event_id`, `post_id`, `created_at`.
- `discovery_search_queries.event_id`.
- `event_change`, `event_post_change` and `duplicate_change`, and their cases in `change_data`.

No constraint ties `duplicate_of` to the status. The old api's resync sets a duplicate back to `pending` without clearing the pointer.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Event window | 7 days either side, inclusive | `EventWindow`. Matches the search dedupe window. |
| Relevance to join | 50 | `domain.RelevantThreshold`. |
| Who starts an event | Trusted posts | Untrusted content may only join. |
| Duplicate distance | 3 of 64 bits | Unchanged. |
| Duplicate window | 7 days | Unchanged. |

## Open questions

- Whether 7 days suits a slow happening such as a takeover. It forms one event per week of coverage.
- Whether events should span entities, so a deal between two companies is one event.
- Whether a large event needs paging on its detail.
