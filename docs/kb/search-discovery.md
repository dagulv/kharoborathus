# Search discovery

**Status:** done
**Related:** [discovered-ingest](discovered-ingest.md), [link-extraction](link-extraction.md), [trust-model](trust-model.md), [entities](entities.md)

## Summary

Searches the web with the Brave Search API for other sources on events found in trusted posts, when the event's action is a quality tag: news, press releases, company pages and filings. Jev filters results before anything is fetched. Both steps are links in the event chain. See [the design](../superpowers/specs/2026-11-08-event-driven-search-design.md).

## Current state

- [discover.go](../../internal/adapter/search/discover.go): `Discover` is step 3. Enrich calls it inside the transaction that saves a post. It returns new query ids and new `discovery_posts` ids.
- [store.go](../../internal/adapter/search/store.go): the queries behind `Discover` and `RunSearch`, and `QueueDepth`.
- [prompts/discovery.md](../../internal/adapter/search/prompts/discovery.md): the events part of enrich's DeepSeek prompt, as `EventsSystemPrompt` and `EventsUserPrompt`.
- [search.go](../../internal/adapter/search/search.go): `RunSearch` is step 4. It reads query ids from a channel, searches through [brave.go](../../internal/adapter/search/brave.go) and filters with [result_filter.go](../../internal/adapter/search/result_filter.go).
- `RunSearch` also runs a catch-up for queries the event chain left unfinished.

## Design

**Step 3: Discover.** Inside enrich's transaction, no extra LLM call.

1. A post is trusted when its source is enabled and `active`. Trusted posts queue their outbound links in `discovery_posts` with no query id. See [link-extraction](link-extraction.md).
2. Events here are mentions, see [events](events.md). They are grounded: the entity must be in the article and in the query. At most 5 events per post are kept.
3. An event's entity must resolve to one of the post's linked entities, by key, then alias, then name or term. Otherwise the event is dropped and logged.
4. Actions are normalized like tag keys and mapped through `tag_aliases`. Only active, enabled `quality` tags pass.
5. `normalized_entity` is the key of that linked entity, like `volvo_cars`.
6. A query with the same `normalized_entity` and `action` created within 7 days gets the post linked to it in `discovery_search_query_posts`. No new search. This holds for any post and any entity status.
7. Otherwise a new query is inserted only when the post is trusted, not posted more than 7 days ago, the entity is `active` or focused, and the post links it relevantly. A relevant link has relevance 50 or more, or NULL. Joining an existing query, as in step 6, has no such gate. A `query` text conflict links to the existing row and is not searched again.
8. A trusted post that links to a focused entity relevantly also queues a depth query, unless one for that entity was created within 7 days. Its action is `depth`, its text is the term the post names the entity by, and it links only to that post.
9. Turning focus on in the admin also queues a depth query, from the entity's newest relevantly linked post.
10. Right after `Discover`, enrich's transaction runs `Join`, which puts the post in an event for each relevant mention. It sets `event_id` on the post's queries of that entity and action when it is empty. Aliased queries count too. Search budgets, windows and `discovery_search_query_posts` do not change.
11. After commit, enrich sends new query ids with `Enqueue` and new `discovery_posts` ids with `EnqueueLink`. A full channel drops the id and logs it.

An advisory lock per entity and action, held until commit, keeps two posts from creating the same query.

**Step 4: RunSearch.** One query at a time, whenever an id arrives or the catch-up ticks.

1. Skip queries that are done or rejected, or whose entity is disabled. A searched query without `kept` goes straight to the filter.
2. Leave the query untouched while 200 or more `discovery_posts` are pending within 7 days, or 322 searches were paid in the last day. A depth query also waits while 50 depth searches were paid in the last day.
3. Search Brave in the language of the query's earliest linked post. A depth query uses freshness `pm`.
4. Save the raw results in `result.results`, even during shutdown, since Brave billed them.
5. Ask Jev about each result in its own call, five at a time. A depth result gets its own question, whether it substantially covers the entity. A result scoring 0.8 or more is kept.
6. Write the kept indexes to `result.kept`. Run the kept URLs through the outbound link filters, with the earliest linked post's domain as own domain.
7. Queue them in `discovery_posts` with the query id and that post as `from_post_id`. URLs already in `posts` or `discovery_posts` are skipped. New rows go to discovered ingest with `EnqueueLink`.

