# Extraction

**Status:** done
**Related:** [architecture](architecture.md), [source-lifecycle](source-lifecycle.md), [discovered-ingest](discovered-ingest.md)

## Summary

One `Extractor` port reads each field of a post from html: feed page links, content, title, authors and postedAt. It also gives a listing's next page for [backfill](backfill.md). Each field has its own LLM-generated CSS rule per domain, so one bad selector cannot spoil the others.

## Current state

[extract.go](../../internal/core/port/extract.go) defines the port. The html adapter in [extract/html](../../internal/adapter/extract/html) holds the rules, sampling, generation and checks. Core calls it from the `Extract` step in [extract.go](../../internal/core/service/source/extract.go). The page fetcher calls `Links` in [page.go](../../internal/adapter/fetcher/page.go) and `Next` in [paging.go](../../internal/adapter/fetcher/paging.go). Core never sees a rule type.

## Design

Reading a field:

1. Read the field's rule from `domains.metadata.extract`.
2. Apply it. Title and authors read the text of the match. postedAt reads `datetime`, then `content`, then the text.
3. Without a content rule, the extractor prefers a unique WordPress `.entry-content` or `.wp-block-post-content` container. It removes sharing, related-post and comment widgets and keeps reference lists. Otherwise it scores nodes by text density. A content rule that matches nothing or several nodes fails the checks.
4. Other fields fall back without a rule, with a stored abstain, or when the rule matches nothing:
   - title: `h1`, `og:title`, then the `title` meta or `<title>`.
   - authors: `author`, `article:author` meta.
   - postedAt: `time[datetime]`, `article:published_time` and `datePublished` meta, `datePublished` in JSON-LD, then a date in the url. A url date must fall between 2000 and now, and a month-only one counts as the end of that month, capped at now.
5. A missing rule adds the page to the domain's sample pool.

The `Extract` step per article:

1. Resolve the domain from the final url, since a redirect can leave the host.
2. Call `Content`. Its result replaces the fetcher's content only when it passes the checks and has more text.
   - A numbered WordPress post can supply its complete body through its same-origin alternate post endpoint. The canonical link must match. The longer body must pass the usual checks.
   - The extractor keeps figure captions and checks the end of the prose when a caption has no terminal punctuation.
   - The trace records `contentSource` as `page` or `feed`. Feed includes archive input.
3. Call `Title`, `Authors` and `PostedAt` only for fields the fetcher left empty.
4. Stop the post as `missing` when it still has no content.

Generating rules:

1. Article fields share one pool of 8 pages per domain. The model sees 3 and the rule is checked on the other 5. A new pool starts from the domain's newest stored pages.
2. A field is generated only once a call asked for it. Feeds that carry their own authors never trigger an authors rule.
3. When the pool is full and the LLM schedule allows it, each requested field is generated and saved on its own. One generation runs at a time.
4. Each generation tries temperatures 0.2, 0.6 and 1.0. A field rule takes the first that passes. A content rule takes the passing one that removes the most.
5. Links keep their own flow, see [source lifecycle](source-lifecycle.md): one listing first, else 3 listings 30 minutes apart.
6. The pagination rule is learned for backfill, see [backfill](backfill.md).

Rules:

- Content checks fail a page on paywall text, short or long output, high link density, a repeated title or unterminated text.
- A content rule must keep 95% of the generic extraction's paragraphs on every held-out page and remove something.
- A title, authors or postedAt rule must find a value on 3 of the 5 held-out pages. Every value found must be sane: titles of 5 to 300 characters, at most 10 authors of 2 to 100 characters, and no date more than a day ahead.
- Selectors may only use names seen in the sample pages, and generated class names are refused.
- An abstained title, authors or postedAt rule is stored when no attempt passed. It means the site does not show that field, and it is not asked again.
- An abstained or failed content or link rule waits 24 hours before a retry. So does a failed title, authors or postedAt rule.
- An unavailable LLM keeps the samples for the next try.
- Saving one field's rule merges its key, so it never drops another field's rule.
- Sampling and failure state live in memory. After a restart a pool reseeds from stored pages, and failed fields may retry at once.

## Schema changes

None. Rules live in the existing `domains.metadata` column:

```json
{ "extract": { "links": {}, "pages": {}, "content": {}, "title": {}, "authors": {}, "postedAt": {} } }
```

## Defaults

| Parameter            | Value  | Why                                                       |
| -------------------- | ------ | --------------------------------------------------------- |
| Pages per pool       | 8, `ruleSamples` | 3 shown to the model, 5 held out to check the rule. |
| Field hits           | 3 of 5, `minFieldHits` | Some articles lack a byline or a date.        |
| Content recall       | 95%, `minRecall` | Of the generic extraction's paragraphs.           |
| Retry after failure  | 24h, `retryGeneration` | Bounds LLM spend on sites that never yield a rule. |
| Sampled domains      | 200, `maxSampleDomains` | Discovered domains are often seen once. Oldest go first. |
| Listings for links   | 3, `listingSamples` | 30 minutes apart, so headlines change between them. |

## Open questions

- Each new domain can cost up to 4 rule generations instead of 1, each with up to 3 calls. Watch DeepSeek spend after rollout.
