# Change feed

**Status:** done
**Related:** [entities](entities.md), [trust-model](trust-model.md), [tag-lifecycle](tag-lifecycle.md), [source-lifecycle](source-lifecycle.md), [architecture](architecture.md)

## Summary

Public changes to posts, entities, links, sources, tags, events, duplicates and [graph edges](edges.md) carry ordered snapshots. Private people, their links and their events never consume positions. `GET /changes` serves them in commit order. Consumers replay the feed to build and follow their own copy. See [the design](../superpowers/specs/2026-11-25-change-feed-design.md).

## Current state

- [005_changes.sql](../../internal/migrations/005_changes.sql): the tables, the snapshot functions and the commit trigger.
- [change.go](../../internal/adapter/postgres/change.go): `ListChanges`, `Reconcile`, and the `record`, `recordRemoved` and `recordDuplicate` helpers.
- `ListChanges` orders by the numeric position. It once sorted the position as text, so a cursor skipped changes.
- [changes/route.go](../../internal/core/service/changes/route.go): the public `GET /changes`.
- [change.go](../../internal/core/domain/change.go): the kinds, the ops and the `Change` type.
- [main.go](../../cmd/main.go): runs `Reconcile` once at start, before the workers.
- Writes record changes in [post.go](../../internal/adapter/postgres/post.go), [entity.go](../../internal/adapter/postgres/entity.go), [source.go](../../internal/adapter/postgres/source.go) and [tag.go](../../internal/adapter/postgres/tag.go).

## Design

**Route.** `GET /changes?after=<cursor>&limit=<n>`.

- `after` is the id of the last change seen. Without it the feed starts at the first change. A malformed or negative cursor gives 400.
- `limit` follows the posts route. The default is 50 and the most is 200.
- The answer is `{ "changes": [...], "cursor": "..." }`. `changes` is never null.
- `cursor` is the last returned id, or `after` unchanged when nothing is new.
- A change is `{ "id", "kind", "op", "at", "data" }`. `id` is the position as text. `at` is when the writing transaction started. It is `now()`, not the commit time.
- The route is public, like the rest of the read API.

**Kinds.**

| Kind | Ref | Snapshot |
|---|---|---|
| `post` | post id | `id`, `url`, `lang`, `sourceId`, `domainId`, `domainUrl`, `title`, `shortContent`, `tags`, `authors`, `postedAt`, `fetchedAt`, `createdAt`, `updatedAt`, `source` |
| `entity` | entity id | `id`, `key`, `name`, `kind`, `status`, `enabled`, `tags`, `aliases`, `createdAt` |
| `post_entity` | post id and entity id joined by a colon | `postId`, `entityId`, `entityKey`, `relevance`, `sentiment`, `createdAt` |
| `source` | source id | `id`, `url`, `domainId`, `domainUrl`, `enabled`, `createdAt`, `trusted`, `status`, `origin` |
| `tag` | tag key | `key`, `status`, `enabled`, `aliases`, `createdAt` |
| `event` | event id | `id`, `entityId`, `entityKey`, `action`, `startedAt`, `createdAt`, `updatedAt` |
| `event_post` | event id and post id joined by a colon | `eventId`, `postId`, `createdAt` |
| `edge` | edge UUID | Endpoints, type, effective bounds, props, support assertion IDs, dispute flag and observation, creation and update times |
| `edge_assertion` | assertion UUID | Assertion and edge IDs, post ID, revision, quote, publication and recording times, statement, props, bounds and trust |
| `duplicate` | raw post id | `id`, `postId`, `url`, `sourceId`, `domainUrl`, `fetchedAt`, `source` |

- A `post_entity` snapshot carries the link's `relevance` and `sentiment`. NULL means no score. That covers links made before [010_relevance.sql](../../internal/migrations/007_relevance.sql) and links the old api writes during a deploy. It also covers scores the model leaves out. They never change, so a link gets no `updated` change.
- A post's `source` is `{ trusted, status, origin }` as it was when the post changed. `origin` is `discovered` when the source has a discovering post, otherwise `manual`.
- A post snapshot has no content and no entities. Its `tags` holds every stored key, proposed ones too. Consumers show the keys whose latest tag change is enabled and active.
- An entity snapshot has no terms and no focus. Its `tags` holds every linked tag key, proposed and disabled ones too. Consumers filter them by tag changes, and map a merged key through the tag's `mergedInto`.

