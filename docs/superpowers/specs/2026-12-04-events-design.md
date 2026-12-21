# Events

## Intent

Many articles report one real-world happening, such as Volvo Cars publishing its Q3 report: a press release, a wire item republished on several sites, a Reuters article and a Dagens industri analysis. Kharoborathus stores them as unrelated posts, and it drops the republished duplicates in step 1.

That loses two things consumers need:

- **How widely a happening is covered.** Eight sites running one wire item, and which source had it first, are signals. Step 1 throws both away.
- **One group per happening.** A consumer cannot ask for every article about Volvo Cars' Q3 report, or the time since Volvo Cars' last report. Novelty, event pages and timelines all need that group.

This design adds two things. A **duplicate** keeps a pointer to the raw post it repeats, instead of being dropped. An **event** groups the posts about one entity and one action within a window. Both go into the change feed.

It is a general capability. Nothing in it is about markets.

The market add-on is the first consumer. Comparable products ship the same idea: Event Registry and Perigon put an event or story id on every article, and Google, Ground News, Particle and Techmeme show one item with its sources.

## Terms

- **Event.** One entity, one action and a start time, with the posts about it. Volvo Cars, `reports_earnings`, from 2026-10-23.
- **Event mention.** What enrich extracts from one post today and calls an event: an entity, an action and a search query. Code and docs that mean a mention are renamed to say so. The JSON field in the DeepSeek answer stays `events`, so the prompt and the model's output do not change.
- **Duplicate.** A raw post that step 1 found to be nearly the same text as an earlier raw post. That earlier raw post is its original. Today a duplicate is only a status. This design adds the pointer.

## Goals

- A duplicate stores a pointer to its original, not only the `duplicate` status.
- A duplicate is served with the post its original became, with its own url, source and fetch time.
- A post joins one event for each entity and action it has a matching event mention for, where it is about that entity. Most posts join one event. A post can join several, or none. A Volvo Cars article that reports earnings and a dividend joins both Volvo Cars events.
- An event has a permanent id that never changes, even when an earlier post arrives later.
- An event's window follows the time of its posts, not the time they were fetched. Backfilled articles form their own events.
- Events, a post joining an event, and duplicates are changes in the change feed.
- The public API serves events with their posts, duplicates and counts.

## Non-goals

- A title or summary per event. Posts keep theirs. An event holds no text.
- Links between posts: `discovered`, `follows_up` and `translation_of`. `discovery_related_posts` stays unwritten.
- Replacing search grouping. `discovery_search_queries` and `discovery_search_query_posts` keep working as today. A query only gains a pointer to its event.
- Event pages in the public web app.
- Pushed delivery.
- Changing the duplicate threshold, window or simhash.

## Anti-goals

- A post joining an event through a passing mention. Only a link at or above `domain.RelevantThreshold` counts.
- A duplicate counted as an independent post. Duplicates never add tags, entities, promotion support, searches or a sentiment vote.
- An event id that changes or is reused.
- A membership or a duplicate written outside the transaction that caused it, or missing from the change feed.
- An untrusted source starting events. Untrusted posts may only join.

## Approaches

### What an event is

- **A. A new `events` table. Picked.** One row per entity, action and window, with a permanent id. Posts join through `event_posts`. Stable ids, and events stay apart from search budgets and depth queries. It costs two tables, new change kinds and work in merges.
- **B. Treat `discovery_search_queries` rows as events.** They already group posts by entity and action for 7 days. Rejected: only trusted, recent posts on active or focused entities can start a group, depth queries share the table, the window counts from now, and deleting a query would delete an event.
- **C. Pairwise links in `discovery_related_posts`,** as [post-linking](../../kb/post-linking.md) designed them. The earliest post anchors a group. Rejected: the group id moves whenever an earlier post arrives, and every consumer must rebuild groups from links.

### What a duplicate is

- **Duplicates with a pointer. Picked.** A duplicate stays a raw post with a pointer to its original. It is never enriched and never becomes a post. Every counter that reads `posts` or `post_entities` stays correct without change. It also handles the common case where the original still waits for off-peak enrich when the duplicate arrives.
- **Duplicates as posts** that reuse the original's enrich. Rejected: a wire item on three domains would count as three posts toward tag and entity promotion, and every feed and counter would need to exclude them.

### Naming

"Stories" was rejected. "Events" was picked because it matches what enrich already extracts and what Event Registry calls the same group. The per-post ones become event mentions.

"Copy" and "reprint" were considered for duplicates. "Duplicate" was kept because it is the existing status name.

### The duplicate status

The `duplicate` status stays next to `duplicate_of`:

- Status is the pipeline's state. Every worker, the retry job and the admin filter read it. A duplicate needs a final state that is neither accepted nor rejected.
- `duplicate_of` can be empty while the status is `duplicate`: rows from before this design until the history backfill finds their original, and rows whose original was deleted.
- `discovery_posts` uses `duplicate` for a different case, a link that redirects to a stored url. It has no pointer and does not change.
- No check constraint ties the two columns. The old api's resync sets a duplicate back to `pending` without clearing `duplicate_of`, so a constraint would break it during a deploy. The new api always writes both together.

