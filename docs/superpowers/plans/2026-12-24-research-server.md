# Step 2 implementation plan — Research server and MCP infrastructure

**Goal** — Deliver the [research server design](../specs/2026-12-24-research-server-design.md) as a private Go service, CLI and operator MCP client. Include automatic issuer verification, relation promotion and exception-only human review. Finish with one recoverable QBIM session and interchangeable development filesystem and production UpCloud S3 storage.

**Starting point** — Preserve the current [operator tools](../../market/mcp.md), [Market commands](../../market/research.md), Core through migration 016 and its identifier, evidence and visibility safeguards. Verify those dependencies exist on the implementation branch before starting. Use the existing Go MCP SDK and pgx. Paths below are relative to the repository and new names are proposed.

Write failing tests first for each task, implement and rerun them before moving on. Use isolated databases and temporary directories. Default tests must never contact live providers or production storage.

## 1. Freeze the workflow contract and comparison fixture

- [ ] Create `internal/researchserver/testdata/qbim/` with a frozen clock, fixed UUIDs, synthetic provider replies, issuer profile and independent authoritative registry export for QBIM instrument 2592 and ISIN SE0025667009, and the three exact Swedish queries in the MCP guide. Include an unrelated issuer, ambiguous name, expired approval, duplicated URL, syndicated copy, historical release, recent article and a superseded revision.
- [ ] Record hand-checked expected IDs, visibility, deduplication groups, gaps and numerical values from the existing manual tool sequence. Use a temporary DuckDB file with dated and missing rows. Keep original titles, quotes and timestamps consistent within the synthetic fixture.
- [ ] Define typed requests, session states, phase outcomes, gap codes, manifest v1, clock, store, tools and draft interfaces in `internal/researchserver/`. Freeze JSON examples for submit, status, result and errors. Test strict decoding, defaults, alias collisions, hash stability, invalid transitions and conflicting keys.
- [ ] Test that the default request cannot initiate discovery or launch a model. Test that enabling a server capability alone never selects it for a request.
- [ ] Create separate clear, ambiguous, conflicting, missing and invalid fixtures. Start the clear run without a verified issuer, manually configured issuer entry or graph promotions. Assert zero review items and zero human actions. The default request may verify stored evidence without paid calls.

## 2. Add Core verification policy and exception handling