| `searched_at` | `result` | State | Paid |
|---|---|---|---|
| NULL | NULL | Not searched. | No |
| set | NULL | Rejected by Brave with 400 or 422. Never retried. | No |
| set | `results`, no `kept` | Searched, not filtered. | Yes |
| set | `results` and `kept` | Done. | Yes |

**Catch-up.** Every minute, in the same loop as the ids.

1. Take up to 10 queries from the last 7 days with no `searched_at`, or with `results` and no `kept`. These are ids dropped by a full channel, held back by a limit, or failed in the search or the filter.
2. Order: unfiltered paid results first, then event queries before depth queries. Then focused entities, then entity strength, then newest. Strength counts relevant links only.
3. Skip queries whose linked posts are all gone, and queries of disabled entities.
4. Stop at the first error.

Rules:

- 429, 5xx, unreadable responses and other errors leave the query untouched.
- A 422 with `SUBSCRIPTION_TOKEN_INVALID` is an error, not a rejection, so a bad key does not burn the queue.
- No results means no Jev call. `kept` is written as `[]`.
- Jev sees the entity, action, title, description, extra snippets, page age and hostname of one result, never its URL. The entity is passed with underscores as spaces.
- A result Jev fails on is dropped. Jev being unavailable, or failing on every result, fails the filter. The next try asks about every result again.
- Without `BRAVE_API_KEY` or a Jev key the search worker does not start. Without Jev, discovered ingest is off too.
- A query is searched and filtered in one pass.

### Brave Web Search request

```
GET https://api.search.brave.com/res/v1/web/search
X-Subscription-Token: <key>
Accept: application/json
```

| Param            | Value                                        |
| ---------------- | -------------------------------------------- |
| `q`              | `discovery_search_queries.query`             |
| `country`        | `SE`                                         |
| `search_lang`    | Post language, only when `sv` or `en`        |
| `freshness`      | `pw`. Depth queries use `pm`.                |
| `count`          | 20                                           |
| `result_filter`  | `web,news`                                   |
| `extra_snippets` | `true`                                       |

Results are read from `web.results` and `news.results` and deduplicated by URL. Fields used: `url`, `title`, `description`, `extra_snippets`, `page_age`, `meta_url.hostname`.

## Schema changes

In [001_init.sql](../../internal/migrations/001_init.sql):

- `discovery_search_queries`: `id`, `normalized_entity`, `action`, `query`, `searched_at`, `result`, `created_at`.
- `discovery_search_query_posts`: `query_id`, `post_id`. It links every post to the queries of its mentions.
- `discovery_search_queries.event_id`: the event of the query's entity and action, set by `Join`. A folded event repoints its queries.
- `discovery_posts`: queued URLs. See [discovered-ingest](discovered-ingest.md).
- `tag_aliases`: read to map actions. The tag merge writes it.

[004_entities.sql](../../internal/migrations/004_entities.sql) replaces `UNIQUE (query)` with a unique index on `query` where `action <> 'depth'`.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| `dedupeWindow` | 7 days | Same as freshness. |
| `maxKeywords` | 5 events per post | Caps queries from one post. |
| `maxKeywordQuery` | 100 characters | Longer event queries are dropped. |
| `braveCount` | 20 results | One call, the filter cuts the rest. |
| Freshness | `pw` | Same event, not old coverage. |
| `depthFreshness` | `pm` | A week between searches, a month of material. |
| `dailySearchBudget` | 322 | $50 a month at $5 per 1k queries over a 31-day month. |
| `dailyDepthBudget` | 50 | Inside the 322 cap, so events keep priority. |
| `maxPendingResults` | 200 | More would age out before discovered ingest gets to them. |
| `SearchQueue` | 100 | Channel buffer. |
| `catchUpBatch` | 10 a minute | Brave calls stay well under the daily cap. |
| `keepThreshold` | 0.8 | Same as the article check. |
| `filterWorkers` | 5 | Jev calls in flight per query. |
| `braveTimeout` | 20 seconds | Bounds one Brave call. |

## Open questions

- None. `country` stays `SE` until non-Swedish sources exist.
