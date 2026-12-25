# Private company research server

Step 2 adds durable orchestration and automatic evidence decisions. Results are private research snapshots. A draft still needs factual verification. PDF acquisition, Docling, iterative searches, financial models and complete report publication remain deferred.

## Process layout

Run Core, its intake and case workers, and a dedicated Market PostgreSQL database. The separate Linux research worker runs researchd and its trusted kharo-mcp subprocess. The operator runs kharo or research-mcp over an SSH tunnel. The operator needs only the research URL and token. Keep the two databases, live DuckDB and working files on SSD.

**DeepSeek Harness lives only on the production worker** for this workflow. The repository contains [the Go adapter](../../internal/adapter/harness/run.go), [read-only profile](../../agents/research/cordis.patch.yml) and [company prompt](../../agents/research/company.md). The external dsh executable is supplied separately. No installer runs during Go builds or server startup. Development runs without dsh or a model key.

## Core preparation

1. Back up the database. On an isolated Core instance apply migrations through 017 with the existing migrate command. Never point a test at a production DSN.
2. Configure RESEARCH_REGISTRY_FILE on Core with a trusted bulk JSON export. Validate the supplier and freshness outside the model. The importer validates the entire snapshot and activates it transactionally on startup. A bad import stops startup and leaves the previous snapshot intact. Registry timestamps are UTC. The maximum supported freshness window is 365 days. Restart with a fresh export before expiration. Removing the file setting alone does not delete previously imported data.
3. Configure RESEARCH_REVIEWER_IDS with space-separated Core user UUIDs allowed to resolve exceptions. Use a separate worker account outside this list. Its existing admin session grants broad Core access. Keep it private, rotate before expiry and never register its MCP server in a model client.
4. Configure RESEARCH_QUERIES separately using the [discovery guide](mcp.md#optional-discovery-without-a-post). Run the existing discovery, intake and local case workers when those features are enabled. Ordinary news still has a seven-day cutoff.

Synthetic registry format follows. Replace the illustrative timestamp, identifiers, origins and party entries with current authenticated records. Use issuer-exclusive HTTPS origins or issuer-specific path prefixes. Never authorize a whole shared newswire domain for a company. The URL on each party records the source of its canonical identity. A registry entry is a trusted input. Core does not crawl the URL.

```json
{
  "observed": "2026-12-24T00:00:00Z",
  "maxAgeDays": 30,
  "issuers": [{
    "instrument": 2592, "company": "qbim", "ticker": "QBIM",
    "name": "QBIM AB", "isin": "SE0025667009", "orgnr": "556944-6981",
    "registryUrl": "https://registry.example/issuer",
    "origins": ["https://issuer.example/releases"],
    "parties": [{"key":"partner","kind":"company","name":"Example AB","url":"https://registry.example/partner"}]
  }]
}
```

RESEARCH_ISSUERS remains a compatible identity source. Automatic promotion requires an issuer-bound primary disclosure and a uniquely bound counterparty. The initial deterministic rules recognize explicit Swedish and English statements of partnership, issuing agent, certified adviser and CEO employment. A person role stays private. Missing authority creates a gap. Ambiguous or conflicting claims go to the exception queue. Current eligibility is checked against the source, revision, identifiers and registry. Re-evaluate the issuer after registry refresh. Existing published snapshots remain historical.

## Development

Build from the checkout. Supply a dedicated MARKET_DATABASE_URL, KHARO_ADMIN_SESSION and a separate random RESEARCH_TOKEN of at least 32 characters through a secret manager. Use an absolute PATH with DuckDB available. Keep the private directory outside the checkout.

```sh
mkdir -p bin
go build -o bin/kharo-mcp ./cmd/mcp
go build -o bin/researchd ./cmd/researchd
go build -o bin/kharo ./cmd/kharo
go build -o bin/research-mcp ./cmd/research-mcp
export KHARO_API=http://127.0.0.1:8080
export KHARO_DUCKDB="$HOME/.local/share/market-research/market.duckdb"
export KHARO_MCP="$PWD/bin/kharo-mcp"
export RESEARCH_PROFILES="$PWD/internal/researchserver/testdata/qbim/profiles.json"
export RESEARCH_STORAGE=fs
export RESEARCH_STORAGE_ROOT="$HOME/.local/share/kharo/research"
export RESEARCH_ENV=development
export RESEARCH_DRAFT=false KHARO_DISCOVERY=false KHARO_LOCAL_CASES=false
bin/researchd
```

The example profile is synthetic. Use a separate versioned JSON array in deployment. Company and ticker are case-insensitive aliases. Each profile pins instrument, ticker, ISIN, language and up to five exact search strings. Discovery and draft each require a matching profile permission, a server enable switch and explicit submission. AllowHistory additionally permits exporting matching history. Jobs with identified CEO proposals are omitted from model history. Treat all other history, public reads and DuckDB results as provider-visible when enabling drafts. The case object supplies a bounded local thesis. Remove it to disable local cases for that profile.

## Operator commands

In a second shell supply only RESEARCH_TOKEN and the URL. Forward the worker port with SSH for remote use. The generated key is saved under the user configuration directory before submission. Capture it for replay after a lost response.

```sh
export RESEARCH_URL=http://127.0.0.1:8790
bin/kharo research QBIM
bin/kharo research status "$ID"
bin/kharo research result "$ID"
bin/kharo research artifact "$ID" --artifact manifest
bin/kharo research cancel "$ID"
bin/kharo research resume "$ID"
```

The following full request incurs provider charges when enabled. Matching discovery approvals reuse their existing Core jobs. The shared UTC limit counts Harness launches across Market commands. Each launch can include many model calls.

```sh
bin/kharo research QBIM --discover --case --draft --key qbim-step2-a
```

Register research-mcp as a separate operator stdio process to use submit_research, get_research, cancel_research, resume_research, get_research_result and read_research_artifact. The [private HTTP contract](../superpowers/specs/2026-12-24-research-server-design.md#operator-contract) uses the same inputs. Reads use id and optional integer cursor. For artifact reads supply artifact and concatenate decoded base64 chunks until nextCursor is zero. Verify SHA-256 against the result. Authenticated HTTP downloads without a cursor return raw verified bytes.

## Exceptions and recovery

- Use an authenticated human kharo-mcp with KHARO_REVIEWS=true. Call list_verification_reviews, then get_verification_review with id. Inspect the proposal, evidence, candidate identities and competing statements. Call resolve_verification_review with id, version, action (accept or reject), reason and candidate when several identities are supported. A candidate is a registry party key or directory candidate hash. A mismatched identifier requires corrected source data. Review cannot override checksums or ownership. Re-read on version conflict.
- Identity exceptions pause paid work. Relation exceptions leave unrelated work running. A completed session is immutable. Use a new key for a refreshed snapshot. Correct missing registry data or stopped workers and resume a recoverable block. A changed profile requires restoring the original profile or submitting a new key.
- For launch_unknown, inspect the provider ledger. Never resubmit automatically. Cancel the session and explicitly authorize a new request only when appropriate. For an uncertain search, inspect the original discovery ID and follow Core recovery rules. Cancelling a session cannot undo a shared Core job.
- Check /live and /ready locally. Monitor authenticated /metrics, disk headroom, pending uploads, old jobs, expired leases, blocked reasons and daily provider balances. Rotate tokens by supplying the retiring value in RESEARCH_PREVIOUS_TOKEN during a restart, switching clients, then removing it. Restart workers to rotate service credentials.
- Back up Market and object bytes independently. To restore, stop claims, restore both to an isolated instance, verify each session manifest and every listed digest, then test retrieval before enabling workers. Compare object listings with research_artifacts using session, kind and digest. Investigate orphans and missing keys. Keep deletion manual under the data owner's retention schedule. Expire sensitive archives and associated backups together. Never remove a referenced key independently.
- For rollback, disable new clients, drain or cancel local work and stop researchd. Leave the additive migrations, audit records, pending bytes and bucket intact. Inspect unresolved launch intents before restarting.

## Production on UpCloud

Use a separate private host in the existing OpenTofu network. Keep the Haloy Core target and public ingress unchanged. The [environment example](../../infra/research/worker.env.example) and [systemd example](../../infra/research/researchd.service.example) are intentionally inactive. Deploy pinned binaries under /opt/kharo, a read-only DuckDB snapshot on SSD and a non-root service account. SOPS should supply a root-readable runtime secret file under /run with MARKET_DATABASE_URL, KHARO_ADMIN_SESSION, RESEARCH_TOKEN, RESEARCH_S3_ACCESS_KEY, RESEARCH_S3_SECRET_KEY and, only for drafts, DEEPSEEK_API_KEY. Keep these out of images, state outputs and logs.

Use the actual Managed Object Storage HTTPS service endpoint, signing region, private bucket and dedicated prefix. The S3 adapter uses path-style requests. Allow object read and write under the prefix and sufficient listing permission for missing objects to return 404. Restrict listing to a dedicated bucket if needed. No automatic deletion or local fallback. Rehearse upload, readback, restart and restore with a disposable prefix before enabling production. The default tests use an isolated TLS fixture.

For model-enabled operation install the [pinned Harness package](research.md#run-one-investigation) on that remote worker only, using /opt/kharo/harness as the npm prefix. Set RESEARCH_DSH to the absolute dsh launcher and RESEARCH_DRAFT=true with a positive RESEARCH_DAILY_LIMIT shared by the standalone commands. The worker starts one disposable headless process per reserved draft. Its MCP child receives only PATH, the public API URL and the approved DuckDB path. Do not mount Core credentials or the storage volume in any model-facing tool.

## Offline verification

Run `go test -v ./internal/researchserver -run TestQBIM` with the embedded PostgreSQL prerequisites and DuckDB CLI. The fixture starts from empty Core, runs the Go CLI, stdio MCP, simulated search/filter, a synthetic archived announcement, real PostgreSQL and DuckDB queries, automatic verification, casework and a fake draft. It reopens the queue after staging and replays a completed object write. No model installation or API key is required.
