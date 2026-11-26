# Change feed

## Intent

Other services will consume Kharoborathus, each for its own domain. A market intelligence add-on is the first. They keep their own store and must follow every post and entity change without misses, and replay it safely.

Today they cannot. `GET /posts?after=` pages toward older posts by `coalesce(posted_at, created_at)`. A new post with an old or missing `posted_at` lands behind the cursor and is never seen. Entity changes, such as a promotion or a merge, are not visible at all.

This design adds a change feed: every write to a post, an entity, a link between them, a source or a tag becomes an append-only change row with a snapshot of the row as it was. It also adds three fields consumers need on every post: when Kharoborathus first fetched it, and its source's trust and origin. Entities get a UUID that never changes, so changes can point at them.

It is a general capability. Nothing in it is about markets.

## Goals

- `GET /changes?after=<cursor>` returns every change committed after the cursor, in commit order, and never skips one.
- Each change has a stable id, a kind (`post`, `entity`, `post_entity`, `source`, `tag`), an operation (`created`, `updated`, `removed`) and a snapshot.
- A change is never edited or deleted. A later change supersedes it.
- An entity merge says which UUID the removed entity now points to. A tag merge says which key the removed tag now points to.
- A change to a source or a tag is one change, not one per post. Consumers apply it to the posts they hold.
- Existing sources, tags, entities, posts and links appear as `created` changes, so a consumer can start from the beginning.
- Every post carries `fetchedAt` next to `postedAt`, and its source's `trusted`, `status` and `origin`.
- Every entity carries `id`, a UUID that never changes when its key, name or other fields do.

## Non-goals

- A pushed stream (SSE, WebSocket or webhooks). Consumers poll. A stream can be added on top of the same table later.
- Identifiers on entities, looking entities up by identifier, and same-name disambiguation. They come with listed companies.
- Post links (`same_event`, `duplicate_of`, `discovered`) and events in the feed. They come with that requirement, as new kinds.
- Relevance and sentiment per link. They come later as fields on `post_entity` snapshots.
- Removing posts. Nothing deletes a post today. `removed` exists in the format for entities and links, and for posts later.
- Authentication. The feed is public like `GET /posts`.

## Anti-goals

- A missed change. If a row was written, a consumer that polls from any earlier cursor sees it.
- A rewritten history. A consumer that stores every change has a point-in-time copy.
- Changes out of order. Applying them in feed order leaves the consumer with the state Kharoborathus had.
- A change written outside the transaction of the write it describes. Either both commit or neither does.

## Approaches

- **A. A change table, polled. Picked.** One `changes` row per write, in the same transaction, with a snapshot. `GET /changes` reads it. Any cursor can be replayed, it fits the event chain, and a stream can sit on top later. It costs one extra insert per write.
- **B. A change number on `posts` and `entities`.** Fewer parts, but a merged or deleted entity leaves no row, and an update overwrites the previous state. It cannot keep history.
- **C. Push only, through LISTEN/NOTIFY.** A consumer that is down misses changes, so it needs A for replay anyway.

## Design

### Commit order

A sequence taken at insert time can skip rows. Transaction 1 takes 10, transaction 2 takes 11 and commits first. A reader sees 11, moves its cursor past 10, and never sees 10.

Ordering by transaction id avoids the skip but not reordering. An xid is assigned at a transaction's first write. Enrich writes the post, then waits on entity locks. Two enrich workers naming the same new entity can then appear in the feed as a link and a promotion before the entity's creation.

So changes take their position at commit:

1. Each write inserts a pending `changes` row, with no position, in its own transaction.
2. A deferred constraint trigger on `changes` runs at commit. It collapses the transaction's pending rows, bumps a one-row clock, `UPDATE change_clock SET pos = pos + n`, gives the rows the positions it reserved, and builds their snapshots.
3. The clock row stays locked until commit. The next flush waits for it, so positions follow commit order and a reader never sees a position before an earlier one is visible.

The trigger means no write can forget the flush.

The lock is held only from the flush to the commit. Writes are few: 5 enrich workers and admin edits.

The position is a plain number in the database, so it survives `pg_dump` and a restore. An xid would restart low and hide every new change behind old cursors.

### Schema

`005_changes.sql`:

