# Enrich

**Status:** done
**Related:** [categories](categories.md), [quality-gate](quality-gate.md), [search-discovery](search-discovery.md), [tag-lifecycle](tag-lifecycle.md), [trust-model](trust-model.md), [entities](entities.md)

## Summary

Enrichment publishes summaries, tags and linked entities off peak. A separate worker processes discovery after commit.

## Current state

- [enrich.go](../../internal/core/service/enrich/enrich.go) processes one claimed revision.
- [run.go](../../internal/core/service/enrich/run.go) runs five workers on DeepSeek’s schedule.
- [prompts/enrich.md](../../internal/core/service/enrich/prompts/enrich.md): one DeepSeek prompt for the summary, tag proposals, entities and events.
- [tags.go](../../internal/core/service/enrich/tags.go): two-stage Jev scores categories, then classifiable tags.
- Stores: [raw_post.go](../../internal/adapter/postgres/raw_post.go), [post.go](../../internal/adapter/postgres/post.go), [tag.go](../../internal/adapter/postgres/tag.go), [entity.go](../../internal/adapter/postgres/entity.go).

## Design

1. Step 1 stores `raw_posts.content` as JSON with `content`, `title`, `authors` and `posted_at`, and `lang` as its primary subtag. Content that is clearly Swedish or English overrides the declared language.
2. Each worker claims one due `accepted` row for ten minutes. The database lock ends before external calls start.
3. A resync invalidates older claims. Publication checks the revision, status and claim ID before writing any changes.
4. Jev runs in two stages before DeepSeek, see [categories](categories.md). Categories score first, and 0.5 or more matches. A tag whose categories all missed is dropped. The other classifiable tags score next, and 0.8 or more tags the post. Both stages ask in batches of 50. A classifiable tag is enabled and active, or proposed and recent. Without Jev, posts get proposed keys only.
5. One DeepSeek call returns the summary, up to 5 tag proposals, up to 8 entities and up to 5 events.
6. One transaction:
   - Trusted posts save their proposals: new keys become `proposed` tags with their categories, and proposed keys get their term and go on the post.
   - The post is saved. An empty summary falls back to a 280-character excerpt.
   - Proposed tags on the post are checked for promotion.
   - Entities are linked, see [entities](entities.md).
   - The transaction marks the revision `published`, clears retry state and stores event and entity inputs in `post_discovery`.
7. [Discovery](search-discovery.md) processes the latest queued version. A discovery failure retries independently without calling DeepSeek again.

Rules:

- Article-specific errors leave work in its current stage and delay it by 1, 2, 4, 8, 16, 32 and then 64 minutes. The tenth failure sets `failed`. A provider outage, shutdown or closed schedule does not consume an attempt.
- `posts.tags` holds active and proposed keys. The feed shows only enabled, active ones. Promotion counts support from proposed ones.

## Schema changes

[006_article_flow.sql](../../internal/migrations/006_article_flow.sql) migrates old publication timestamps to explicit revision and status fields. Previously failed enrichment with retries left becomes accepted again.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Summary | 1 to 3 sentences, by article length | No hard cap. The feed shows it under the title. |
| Excerpt fallback | 280 characters, `excerptLen` | Old excerpt. |
| Tag proposals | 5, `maxProposals` | Old tag generator. |
| Entities | 8 | See [entities](entities.md). |
| Jev category threshold | 0.5, `categoryThreshold` | Recall over precision. |
| Jev tag threshold | 0.8, `tagThreshold` | Old tagger. |
| Jev questions per request | 50, `tagsPerRequest` | Shared by both stages. |
| Claim duration | 10 minutes | Crash recovery. |
| Workers | 5, `workers` | Same as the source pipeline. |
| Failed attempts | 10 per stage | Manual resync starts a new revision. |

## Classifier evaluation

[TestClassifierQuestionBudget](../../internal/core/service/enrich/tags_test.go) uses the seeded 18 categories and 137 tags with simulated scores. No category match took one request with 18 questions. Automotive alone took two requests with 25 questions. Matching all categories took four requests with 155 questions. Empty tag sets cost no calls. Categories without candidate tags are skipped.

Jev scores existing tags for all sources. DeepSeek proposes at most five topics, and only trusted sources can add proposals. Replacing the classifier with those proposals would change both coverage and trust rules. These counts measure request volume only. Comparing accuracy and monetary cost requires labeled articles and live provider usage.

## Checking whether proposals can replace classification

[Compare saved tag results](compare-article-tags.sql) with a read-only query on the logs. It matches Jev tag questions to DeepSeek proposals by raw article ID and counts exact normalized keys from the current active vocabulary. It omits proposed tags and measures agreement with the existing classifier. It cannot establish editorial accuracy. Check the number of articles with tag questions before drawing conclusions. Repeated attempts for the same article can affect comparisons.