## Design

### Duplicates

1. `HasDuplicate` in [raw_post.go](../../../internal/adapter/postgres/raw_post.go) becomes a lookup that returns the matching raw post's id. It keeps today's rule: an earlier raw post within 7 days, at most 3 bits apart.
2. When several raw posts match, the original is the earliest by `(created_at, id)`.
3. When the match is itself a duplicate, its original is used instead, so every duplicate points at a raw post that is not a duplicate.
4. The check skips raw posts whose `duplicate_of` is the raw post being checked. A resync moves `created_at` to now, so without this an original would find its own duplicates and point at itself.
5. If a resynced original still matches another raw post and becomes a duplicate, its duplicates are repointed to the new original, each recorded as `duplicate updated`.
6. `checkQuality` stores the pointer in `raw_posts.duplicate_of` and sets the status to `duplicate`, in one update. The `duplicate_check` trace step's output gains `duplicateOf`.
7. A duplicate whose original was rejected, failed or is missing is still stored. It is served only if its original becomes a post.
8. A raw post and the post it became share a url, as the admin join already assumes. A duplicate's post is the post whose url is its original's url.
9. Resync clears `duplicate_of` together with the simhash, and step 1 sets it again.

### Event membership

Enrich decides membership inside the transaction that saves the post, next to `Discover` in [discover.go](../../../internal/adapter/search/discover.go). It uses the mentions `Discover` already resolves: grounded in the text, a quality action, and matched to one of the post's linked entities.

For each resolved mention:

1. Skip it unless the matched link is relevant, by `LinkedEntity.IsRelevant`.
2. Take the post's time `t`. It is `posted_at`, or `fetched_at` when the post is undated or dated after its fetch.
3. Take the existing advisory lock on the entity and action.
4. Find events with the same entity and action whose `started_at` is within 7 days of `t`, before or after. Pick the one whose `started_at` is closest to `t`. Ties go to the earlier event.
5. When one is found, insert the `event_posts` row.
6. When none is found and the post is trusted, create an event with `started_at = t`, then insert the row.
7. When none is found and the post is untrusted, do nothing.

Rules:

- `started_at` is the time of the post that created the event, and it never moves. A post dated earlier still joins, and the API shows the earliest post time as `earliestAt`.
- An event is only created when no event of its entity and action starts within 7 days. So any two events of one entity and action start more than 7 days apart, and no event ever needs merging on the live path.
- Old and backfilled posts create events too. Unlike searches, events have no recency limit, because `t` sets the window.
- Proposed entities get events like active ones. Consumers already filter entities by their entity changes.
- A disabled entity gets no new events or members.
- Membership is never removed, except by a merge. A resync that re-enriches a post adds memberships and removes none.
- Sorting mentions by entity and action before locking stays, so two posts cannot deadlock.

### Search queries

- `discovery_search_queries` gains `event_id`. When `Discover` creates or links a non-depth query for a mention that also joined an event, it sets `event_id` if it is empty.
- Search budgets, windows, ordering and `discovery_search_query_posts` do not change.

### Merges

An entity or tag merge can make two events the same happening.

1. **Entity merge.** Every event of the old entity moves to the target, recorded as `event updated`.
2. **Tag merge.** Every event whose action is the old tag moves to the target tag, recorded as `event updated`.
3. After either move, the events of each affected entity and action are walked in `started_at` order. Each event that starts within 7 days of the last kept event is merged into it. Otherwise it is kept. This restores the rule that two events start more than 7 days apart, and the result does not depend on merge order.
4. A removed event records `event removed` with `mergedInto` first, before anything moves. Each moved post records `event_post created` on the survivor and `event_post removed` on the old event. A post already in the survivor only records the removal.
5. The survivor keeps its own `started_at` and records `event updated`.
6. A tag merge today does not update `discovery_search_queries.action`. That stays as it is. Only events follow tag merges.

### Change feed

Three new kinds, recorded with the existing `record` and `recordRemoved` helpers in [change.go](../../../internal/adapter/postgres/change.go):

| Kind | Ref | Ops | Snapshot |
| --- | --- | --- | --- |
| `event` | event id | created, updated, removed | `id`, `entityId`, `entityKey`, `action`, `startedAt`, `createdAt`, `updatedAt`. A removed event adds `mergedInto`. |
| `event_post` | event id and post id joined by a colon | created, removed | `eventId`, `postId`, `createdAt` |
| `duplicate` | raw post id | created, updated | `id`, `postId`, `url`, `sourceId`, `domainUrl`, `fetchedAt`, `source` as in post snapshots |

Rules:

