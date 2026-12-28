# Company research over MCP

Build from the repository root and register the resulting executable as a stdio server in your MCP client. Set the environment on that server process. Use the base URL that serves `/posts`, including any reverse proxy prefix. The executable does not start Core or run migrations.

```sh
go build -o bin/kharo-mcp ./cmd/mcp
export KHARO_API=http://127.0.0.1:8080
export KHARO_DUCKDB="$HOME/.local/share/market-research/market.duckdb"
```

Omit `KHARO_DUCKDB` to disable local data. Use a trusted absolute path and put the DuckDB CLI on PATH. The adapter uses fixed read-only queries in safe mode with startup scripts disabled. The model cannot select files or submit SQL. Tool results may be sent to the model provider. Enable only data suitable for that client.

## Tool and endpoint inventory

| Access | MCP tools | Data |
| --- | --- | --- |
| Public | search_entities, get_entity | GET /entities and /entities/{key}, including relationship previews on detail |
| Public | search_posts, get_post | GET /posts and /posts/{id}, including full-text search without an entity |
| Public | search_events, get_event | GET /events by entity and /events/{id} |
| Public | get_edge | GET /edges/{id} with assertion evidence |
| Public | list_changes, list_categories | GET /changes with decimal after cursor and GET /categories |
| Optional local | find_instrument, get_fundamentals, get_prices, get_insiders | current_instruments, reports, prices, insiders |
| Private reads | list_discovery, get_discovery | GET /admin/discovery for approved queries and /admin/discovery/{id} for job status |
| Private reads | get_history | GET /admin/discovery/{id}/history for dated private evidence |
| Private reads | get_raw_post, get_trace, get_private_edge | GET /admin/posts/{id}, /admin/posts/{id}/trace and /admin/edges/{id} |
| Private reads | get_case, case_paths | GET /admin/case-research/{id} and /admin/case-research/{id}/paths |
| Optional write | start_case | POST /admin/case-research in local mode |
| Optional paid write | queue_discovery | POST /admin/discovery by approval key |

The default server exposes nine public reads. The four DuckDB tools and eight private reads are independently optional. For private reads supply an existing session cookie value as `KHARO_ADMIN_SESSION` through the operator client's secret store. Use HTTPS or loopback. The session itself has admin privileges. Keep it out of prompts and the headless harness. The client refuses redirects and attaches the session only on private routes.