- An event snapshot has no counts, since counts would rewrite the event on every new post. Consumers count `event_post` and `duplicate` changes. A removed event adds `mergedInto`, the survivor's id.
- A `duplicate` snapshot has the id of its raw post and `postId`, the post its original became. It reaches the feed only once that post exists. Saving the post records `duplicate created` for each duplicate that already points at it. A `duplicate` is created once and then updated. An `updated` follows a new original.
- An event and its memberships are recorded in the discovery transaction, after the post's own transaction has committed `post created`. `Join` creates events there, so `event created` comes before `event_post created`.
- An event merge records the events as described in [events](events.md).

**Ops.** `created`, `updated` and `removed`. Entity, tag, post-entity, event, event membership and graph records can be removed.

**Graph replay.** [Migration 012](../../internal/migrations/012_edges.sql) filters private snapshots before assigning positions. Reconcile compares the latest public operation with eligible state, including restored evidence. An edge precedes its new assertions. Withdrawals remove assertions before edges. Assertion tombstones contain only `assertionId`. Edge tombstones hold `id` and an optional `mergedInto`. Remove withdrawn evidence locally. Earlier snapshots already delivered remain part of the feed. Count distinct post IDs and follow endpoint enablement changes.

**Snapshots.**

- SQL functions build them: `post_change`, `entity_change`, `post_entity_change`, `source_change`, `tag_change`, `event_change`, `event_post_change` and `duplicate_change`. `change_data` picks one by kind.
- A `created` or `updated` snapshot is built at commit. It holds the transaction's final state.
- Outside the graph, a `removed` snapshot is built when the removal is recorded, so it has the row's last state.
- A merge records the removal before it moves anything. The snapshot keeps the old aliases.
- Each snapshot function sets its time zone to UTC. Timestamps render the same in every session.
- A removed entity or tag also carries `mergedInto`. It is the target's id for an entity and its key for a tag.

**What records a change.**

- A post insert records `post created`. A stale post a resync overwrites records `post updated`.
- Linking a post to an entity records `post_entity created`, and `entity created` when the entity is new. Promotion and admin edits to `enabled`, `kind`, `name` and tags record `entity updated`.
- An entity merge records `entity removed` with `mergedInto` first, then `post_entity created` for each link moved, `entity updated` for the target and `post_entity removed` for each link of the old entity. All of them commit together.
- A new source records `source created`. Approving or disabling one records `source updated`.
- A proposed tag records `tag created`. Promotion and enabling or disabling record `tag updated`.
- A tag merge records `tag removed` with `mergedInto`, and `tag updated` for the target.
- A tag merge rewrites `posts.tags` and records no post changes. Consumers apply `mergedInto` to the posts they hold.
- A source change moves trust and origin. Consumers apply it to the posts they hold from that source.

**Commit order.**

1. A write inserts a pending change with a null position, in the same transaction.
2. A deferred constraint trigger, `changes_flush`, fires at commit. The first call flushes every pending change of the transaction.
3. Created and updated changes of the same kind and ref fold into the first. Removed changes stay separate.
4. The flush adds the count to the one-row `change_clock`. It then gives the changes consecutive positions in the order they were recorded.
5. The clock row stays locked until commit, so positions follow commit order. A reader never sees a position before the changes below it.
6. The flush also fills in the snapshots.

**Reconcile.** `Reconcile` backfills the history and covers the deploy window.

1. It runs once at api start, in one transaction, before the workers and after the duplicate and event backfills.
2. It records `created` for every source, tag, entity, post, link, event, event membership and duplicate that has no change. Each kind goes in `created_at` order.
3. It records `updated` for every source, entity, tag, event and duplicate whose latest change differs from its current snapshot.
4. It records `removed` for every link, event and event membership whose latest change is not `removed` and whose row is gone.
5. It takes an advisory lock first. Two api instances starting together run it one after the other.

**Consumers.**

- Start with no cursor. Keep the cursor of the last page applied.
- A replayed change has the same id, so dedupe on it.
- Apply tag and source changes to the posts you hold. A post change does not repeat them.

## Operations

- On the first deploy of the feed, restart the api once after the old container is gone.
- The old api keeps writing after `Reconcile` ran. Those writes reach the feed only at the next start.
- The old api records no merges. Avoid admin merges during that deploy.

## Schema changes

All in [005_changes.sql](../../internal/migrations/005_changes.sql):

- `entities.id`, a UUID that never changes, with a unique index.
- `raw_posts.fetched_at` and `posts.fetched_at`. It is set when the content first arrives. A resync never moves it.
- `change_clock`, one row with the last position.
- `changes`, with `rec`, `pos`, `xid`, `kind`, `op`, `ref`, `data` and `created_at`.
- The snapshot functions, `source_trust`, `flush_changes` and the `changes_flush` trigger.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Page size | 50, at most 200 | The posts route's limits. |
| Retention | Forever | Consumers start from the first change. |

## Open questions

- A row created and removed in one transaction gives a removed change and a created change with null data.
