# Equity-case research

**Status** — Implemented. Live discovery disabled by default.

**Related** — [Graph edges](edges.md), [search discovery](search-discovery.md), [offline evaluation](../superpowers/plans/2026-12-24-equity-case-research-evaluation.md)

## Summary

An admin can ask what supports or challenges a company thesis. Core returns a dated set of passages, relationship observations, paths, disputes and missing evidence for the equity-case sections. The analyst supplies the hypothesis and the test for rejecting it. A completed run can still leave every important question open.

## Current state

- [Admin routes](../../internal/core/service/admin/case_research.go) use the existing protected session. All authenticated admins share this workspace. Research results have no public feed or public endpoint.
- [Questions](../../internal/core/service/casework/questions.go) map the debate to support and challenge searches, then to ownership, business model, competition, financial drivers, valuation inputs and risks. [Collection](../../internal/core/service/casework/collect.go) works with an empty graph.
- [PostgreSQL reads](../../internal/adapter/postgres/case_snapshot.go), [path selection](../../internal/core/service/casework/retrieve.go) and [verification](../../internal/core/service/casework/verify.go) run locally. Case research makes no generative model call. Financial statements, forecasts, valuation calculations and report writing remain later steps.

## Run locally

Use an existing admin session cookie and an enabled company key. This example uses a synthetic company. The idempotency key identifies one request across retries. A different body with the same key returns 409. Use a new key for a fresh investigation.

```http
POST /admin/case-research
Content-Type: application/json
Idempotency-Key: north-mill-2026-q4-01

{
  "company": "north_mill",
  "debate": "Can replacement orders sustain margins?",
  "driver": "book-to-bill",
  "countercase": "The buyer disputes the agreement",
  "falsifier": "Book-to-bill below 1.0 at the next release",
  "claims": ["The new order offsets the lost contract"],
  "languages": ["en", "sv"],
  "thresholds": [{"kind":"confirm","date":"2027-02-01","test":"Book-to-bill above 1.1"}],
  "periods": [{"kind":"annual","label":"FY2025","end":"2025-12-31"}],
  "mode": "local",
  "maxQueries": 0,
  "maxHops": 2
}
```

The response is 202 with an `id`. Poll `GET /admin/case-research/{id}` until finished, cancelled or failed. Use `?cursor={nextCursor}` on the same run for the next page, or `?evidenceId={id}` for a cited dependency beyond the preview. Filter saved paths with `GET /admin/case-research/{id}/paths?target={uuid}&type=supplies`. Repeated type parameters allow several predicates. Every leg must match the filter. Direction is stored on the referenced occurrence. Send `POST /admin/case-research/{id}/cancel` with JSON content type to cancel. A cancelled run cannot take back an already dispatched charge or stop shared ingestion.

## Design

1. Optional local `knownAt` is an RFC3339 instant. `validAt` is a UTC day no later than that knowledge day. The worker applies both cutoffs to assertion families. A historical assertion can retain its original quote after correction. Passage retrieval requires the matching article version and body. A version predating initial coverage may be unavailable.
2. Follow the evidence IDs. An occurrence describes a relationship over an interval. Its members are original observations. The support map identifies which observation supplies each projected value. An ended agreement or a forecast is distinct from a current exposure. An indirect path never establishes a new edge.
3. `leads_only` means further interpretation is required. `contested` preserves contrary accounts. `unavailable` signals missing history and `deferred` identifies analysis assigned to later steps. A filing reference does not satisfy a filing requirement. Check the limits array, pending URLs, stop reason and unanswered questions before using a result.
4. Distinguish posts from independent origins. Configure curated, dated source or document attributions using [SetCaseOrigin](../../internal/adapter/postgres/case_origins.go). Document attribution takes precedence. Unmapped evidence can have zero verified origins. Evaluate corroboration per occurrence and field, never by summing unrelated section totals.
5. Every read rebuilds the ordered evidence manifest. A visibility change, missing dependency or changed current result can return `redacted` with `refresh_required`. Start another run. A disabled or missing company is inaccessible. Private people can appear in authorized observations but never in traversal or structured provider input.

## Schema changes

[Migration 013](../../internal/migrations/013_case_research.sql) adds private run, round, evidence, query and attribution tables, a text index and a forward-only post version ledger. Deferred triggers capture final post links, changes to visibility and trust. The initial seed records when Core observed the existing state. It cannot reconstruct earlier article bodies. Plan for the cost of indexing and seeding the existing corpus.

## Defaults

| Parameter | Default or ceiling | Meaning |
|---|---|---|
| Local request | 16 KiB, 4 claims, 8 thresholds | English and Swedish templates |
| Relationship traversal | 1 hop, at most 2 | 20 neighbors per node, 50 nodes, 40 paths |
| Retrieval | 100 families per node, 500 assertions per family | Skip oversized families whole. Numerical limits are reported. |
| Text and reads | 100 documents per question, 10 ranked hits, 25 evidence records per page | Follow the IDs for full citation sets |
| Live search | Off | 1–5 tasks when explicitly requested, up to 2 per search round |
| Intake | 5 candidates per query, 2 filter attempts each, 3 accepted URLs | Jev threshold 0.8 |
| Time | 15 minutes overall, 3 minutes waiting per round | Stop after two rounds without new evidence |

## Deployment and rollback

Apply 013 before deploying readers and workers. Leave `GRAPH_EXTRACTION` and `CASE_RESEARCH_LIVE` unset. A separate rollout decision is required after representative evaluation. Local runs need no provider credentials in casework itself.

For authorized live runs the process requires `CASE_RESEARCH_LIVE=true`, configured Brave and Jev providers, enabled budgets and unpaused ingestion. The request must explicitly set `mode` to `live`, omit historical cutoffs and specify `maxQueries`. Core needs an active or focused company with a trusted public seed. Fixed searches cover the past year. Existing local history can cover longer periods.

[Dispatch](../../internal/adapter/search/case_search.go) shares the ordinary search lock and reserves at most 10 case attempts within the rolling 322-search allowance. The ordinary depth allowance remains separate. Identical searches are shared for 24 hours. An uncertain attempt retains its reservation. An hourly cleanup clears expired response payloads. [Intake](../../internal/adapter/search/case_intake.go) uses ordinary outbound defenses and discovery. **Accepted URLs may be published independently through shared ingestion.** Brave limits exclude downstream filtering, fetching and enrichment costs.

To stop live work, pause ingestion if immediate containment is needed, remove the switch on every instance and restart. Cancel individual outstanding runs where needed. Keep the migration, reader protections and history. Late publications require a new investigation.

## Open questions

- How well do the controlled terms retrieve adverse accounts for real Swedish and English issuers?
- How often do the bounds and unavailable historical text hide the decisive evidence?