- An event snapshot holds no counts. Counts would rewrite the event on every new post. Consumers count `event_post` and `duplicate` changes.
- Post snapshots do not change.
- A duplicate reaches the feed only once its original is a post, so `postId` is always set. When a duplicate arrives and its original's post exists, record `duplicate created` at once. When enrich saves a post, record `duplicate created` for every duplicate that points at its raw post.
- `Reconcile` on start covers the new kinds, as it does for the others, so history and writes by the old api during a deploy reach the feed.
- A post that joins an event in the transaction that creates the post records `post created`, then `event created` if the event is new, then `event_post created`. Positions follow commit order as today.

### API

Public, like the other read routes.

- `GET /posts` and `GET /posts/{id}`: each post gains `events`, the ids of the events it belongs to, and `duplicateCount`.
- `GET /posts?event=<id>`: the posts of one event.
- `GET /events`: filters `entity`, `action`, and `limit` and `after` as the posts route uses them. Newest `startedAt` first. Each item has the event fields and its counts.
- `GET /events/{id}`: the event, its counts, its first report, and its posts and duplicates without content.

Counts and derived fields, worked out when served:

- `postCount`, `duplicateCount`, and `sourceCount`: distinct sources across posts and duplicates.
- `trustedSourceCount`: of those, sources trusted now.
- `firstReport`: the post or duplicate with the earliest fetch time, with its url, source and whether it is a duplicate.
- `earliestAt` and `latestAt`: the earliest and latest post time `t` in the event. `earliestAt` can be before `startedAt` when an earlier article arrives late.
- `sentiment`: the mean sentiment toward the event's entity over its posts' links, one vote per post. Null when no link has a score. Duplicates have no vote.

A removed event answers `GET /events/{id}` with 404. Consumers learn where it went from the change feed.

The API serves an event only when its entity is enabled and active and its action tag is enabled and active, the same rule `GET /posts` uses for entity and tag links. Otherwise `GET /events/{id}` answers 404 and the event is left out of lists and of a post's `events`. The change feed carries every event, as it carries every entity and tag.

### Admin

- The post trace shows a duplicate's original as a link.
- Nothing else in the admin changes in this step.

## Schema changes

A new migration, `008_events.sql`:

```sql
ALTER TABLE raw_posts ADD COLUMN duplicate_of UUID REFERENCES raw_posts (id) ON DELETE SET NULL;
CREATE INDEX raw_posts_duplicate_of_idx ON raw_posts (duplicate_of) WHERE duplicate_of IS NOT NULL;

CREATE TABLE events (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  entity TEXT NOT NULL REFERENCES entities (key) ON DELETE CASCADE,
  action TEXT NOT NULL REFERENCES tags (key) ON DELETE CASCADE,
  started_at TIMESTAMPTZ NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX events_entity_action_idx ON events (entity, action, started_at);

CREATE TABLE event_posts (
  event_id UUID NOT NULL REFERENCES events (id) ON DELETE CASCADE,
  post_id UUID NOT NULL REFERENCES posts (id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (event_id, post_id)
);

CREATE INDEX event_posts_post_idx ON event_posts (post_id);

ALTER TABLE discovery_search_queries ADD COLUMN event_id UUID REFERENCES events (id) ON DELETE SET NULL;
```

Plus the snapshot functions `event_change`, `event_post_change` and `duplicate_change`, and their cases in `change_data`.

The migration must work with the old api still running, as every migration does. The old api writes no duplicates or events. `Reconcile` and the history backfill below catch up what it wrote.

### History

A one-off backfill after the migration, run by the api at start like `Reconcile`, and safe to rerun:

1. **Duplicates.** For every raw post with status `duplicate` and no `duplicate_of`, find its original with the same rule as step 1.
2. **Events.** Existing non-depth `discovery_search_query_posts` rows give each post its stored mentions: the query's entity and action. Replay the live membership rule over those posts in order of `t`, with today's trust and relevance. Only trusted posts start events, and each window follows `t`. A query whose posts all joined one event gets that `event_id`. A query whose posts split across events keeps the event of its earliest post.

Posts that never reached a search query have no stored mentions, so they join no event. Rerunning enrich for them is out of scope.

## Defaults

| Parameter | Value | Why |
| --- | --- | --- |
| Event window | 7 days either side of `started_at` | Matches the search dedupe window. One report cycle per window. |
| Relevance to join | `domain.RelevantThreshold`, 50 | The rule step 4 uses everywhere. |
| Duplicate distance | 3 of 64 bits | Unchanged. |
| Duplicate window | 7 days | Unchanged. |
| Who starts an event | Trusted posts only | The trust model. Untrusted content may only join what trusted content found. |

## Left to the builder

- Go names for events, mentions and duplicates, and where the membership code lives, as long as it runs in the enrich transaction.
- Renaming `Keyword` and other mention identifiers. The DeepSeek JSON field stays `events`.
- Query shapes and any extra indexes for the API counts.
- Whether the history backfill is a function in `Reconcile` or its own start step.

## Open questions

- Whether a 7-day window suits slow happenings such as a takeover that runs for months. Those would form one event per week of coverage.
- Whether events should later span entities, so a deal between Volvo Cars and Geely is one event instead of one per company.