```sql
ALTER TABLE entities ADD COLUMN id UUID NOT NULL DEFAULT gen_random_uuid();
CREATE UNIQUE INDEX entities_id_idx ON entities (id);

-- Set once, when the content first arrives. A resync never moves it.
ALTER TABLE raw_posts ADD COLUMN fetched_at TIMESTAMPTZ;
-- The default keeps the running api's inserts working until the new code ships.
ALTER TABLE posts ADD COLUMN fetched_at TIMESTAMPTZ NOT NULL DEFAULT now();

CREATE TABLE change_clock (pos BIGINT NOT NULL);
INSERT INTO change_clock VALUES (0);

CREATE TABLE changes (
  rec BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY, -- order within a transaction
  pos BIGINT UNIQUE, -- set at commit
  xid xid8 NOT NULL DEFAULT pg_current_xact_id(),
  kind TEXT NOT NULL, -- post | entity | post_entity | source | tag
  op TEXT NOT NULL, -- created | updated | removed
  ref TEXT NOT NULL, -- post, entity or source id, tag key, or post id and entity id joined by a colon
  data JSONB, -- set at record for removed, at commit otherwise
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX changes_pending_idx ON changes (xid) WHERE pos IS NULL;
CREATE INDEX changes_ref_idx ON changes (kind, ref, pos DESC);
```

`raw_posts.created_at` cannot serve as the fetch time. `SaveContent` and `Reclaim` reset it to `now()`, so it holds the latest fetch.

The key stays the primary key of `entities`. Every table that references an entity keeps using the key. The UUID is the public, stable id.

### Snapshots

A snapshot is the row as consumers see it, built in SQL by functions defined in the migration: `post_change(id UUID)`, `entity_change(id UUID)`, `post_entity_change(post_id UUID, entity_id UUID)`, `source_change(id UUID)` and `tag_change(key TEXT)`, all returning `JSONB`. The flush and the reconcile both call them, so there is one definition. A later shape change is a new migration with `CREATE OR REPLACE FUNCTION`.

Snapshots are built at flush, so they hold the transaction's final state. A tag that enrich promotes after saving the post is in the post's snapshot. A removed entity is the exception: its snapshot is taken before the delete.

**Post**: `id`, `url`, `lang`, `sourceId`, `domainId`, `domainUrl`, `title`, `shortContent`, `tags`, `authors`, `postedAt`, `fetchedAt`, `createdAt`, `updatedAt`, `source`.

- `tags` holds every tag key stored on the post, proposed ones included. Consumers show the ones whose latest tag change is enabled and active, as `GET /posts` does. A promotion then needs no post change.
- `source` is `{ "trusted": bool, "status": text, "origin": "manual" | "discovered" }` as it was when the post changed. Later trust comes from source changes.
- No `content`. Lists leave it out today too. A consumer reads it from `GET /posts/{id}`.
- No entities. Each link is its own `post_entity` change.

**Entity**: `id`, `key`, `name`, `kind`, `status`, `enabled`, `tags`, `aliases`, `createdAt`.

- `status` and `enabled` are in, so consumers see promotions and disables. `focus` stays out, as in the public API.
- `tags` holds enabled, active tag keys, like `GET /entities`.
- Terms stay out. A new term is saved on almost every link, and would make an update per post.
- A `removed` entity snapshot is its last state plus `mergedInto`, the target's UUID.

**Post entity**: `postId`, `entityId`, `entityKey`, `createdAt`.

**Source**: `id`, `url`, `domainId`, `domainUrl`, `enabled`, `status`, `trusted`, `origin`, `createdAt`.

**Tag**: `key`, `status`, `enabled`, `aliases`, `createdAt`.

- A `removed` tag snapshot is its last state plus `mergedInto`, the target's key.
- A tag merge rewrites `posts.tags` from the source key to the target. It records no post changes. Consumers apply `mergedInto` to the posts they hold.

### What records a change

| Write | Code | Change |
|---|---|---|
| Post inserted | `SavePost` | `post created` |
| Stale post overwritten by a resync | `SavePost` | `post updated` |
| Entity created by a trusted post | `linkEntity` | `entity created` |
| Post linked to an entity, when the row is new | `linkEntity` | `post_entity created` |
| Entity promoted, when the status changed | `promoteEntity` | `entity updated` |
| Admin patch that changes `enabled`, `kind` or `name` | `PatchEntity` | `entity updated` |
| Admin sets an entity's tags | `SetEntityTags` | `entity updated` |
| Merge: each link moved to the target that did not exist | `MergeEntities` | `post_entity created` |
| Merge: each link of the source | `MergeEntities` | `post_entity removed` |
| Merge: the source entity | `MergeEntities` | `entity removed` with `mergedInto` |
| Merge: the target, which always gains the source key as an alias | `MergeEntities` | `entity updated` |
| Source added by the admin | `CreateSource` | `source created` |
| Source proposed by discovered ingest | `CreateProposed` | `source created` |
| Source approved or disabled | `ReviewSource` | `source updated` |
| Tag proposed by enrich, when the row is new | `SaveProposals` | `tag created` |
| Tag promoted, when the status changed | `PromoteTags` | `tag updated` |
| Tag enabled or disabled, when it changed | `SetTagEnabled` | `tag updated` |
| Tag merge: the source tag | `MergeTag` | `tag removed` with `mergedInto` |
| Tag merge: the target, which gains the source key as an alias | `MergeTag` | `tag updated` |

