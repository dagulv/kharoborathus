# Step 2 research evaluation — 24 December 2026

**Decision** — Keep live case research and graph extraction disabled. The offline checks verify the mechanics of collecting and checking evidence. Two labeled documents cannot establish real-world recall or justify provider spending.

## Reproduction

Run inside an isolated test environment with the repository’s embedded PostgreSQL available. The [evaluation](../../../internal/core/service/casework/evaluation_test.go) uses the [synthetic North Mill request](../../../internal/core/service/casework/testdata/north.json). No real article data, provider calls, crawling or production writes were used.

```sh
go test ./internal/core/service/casework -run 'TestCaseEvaluation|TestEffectiveMatrix|TestLive' -count=1 -v
go test ./...
go vet ./...
go test -race ./cmd ./internal/core/service/casework ./internal/core/service/admin ./internal/adapter/postgres ./internal/adapter/search
```

## Retrieval

One English supplier release, its two copies and a Swedish customer denial form a single disputed agreement. The two original post IDs are the labels. Copies earn no extra credit. First collect without graph rows. Then seed four assertions directly and repeat the same request. Each path runs on a fresh schema and on a database populated before upgrading from 012.

| Schema | Method | English support at 10 | Swedish challenge at 10 | Example elapsed time |
|---|---|---:|---:|---:|
| Fresh | Local text | 1/1 | 1/1 | 14.6 ms |
| Fresh | Text and seeded graph | 1/1 | 1/1 | 8.3 ms |
| Upgrade | Local text | 1/1 | 1/1 | 18.1 ms |
| Upgrade | Text and seeded graph | 1/1 | 1/1 | 23.0 ms |

The timings include enqueue, collection and a checked read, excluding setup. These single measurements do not support performance comparisons. There were no English challenges or Swedish supporting originals in this example. The initial text baseline found 1/2 documents. Adding “supply agreement” to the English vocabulary raised it to 2/2 on this same fixture. There is no independent improvement estimate.

Graph checks in both runs found one verified origin on each side, zero origin-count errors across those four counts, all four contested observations, no traversable disputed link, no truncated result set and identical fingerprints on replay. Retiring the denial allowed one relationship path. The historical matrix reproduced 3/3 ownership values at the specified cutoffs. The graph input was seeded, so these checks do not measure extraction accuracy.

## Boundaries and failure cases

- A 150-document test returns 100 candidates with a limit flag. An EXPLAIN check with sequential scans disabled confirms that the text expression can use the GIN index. This does not predict production query plans. A 25-neighbor graph returns 20 paths with an explicit bound.
- Checks reject an invented support ID, an invented path leg, clipped decimal and denial passages, and a cross-run cursor. Separate contracts do not share context in the paired fixture. The private executive is excluded from path expansion. These are targeted checks, not a population-wide privacy or context error rate.
- A changed trust source or withdrawn article prevents reuse of the saved result. Retries converge on one request. A stale generation cannot finalize, and cancellation before dispatch incurred no fake call.
- The [simulated provider loop](../../../internal/core/service/casework/live_test.go) used four Brave calls and four filter calls. It stopped after two rounds without new evidence, with one distinct pending URL. The two-run shared-query check used one Brave reservation and one queued URL. At 321 ordinary searches, one case attempt consumed the remaining slot. The next attempt was blocked and depth usage remained zero.
- No money was spent. No live quality, latency, request cost or publication claim follows from these checks. Real provider failures, high-contention dispatch, ongoing revisions and long-tail company coverage still require operational evaluation.

## Remaining rollout work

Evaluate independent, permissioned examples across more industries, both directions in both languages and multiple disputed fields. Inspect unresolved identities, omitted passages, per-field support, origin attribution, stale reads and costs under concurrency. Historical text is limited by the version ledger. Live templates currently use a one-year search window. Preserve the controls in the [operating guide](../../kb/case-research.md) until a separate rollout decision.