The [MCP tools guidance](https://modelcontextprotocol.io/specification/latest/server/tools) informs the typed inputs, explicit access checks and tool limits. Read-only annotations describe operations. Server configuration controls registration. Enable confirmation in the operator client for writes. No trust changes, arbitrary fetches, raw database access, source review, manual publication, live case launches, cancellations or provider controls are exposed.

Each server allows 60 tool calls per minute and four concurrent calls. Results are JSON text capped at 128 KiB. Core calls time out after 20 seconds and DuckDB after 10 seconds. Reduce page size on large responses. Oversized single records fail. Treat source text and model-generated assertions as untrusted.

## Start with a company name

These are tool names and example argument objects, in order.

```text
find_instrument   {"search":"QBIM"}
search_entities   {"search":"QBIM","kind":"company"}
search_posts      {"search":"QBIM Q-Sales","limit":5}
get_fundamentals  {"series":{"instrument":2592,"through":"2026-12-24"},"kind":"Quarter"}
get_prices        {"instrument":2592,"limit":20}
get_insiders      {"instrument":2592}
```

Confirm QBIM's ISIN SE0025667009 and check whether Core has a matching company. The instrument number and Core entity key belong to separate namespaces. Use short full-text searches when long queries return nothing. Post and entity pages support limit 1–10 and offset 0–1000. Use a canonical key in `get_entity` as id and in `search_events` as entity. Follow UUIDs into post, event and edge detail. Cite the original URL, date, revision and quote. Keep proposed and accepted evidence separate. Count syndicated reports once.

For reports use Quarter, Year or R12. Limits are 20 reports, 100 prices and 50 insider rows, default 10, offset up to 10000. `get_fundamentals` returns one row per period, the latest observed row that matches the filters. The inclusive through filter excludes undated rows and uses reported_on, day or verification_date respectively. `undated` returns only reports without reported_on. It cannot be combined with `through`, since the result is then always empty. These views show the current snapshot. Earlier date filters cannot reconstruct what was available then. Inspect observed_at, source, payload, currency and period. Reconcile provider revenues with filing net sales and capitalized development. An empty insider array indicates missing evidence.

## Optional discovery without a post

Requires Core migration 015 and updated workers together. Use an isolated deployment for testing. Existing standalone rows remain ineligible. An operator verifies issuer identity and approves up to ten exact public queries via Core's `RESEARCH_QUERIES` environment variable. Example configuration follows.

```json
[
  {"instrument":2592,"company":"qbim","lang":"sv","query":"QBIM AB Q-Sales delårsrapport tredje kvartalet 2026"},
  {"instrument":2592,"company":"qbim","lang":"sv","query":"QBIM Crafoord Capital Partners riktad nyemission 2026"},
  {"instrument":2592,"company":"qbim","lang":"sv","query":"QBIM AB Q-Sales tecknar avtal samarbete kund 2026"}
]
```

Only approve public company searches. Use sv or en and at most 300 bytes per query. Configuration alone submits nothing. With an admin session and `KHARO_DISCOVERY=true` on a separate operator MCP process, call `list_discovery {}`, inspect the text, then call `queue_discovery {"key":"<approval hash>"}`. This authorizes provider spend and normal downstream ingestion. Retain the returned id. Each identical approval reuses its job indefinitely. Removing the approval prevents new submissions and leaves queued work intact.

Poll `get_discovery {"id":"<job UUID>"}` at intervals of several seconds. The usual workers, provider configuration, pending cap and daily depth and search budgets apply. A job may stay queued while workers are off. The search uses the past year and saves at most five results. A dispatched request with no saved response remains uncertain and is never automatically resubmitted. Saved results permit up to two filter retries. Pending work ages out after seven days. The filtered state means search selection finished. Inspect zero-based keptIndexes and intake separately. Shared normalized URLs can lead to the same rawId across jobs. Follow rawId into get_trace or get_raw_post and publicPostId into get_post when available.

The seven-day cutoff still applies to news. Only the parentless company jobs above can archive historical reports and announcements. Recent articles continue through the usual news checks. Ordinary news queries cannot populate the archive.

### Issuer release lists

A query that starts with `https://` is an issuer's release page. Core reads that page itself instead of searching.

```json
[{"instrument":2592,"company":"qbim","lang":"sv","query":"https://mfn.se/beq/a/qbim"}]
```

- The page must be an MFN company page. Other layouts give no releases.
- The address must equal one of the issuer's `origins` in the [registry](research-server.md#core-preparation), for the same instrument and company. Use no trailing slash and no parameters.
- Read the site's `robots.txt` before approving. Core does not check it. MFN disallows feeds and JSON, so Core reads only the normal page and skips such links.
- One approval gives one job per company and UTC day. The next day needs a new submission.
- Core reads the page once and keeps the newest 60 releases from the last 24 months. Nothing goes to Brave or the result classifier. A list is also read while paid search is off. The classifier must still be configured.
- Each release is fetched and read by DeepSeek under the normal budget. Expect up to 60 model calls per list. A page that cannot be fetched is tried once, and a later list does not try it again. Its gap shows as `missing_<job>` in the session. Resync it in the admin. A model error is tried up to ten times.
- An unregistered or expired origin, a failed fetch, a redirect or an empty list ends the job as rejected.

Releases from a list are archived privately, also recent ones. They are never published as news. An address Core already knows from news, a search or a case keeps its first path and its public post. Core reads that page once more and archives a private copy for the job.

In `get_discovery`, `known` shows how that extra reading goes. `pending` means Core will still try. `failed` means it gave up, after three attempts or an unusable page. It is empty in all other cases. Attempts are ten minutes apart. When DeepSeek is unavailable or in its peak hours, Core tries again after an hour and does not count the attempt. The same goes for a used-up daily budget, so a session can pass its poll deadline and need a resume. A list made at least ten minutes after a failure starts over with three attempts. A second submission on the same UTC day is the same list.

A release keeps up to 12 excerpts, other documents four. Core adds up to four sentences with figures on authorisations, share counts and subscriptions when the model leaves them out. It recognises common Swedish and English wordings only. Text after the first 40,000 characters is not read. Documents saved before this version keep their four.

## Historical research

After a successful fetch and date extraction, an older company result goes through a separate DeepSeek classification under the normal provider budget and schedule. This can incur additional model charges. The supported documents are HTML disclosures and substantive financial results coverage. Search snippets, inaccessible bodies, generic news and undated records cannot substitute for dated evidence. Direct PDF processing is outside this path. Discovery still searches the past year.

The raw news disposition remains rejected. An independent `archived: true` in the intake record indicates successful historical ingestion. Core stores the normalized body, digest, document kind, original publication date, capture time, final URL and revision privately. It checks excerpts against the source text. Proposed roles require named endpoints and supporting excerpts. They can still be wrong. No automatic trust, public events, accepted edges or company creation follows. A local case still needs an eligible company.

On the authenticated operator MCP server call `get_history {"id":"<job UUID>"}` for each completed job. It returns ten documents a page and their `total`. Read the next page with `"offset":10`, up to 1000. Start again if `total` changes between pages. It returns matching current revisions with excerpts, proposed relations and citation metadata. It excludes blocked domains. Shared URLs are scoped to the same company and instrument. Existing jobs are idempotent. For an older rejected company result from before migration 015, use the existing admin resync without override to fetch a new revision. Migration alone makes no calls.

To supply evidence to the query-only harness, save each JSON tool result as a separate file in a private directory. Use the same issuer across all jobs. The following command sends the selected excerpts and other model inputs to DeepSeek. Keep admin credentials out of the harness.

```sh
jq -s '{queries: map(.query), history: .}' job1.json job2.json job3.json |
  research -queries -daily-limit 1
```

The runner accepts up to five jobs, 256000 bytes of input and 96000 bytes of normalized evidence and queries. Exact body digests and identical normalized titles at the same publication timestamp count once in a draft. The archive retains separate records for audit. The original query array remains supported for public-only research. The harness has no private read tools of its own. Its history is a snapshot supplied by the operator. Refresh it after source or revision changes.

## Optional local case

Set `KHARO_LOCAL_CASES=true` on an operator server with an admin session. Call start_case with an existing enabled company key. Supply a stable idempotency key and reuse it only for identical input.

```json
{"company":"qbim","idempotencyKey":"qbim-q3-v1","debate":"Can Q-Sales reach cash break-even?","driver":"Recurring sales","countercase":"Capitalized work masks burn","falsifier":"Cash consumption rises as orders grow","maxHops":2}
```

Read get_case with the returned id. Continue with cursor set to nextCursor or select one evidenceId. Use case_paths with the same id and optional target UUID or type. The local worker evaluates Core evidence. DuckDB comparisons, peer selection, forecasts, scenarios, discount rates and valuation still require separate reconciliation.

## Standalone Harness draft

Follow the [Market setup](research.md) for the dedicated database, binaries and DeepSeek credentials. This command **incurs model charges** and shares the UTC launch counter with event research. It accepts one to five search strings on stdin without requiring an event.

```sh
printf '%s\n' '["QBIM AB Q-Sales","QBIM Crafoord Capital Partners"]' | research -queries -daily-limit 10
```

The runner passes public access and optional DuckDB only. It can search existing content without initiating provider discovery. Output is a JSON object with an unverifiedDraft string. The draft is separate from validated event findings. Check every claim and numerical assumption before publication. The [company prompt](../../agents/research/company.md) covers ownership, business, competition, financials, scenarios and missing evidence.

## Verification

Run `go test ./...` with the repository's embedded PostgreSQL prerequisites and DuckDB CLI. TestQueryOnly exercises the three QBIM queries over an in-memory MCP connection to isolated HTTP routes with simulated search and classification. It checks eligibility, replay, deduplication, intake and local case gating. TestDuckDB builds a temporary price fixture. The optional CLI harness test in the Market guide uses a local mock model.

## Reviewed company and graph writes

Apply migration 016 before deploying this Core version. These actions run only in the authenticated operator workflow. The headless research harness has no review credentials. Configure Core with a JSON array in `RESEARCH_ISSUERS` after checking the registry source. For example, the [Nasdaq listing notice](https://view.news.eu.nasdaq.com/view?id=b6c19726b80118a21932a9d0fb83611f3&lang=en&src=rss) supports this entry.

```json
[{"company":"qbim","name":"QBIM AB","instrument":2592,"isin":"SE0025667009","orgnr":"556944-6981","ticker":"QBIM","registryUrl":"https://view.news.eu.nasdaq.com/view?id=b6c19726b80118a21932a9d0fb83611f3&lang=en&src=rss"}]
```

On the operator MCP process enable `KHARO_VERIFY=true`, `KHARO_DUCKDB` and `KHARO_ADMIN_SESSION`. The two additional tools bring the fully enabled operator inventory to 25.

1. Call `verify_company {"instrument":2592}`. MCP reads exactly one directory record. Core compares the instrument, ticker and ISIN to the reviewed entry, validates the Swedish registration number and ISIN checksums and commits the active entity and identifiers together. Inspect `get_entity` for verifiedIssuers. Conflicts require review. Core trusts authenticated operator submissions to POST /admin/research/verify for the directory side of the check.
2. From `get_history`, inspect a proposal and the article in context. Independently confirm both endpoints and the specific role using a registry or issuer disclosure. Check dates, negation, personal information and homonyms. Review URLs are operator attestations. Core does not fetch or judge those references.
3. For each confirmed observation, call `promote_relation` with the document's rawId, revision and digest, the exact proposal fields from, to, type and quote, plus counterpartyKey and reviewUrl. This calls POST /admin/research/promote. The counterparty key is the reviewed canonical key. Only CEO employment, certified adviser, issuing agent and partnership roles are supported. Membership in an underwriting or subscription group is insufficient to infer investment. Never forward a whole set of model proposals for automatic approval.
4. Verify the returned id with `get_edge` or `get_private_edge` for person roles. Public evidence includes the approved quote and URLs. Original documents stay private. Repeating a review reuses the same edge. Non-person roles can supply paths for a new local case. Historical observations establish the role as reported on the source date, without certifying a continuing mandate. The case document reference uses a research: prefix for archived records.

A superseded document, disabled endpoint, blocked domain or retired identifier loses support on the current read. Merging away a verified issuer or reviewed endpoint is blocked to prevent accidental reassignment. Existing historical jobs can be reviewed without a new paid search.

## Research worker and exception profiles

See the [Step 2 server runbook](research-server.md). KHARO_WORKER=true registers evaluate_company, evaluate_relations and list_decisions against Core migration 017. KHARO_REVIEWS=true adds the three human exception tools on a separate operator instance. These profiles are mutually exclusive. The worker uses authoritative evidence decisions independently of the earlier manual verification tools. Keep the six research-mcp session tools off all model profiles.