- `SavePost` tells insert from update with `RETURNING (xmax = 0)`.
- `linkEntity` and the merge use `RETURNING` on their inserts, so a conflict records nothing.
- A focus-only patch records nothing.
- Several records of one row in one transaction flush as one change, with the first operation. An entity created and promoted by the same post is one `entity created` with status `active`.

### Reconcile at startup

CI migrates prod while the old api still runs, so a migration must work with it. The old code writes rows without changes until the new api starts.

On start, before its workers, the api records:

1. `created` for every source, tag, entity, post and `post_entities` row with no change, in that order, by `created_at`.
2. `updated` for every source, tag and entity whose latest change differs from its current snapshot.
3. `removed` for every link whose latest change is not `removed` and whose row is gone.

The first start after the migration records the whole history this way, so the migration holds no backfill. Later starts find nothing, unless a deploy window left a gap. A resync of a post during that window is the one write it cannot see. It shows up at the post's next change.

### Fetch time

- `SaveContent` sets `fetched_at = COALESCE(fetched_at, now())`. `Reclaim` leaves it.
- `SavePost` copies the raw post's `fetched_at` onto the post.
- The migration backfills `raw_posts.fetched_at` from `created_at` where content exists, and `posts.fetched_at` from the earlier of the raw post's `created_at` and the post's `created_at`, joined by url. A post without a raw post keeps its own `created_at`.
- For resynced rows the backfill is later than the real first fetch. That is the best the data allows. Posts the old api inserts in the deploy window get their enrich time.

### Source trust and origin

- `trusted` is `enabled AND status = 'active'`, the rule of `PostStore.Trusted`.
- `status` is the source's `proposed`, `active` or `flagged`.
- `origin` is `discovered` when the source has a `source_discovered_by_post` row, which only `CreateProposed` writes, and `manual` otherwise.

### Public API

`GET /changes?after=<cursor>&limit=<n>`

- `after` is the `pos` of the last change seen. Without it the feed starts from the first change. A malformed cursor is a 400.
- `limit` follows the posts route: default 50, at most 200.
- Answers `{ "changes": [...], "cursor": "..." }`. `cursor` is the last returned change's `pos`, or `after` unchanged when nothing is new. It is never null.
- Each change is `{ "id": "<pos>", "kind", "op", "at": created_at, "data": snapshot }`. `id` is unique and stable, so a consumer can dedupe a replay.

`GET /posts` and `GET /posts/{id}` gain `fetchedAt` and `source`. `GET /entities` and `GET /entities/{key}` gain `id`.

### Docs

- A new `docs/kb/change-feed.md` page, linked from the index.
- `entities.md`: the UUID, and merges in the feed.
- These pages describe schema the fold in `d1b99ca` dropped, such as `post_links`, `discovery_events`, `sources.origin`, `dormant`, `fetch_failures`, `status_changed_at`, `FlagSources` and `Revive`. Mark what is not built: `post-linking.md`, `trust-model.md`, `source-lifecycle.md` and `rollout.md`.

## Calls made without asking

- Positions come from a commit clock set by a deferred trigger, not a sequence or the xid, so the feed keeps commit order and survives a restore from a dump.
- The history is recorded by a reconcile at startup instead of a migration backfill. It also covers the deploy window.
- Snapshots are built by SQL functions, a first in this repo, so the flush and the reconcile share one definition.
- Post snapshots leave out `content` and entities. Links are their own kind.
- Post snapshots carry every stored tag key, and keep the source as it was when the post changed.
- Tags are referred to by key, since they have no other id. A merge is the only way a key goes away, and it says where.
- Entity snapshots leave out terms and focus.
- The feed is public, like the rest of the read API.
- Changes are kept forever. They are the history consumers start from.
- The trusted rule follows the code: `enabled AND status = 'active'`.

## Left to the builder

- Package layout: a `changes` service package with its route, next to `posts` and `entities`, and the store in `internal/adapter/postgres`.
- Index choices beyond the ones above.
- Test layout.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Page size | 50, at most 200 | The posts route's limits. |
| Retention | Forever | Consumers bootstrap from the start. |

## Open questions

- None.