Implement the [decision rules](../specs/2026-12-24-research-server-design.md#automated-verification-and-promotion) before connecting the worker.

### 2a. Persist evidence and decisions

- [ ] Add the next Core migration after `internal/migrations/016_verified_research.sql`. Preserve 016 and existing attestations. Add versioned registry snapshots, source-to-issuer bindings, decisions, review items and automatic support with provenance. Enforce unique decision fingerprints and one open exception per disputed fact and evidence version. Only ambiguous and conflicting outcomes can open a review item.
- [ ] Keep manual review URLs meaningful. Add a separate automatic support path with primary source references. Update current_issuers, verified_research and graph_evidence as needed. Test fresh installation, upgrade with existing manual promotions, duplicate automatic and manual support, private visibility and removal of the final valid support. Prevent duplicate edges, evidence counts and change events.
- [ ] Implement a bulk registry importer for a configured trusted export. Define and document the field mapping, provenance, validity and freshness requirements. Validate the whole snapshot before activation, reject malformed or duplicate bindings and retain the previous version on failure. Preserve RESEARCH_ISSUERS compatibility. Exercise conflicting sources and stale or missing data without silently preferring one mapping.

### 2b. Automate decisions

- [ ] Extend `internal/core/domain/verification.go` and add a pure policy package under `internal/core/service/verification/`. Return typed outcomes and reason codes. Test a unique first-time issuer, exact reuse, ticker collision, checksum failures, merged aliases, competing identifiers, inactive companies and missing registry data. Only ambiguous or conflicting matches enter review.
- [ ] Implement table-driven Swedish and English examples for all four roles. Cover explicit issuer disclosures, symmetric partnerships, direction, effective dates, negation, speculation, role changes, homonyms, untrusted authorship, syndication, private CEO identity and implied investments. Test conflicting statements in both ingestion orders. Evaluate the full relevant evidence set before committing. A high model score cannot override a failed check.
- [ ] Refactor `internal/adapter/postgres/verification.go` to share transactional issuer, endpoint and graph checks between automatic and human paths. Re-read current evidence under locks, persist decision and support atomically, reuse existing edge families and preserve privacy. Test concurrent workers, lost responses and source changes during evaluation.
- [ ] Invalidate affected support on revision, trust or identity changes and credible conflicts. Verify public edges, private reads, change feed and new case paths reflect the change while unaffected evidence remains usable. Preserve historical session artifacts.

### 2c. Wire worker and reviewer access

- [ ] Add authenticated Core evaluation routes and typed clients in `internal/adapter/coreapi/research.go`. Register evaluate_company and evaluate_relations in a worker-only profile in `internal/adapter/mcp/server.go`. Restrict requests to directory observations and evidence references. Test spoofed approvals, arbitrary URLs, cross-issuer references and unavailable credentials.
- [ ] Add private Core list, detail and resolve routes plus operator MCP tools list_verification_reviews, get_verification_review and resolve_verification_review. Require authenticated reviewer identity, reason and expected version. Exercise candidate selection, rejection, stale resolution, duplicate submissions, changed evidence and closure after automatic reconciliation. Keep manual attestation tools outside the worker and model profiles.
- [ ] Run `go test ./internal/migrations/... ./internal/core/service/verification/... ./internal/adapter/postgres/... ./internal/adapter/mcp/...`. Verify rollback disables new evaluations while preserving existing decisions, visibility rules and original operator commands.

## 3. Persist sessions and recover interrupted work

- [ ] Extend `internal/market/schema.sql` additively and add `internal/market/sessions.go` and integration tests. Use the existing Market bootstrap. Check both fresh and populated databases, repeated startup and compatibility with event queues. Keep Market orchestration separate from the Core migration in task 2.
- [ ] Add unique request keys, per-session step keys, monotonic event sequence, indexed due work, lease generation and pending artifact records. Store the immutable profile without secrets. Implement submit/replay, claim, renew, checkpoint, wait, block, resume, cancel and finalize with fenced transactions.
- [ ] Exercise simultaneous submitters and workers, changed request under the same key, profile changes, lease expiry, stale completion, cancellation during a poll and restart at each step. Prove a blocked session stays idle until explicitly resumed.
- [ ] Implement a transactional launch intent using the existing `reserveLaunch` helper in `internal/market/store.go`. Race event, standalone and server launches at the daily limit. Verify rollback, UTC rollover and one reservation per session. Never hold a transaction open during MCP, object storage or model calls.

## 4. Implement storage and publication

- [ ] In `internal/adapter/researchstore/`, write one conformance suite for put, open and stat. Run it against a temporary directory and a local S3-compatible test endpoint. Pin the Go S3 client dependency and inject endpoint, region and credentials explicitly. Disable ambient credential discovery and external network access in tests.
- [ ] Implement rooted filesystem writes with owner-only permissions, same-directory temporary files, sync and atomic no-replace installation. Exercise traversal, absolute paths, symlink escapes, concurrent identical puts, partial writes and disk exhaustion.
- [ ] Implement the UpCloud adapter with private TLS, prefix enforcement, bounded timeouts and retries. Test incorrect endpoint, access denied, lost PUT acknowledgement, wrong existing digest, truncated reads and missing objects. Reject incomplete production configuration at startup.
- [ ] In `internal/researchserver/artifacts.go` stage bytes, derive content keys, verify readback, commit references and publish the manifest last. Simulate process death before upload, after upload and before success. Confirm staging cleanup, no publication of partial results, no new model launch and no data served under another session ID.
- [ ] Compare byte hashes for a frozen session across backends. Exclude backend paths and credentials from portable JSON. Test the 8 MiB boundary, evidence splitting, stable ordering and corrupted reads.

## 5. Connect the existing tools

- [ ] Add a typed Go SDK stdio client in `internal/adapter/researchtools/`. Start the existing `cmd/mcp` binary with a minimal environment. Validate advertised tools against each requested capability. Enforce the worker allowlist independently of tool descriptions. Allow the two automatic evaluation tools. Deny manual attestations and review resolution even when registered.
- [ ] Test the actual stdio handshake, structured errors, limits, timeouts, child exit and reconnect with isolated Core HTTP routes and a real fixture DuckDB. Check that public-only and operator inventories remain compatible. Never pass admin credentials to public tools or logs.
- [ ] Implement automatic issuer resolution, collection, reconciliation, automatic relation evaluation, snapshot and optional local case phases in `internal/researchserver/workflow.go`. Use the exact approval key, persist downstream IDs immediately and schedule individual polls. Test lost acknowledgements, mixed terminal states, filtered with pending intake, uncertain dispatch, empty results, missing workers and case pagination.
- [ ] Test issuer mismatch before spend, disabled or revoked support, cross-company history, visibility of person roles, the seven-day news boundary, historical exceptions and automatic promotion before case creation. Confirm that duplicate sources retain their provenance. Record dates and gaps for every numerical series.
- [ ] Checkpoint decision and review IDs. Poll blocked issuer decisions with bounded backoff and resume safely on resolution or registry refresh. Verify unresolved relations never block unrelated work or appear as verified facts. Confirm late resolution updates the graph without mutating completed snapshots or replaying paid calls.

## 6. Integrate the disposable Harness

- [ ] Reuse `internal/core/service/research.QueryPrompt`, `internal/adapter/harness/run.go` and `agents/research/`. Share configuration checks with `cmd/research` where useful. Validate matching history and permitted data, prompt sizes, executable paths and current eligibility before reserving a launch.
- [ ] Add a sanitized child launcher for model MCP and isolate the Harness runtime. Test environment capture with fake executables, malicious article instructions and forbidden tool attempts. Check process-tree termination, output bounds, timeout and cleanup. Verify the model cannot access server storage, jobs, evaluation tools or review records.
- [ ] Use a fake dsh to exercise successful output, malformed output, budget exhaustion, interruption after intent and storage failure after output staging. Persist only bounded draft output and mark it unverified. Ensure launch_unknown cannot be retried through restart, resume or concurrent requests. Keep existing event and query modes green.

## 7. Expose one private API through two clients

- [ ] Implement `cmd/researchd` and `internal/adapter/researchhttp/` against the design's route table. Add startup validation, request limits, authenticated downloads, redaction, health checks, bounded concurrency, graceful shutdown and metrics. Test bearer rotation, invalid IDs, unknown fields, oversized requests, redirect refusal and result access before completion.
- [ ] Build a shared typed HTTP client for `cmd/kharo` and a separate `cmd/research-mcp` stdio executable. Implement all six operations including bounded artifact reads. Persist the CLI request key before first send and test replay after a dropped HTTP response. Require explicit selection of paid capabilities in both clients.
- [ ] Test CLI submit followed by MCP polling, cancellation, resume and artifact retrieval against the same running service. Check MCP pagination and errors at the 128 KiB boundary. Verify no jobs tools appear in the model's inventory.

## 8. Package and document operations

- [ ] Extend `docs/market/research.md`, `docs/market/mcp.md` and `infra/README.md` with example profiles, startup order, prerequisites, environment matrix, failure codes and recovery procedures. Document registry import, trusted issuer source bindings, policy version rollout, automatic decisions, resolving ambiguous or conflicting evidence, and inspecting an uncertain launch. Separate missing-data remediation from human approval.
- [ ] Provide a local example using loopback, dedicated Market database, isolated Core, read-only DuckDB and an absolute persistent filesystem root. Verify a restart retains both session metadata and artifact bytes.
- [ ] Add a disabled production example following existing Haloy, OpenTofu and SOPS conventions. Separate worker from the public app. Include private connectivity, read-only DuckDB provisioning, pinned binaries, non-root execution, SSD headroom, private UpCloud bucket and prefix, key rotation and explicit TLS endpoint. Keep secrets out of images, tracked plaintext, logs and Terraform outputs.
- [ ] Document alerts, manual orphan inspection, retention and deletion, independent backups and a restore drill. Rollback stops new claims, drains or cancels active processes, disables clients and preserves Market tables, staged output and objects. Never automatically replay uncertain launches.

## 9. Verify the complete slice

Run focused tests during each task and finish with the following checks after the new packages exist.

```sh
go test ./internal/market/... ./internal/researchserver/... ./internal/adapter/...
go test -race ./internal/market/... ./internal/researchserver/... ./internal/adapter/research...
go test ./...
go build ./cmd/...
git diff --check
```

- [ ] Start isolated Core with **zero seed posts**, simulated search, filtering and extraction, the real workers, fixture DuckDB and fake dsh. Submit `kharo research QBIM --discover --case --draft --key qbim-step2-a`. Load the registry fixture and issuer source bindings. Require automatic first-run verification and promotion with zero human actions. Stop and restart researchd after discovery and after staging the draft. Replaying the same key must return the same session and one model launch.
- [ ] Compare the first session with the manual fixture. Assert the exact verified roles, decision IDs, source citations and zero open reviews. Run a second session with a new key and confirm no duplicate decisions or edges. Check reuse of discovery jobs, public versus private edges, local paths and unchanged historical snapshot. Verify a revoked source disappears from current support. Compare unique evidence, citations, factual gaps and draft labeling. Never grade model prose by exact text.
- [ ] Run separate issuer collision and contradictory relation fixtures. Check zero spend before issuer resolution and successful partial research with the disputed edge excluded. Resolve only these exceptions through operator MCP. Verify correct resumption, no repeat approval for identical evidence and no repeat draft. Missing or invalid evidence must produce zero review items.
- [ ] Repeat with local S3 emulation and frozen inputs. Save a comparison table with expected and observed statuses, tool counts, hashes, gaps and sanitized errors. Confirm retrieval still works after restarting without the original working directory.
- [ ] Before production enablement, separately exercise a disposable UpCloud test prefix with authorized credentials. Verify private access, upload, readback, restart and restore. Record the provider check as pending if only emulation ran. A live paid QBIM comparison is optional and requires explicit authorization, approved data and configured limits. Label simulated and live stages separately.

## Stop here

Deliver the service, clients, tests, configuration examples and runbook. Do not provision resources, deploy, migrate existing archives or switch production traffic. Leave additional relation types and arbitrary registry crawling outside this roadmap. Defer Docling and primary filing acquisition to Step 3, autonomous follow-up to Step 4, financial modeling to Step 5 and verified Markdown compilation to Step 6. Keep the [full deferred scope](../specs/2026-12-24-research-server-design.md#deferred-work) outside this implementation.
