# Graph edges

**Status:** implemented, extraction disabled by default

**Related:** [Entities](entities.md), [Enrich](enrich.md), [Change feed](change-feed.md), [evaluation](../superpowers/plans/2026-12-24-graph-edges-evaluation.md), [Equity-case research](case-research.md)

## Summary

An edge represents one occurrence of a stated relationship. Each supported value refers to the source assertion that supplied it. A correction can therefore change the current ownership percentage while retaining the original quote and the date the system learned about the correction.

## Current state

- [Types and validation](../../internal/core/domain/edge.go) define the 13 permitted relationships. [Linking](../../internal/adapter/postgres/relation.go) grounds both endpoints and the quote in the stored body, checks date and value evidence and stages new entities.
- [Projection](../../internal/core/domain/projection.go) assigns observations to periods and resolves fields. [Publication](../../internal/adapter/postgres/edge.go), [assertion storage](../../internal/adapter/postgres/assertion.go), [review](../../internal/adapter/postgres/review.go) and [merges](../../internal/adapter/postgres/edge_merge.go) update the graph within the causing transaction.
- [Reads](../../internal/adapter/postgres/edge_read.go) serve previews on entity detail and full current evidence on `GET /edges/{id}`. Authenticated `GET /admin/entities/{key}` and `GET /admin/edges/{id}` expose private evidence and history. The [admin detail page](../../admin/src/routes/%28app%29/edges/%5Bid%5D/+page.svelte) distinguishes older revisions.

## Design

1. Resolve verified identifiers first when supplied by internal code. [Identifier storage](../../internal/adapter/postgres/identifier.go) accepts LEI, Swedish organization numbers, QID, ISIN and exchange-qualified tickers. Validate format, source and overlapping validity. Multiple securities can share an issuer. There is no registry importer or model-written identifier.
2. Enrichment proposes only explicit relationships. A trusted role can create a private person. Reuse an existing person only with compatible context. Reject ambiguous identities. Public entity and event queries, discovery and the feed exclude structured person records and relationships touching them. Existing prose and public company quotes can mention names.
3. Compare claims within a canonical endpoint pair and type. Preserve separate contracts, rounds and tenures. A forecast period stays in properties. An open end means no proven end. Actual validity uses an inclusive start and exclusive end. The knowledge interval runs from recording to supersession. An earlier article imported today enters knowledge today.
4. Only trusted claims can establish or change a projected value. Store compatible untrusted corroboration separately. Keep disputed evidence, omit unresolved values and leave unmatched trusted observations available to admins. Quote matching and language checks are imperfect. Inspect the supporting evidence.
5. On changed content retire old assertions and rebuild affected families. An unchanged body keeps prior support through resync. Editorial hiding withdraws evidence. Restoration requires matching content, eligible endpoints and revalidated quotes. Merges version moved evidence, drop self-links and fold compatible occurrences using the oldest ID.
6. Public reads require eligible trusted support from `public_posts` and enabled non-person endpoints. Proposed endpoints can appear. Count distinct supporting posts. Follow `support` IDs to the complete evidence list when a preview omits the cited assertion.

## Schema changes

[012_edges.sql](../../internal/migrations/012_edges.sql) adds `entity_identifiers`, `edges` and `edge_assertions`, the `live_assertions` and `supported_edges` views, and private-aware change snapshots. Historical assertion IDs remain meaningful after entity merges or projection withdrawal.

## Defaults

| Parameter | Value | Purpose |
|---|---|---|
| `GRAPH_EXTRACTION` | Off unless the process environment contains `true` | Gate the extra prompt and model schema |
| Ordinary entities / people / relations | 5 / 3 / 8 | Independent answer-order limits |
| Quote | 400 runes | Verbatim span in the article |
| Evidence preview | 3 | Newest first with stable tie-breaking |

## Rollout and rollback

Apply migrations and deploy the guarded readers and workers together before enabling any graph writers. Keep extraction off pending a successful independent evaluation. Turning the switch off and restarting workers preserves reads, history and withdrawal handling. Avoid rolling readers back to a version that exposes private entities. Existing posts acquire assertions on subsequent eligible enrichment only. There is no automatic corpus backfill.

## Open questions

- How much eligible evidence can be recovered from Markdown and inflected names without accepting implied facts?
- How often do the caps omit relevant roles on a larger independently labeled sample?
