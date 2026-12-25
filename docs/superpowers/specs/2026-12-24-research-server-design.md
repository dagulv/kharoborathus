# Step 2 — Research server and MCP infrastructure

Proposed 2026-12-24 · [Implementation plan](../plans/2026-12-24-research-server.md)

## Outcome and boundary

An operator can run `kharo research QBIM`, disconnect, restart the service and retrieve a private, source-linked research session. The session records what was searched, which evidence and relations were available, what remains unknown and, when explicitly enabled, one **unverified** DeepSeek Harness draft. A successful job means the requested collection and storage finished. It says nothing about investment readiness.

Step 2 automates company verification and graph promotion within the research workflow. Only ambiguous or conflicting evidence requires human judgment. Company dossiers and complete equity case reports remain [deferred](#deferred-work).

## Deployment and trust boundaries

```text
operator CLI or operator-only jobs MCP (stdio)
                   |
          private authenticated HTTP
                   |
       researchd API + bounded Go worker ---- Market PostgreSQL
                   |                     +-- artifact store (directory or S3)
                   |
                   +-- trusted kharo-mcp (stdio) ---- Core API and read-only DuckDB
                   +-- disposable dsh ---- read-only kharo-mcp (stdio)
```

- Ship one long-running Go binary with a worker pool initially limited to one active session. Use the existing [MCP contracts](../../market/mcp.md) and [Market setup](../../market/research.md). Core owns discovery, intake, identity, review, edges and casework. Never read or write Core tables directly. Market owns orchestration. Keep existing event and query commands usable independently.
- Bind loopback by default. Production operators use SSH forwarding or authenticated private TLS. Require a dedicated rotating bearer secret on every data route, including downloads. The operator group shares session access. Core authenticates exception reviewers separately and records their identity. Only minimal liveness and readiness probes may be unauthenticated. No public ingress or remote general-purpose MCP listener.
- Give the trusted worker a fixed allowlist of tools for reads, approved discovery, automatic evidence evaluation and optional local cases. Launch from pinned executable paths with explicit environments. Expose two worker-only MCP operations, evaluate_company and evaluate_relations, backed by authenticated Core policy endpoints. Keep exception resolution on an authenticated human-only client. The worker cannot invoke manual attestations or resolve exceptions. Even if a tool is registered, reject calls outside the worker allowlist. Core admin credentials are broad. Isolate that process from model code.
- The Harness gets the existing headless read-only profile with public Core and approved DuckDB reads only. No job tools, writes, private lookups, arbitrary SQL, shell, files or URL fetch tools. Pass the model key only to dsh, strip it from MCP children. Isolate process homes, restrict filesystem access and kill the subprocess tree on cancellation. Never pass server tokens, admin cookies, storage or database credentials to the model. Treat source text and model output as untrusted data.
- Use server profiles keyed by ticker or canonical company key. Pin instrument, ISIN, company, exact approved discovery keys in order, permitted model data and optional local case inputs. Reject ambiguous aliases. A profile can enable discovery, local case and draft independently. Default to existing evidence only. Paid discovery and draft each require both a server enable switch and explicit operator selection. Refuse disallowed requests before dispatch. No caller-supplied scripts, prompts, arbitrary queries, paths or endpoint overrides.

## Operator contract

`kharo research QBIM` submits collection only. Add `--discover --draft --case` for the configured full run. Display selected capabilities and persist a generated request key locally before submission, or accept `--key`. Print the session ID immediately. Support status, result, cancel and resume by ID. Disconnecting never cancels work.

| Private HTTP under /v1/research | Operator jobs MCP | Contract |
|---|---|---|
| POST /sessions | submit_research | company, idempotencyKey, discover, draft, localCase. Return 202 and ID, or existing ID for replay |
| GET /sessions/{id} | get_research | state, phase, timestamps, progress by query, blocked reason, decision counts, exception IDs, gaps, launch reservation and artifact descriptors |
| POST /sessions/{id}/cancel | cancel_research | Idempotent cancellation request |
| POST /sessions/{id}/resume | resume_research | Recheck a recoverable block using the original pinned inputs |
| GET /sessions/{id}/result | get_research_result | Paginated manifest summary and authorized artifact references |
| GET /sessions/{id}/artifacts/{artifactId} | read_research_artifact | Session-scoped verified bytes. MCP returns bounded text chunks with a cursor |

Use a separate stdio jobs client configured only with the private API address and token. Keep it out of the existing 25-tool operator inventory and all model profiles. Validate strict JSON, UUIDs, bounded keys and a 16 KiB submission limit. Use 400 for malformed requests, 401 for failed authentication, 403 for disabled capabilities, 404 for unknown resources, 409 for conflicting keys or invalid transitions and 503 for unavailable dependencies. Return stable error codes without raw upstream bodies. Keep MCP replies within 128 KiB. No direct bucket URLs.

## Durable execution

Add session, step, event and artifact tables to the dedicated Market schema. A session is one immutable request with a unique idempotency key, normalized request hash, resolved profile snapshot and digest, UTC cutoff, workflow version and status. Replays compare the caller request before resolving today's profile. Changed input under the same key conflicts. A new session may reuse existing Core jobs. Recheck current permissions and identity before writes and model disclosure. Revocation blocks further use. Never silently substitute a new issuer or query.

Persist step input hashes, downstream IDs, attempts, next poll time, lease owner, fencing generation, expiry, cancellation and sanitized errors. Append transitions in the same transaction. Claim due work with row locks and SKIP LOCKED, heartbeat while active and reject stale commits. Release leases during polling waits. No external I/O under SQL locks. Bound transient read retries with backoff and jitter, then block with an actionable reason. Graceful shutdown stops claims and checkpoints safe work.

| State | Meaning and exit |
|---|---|
| queued, running, waiting | Claim, execute one phase, or await a persisted poll time |
| blocked | Identity unresolved or operational dependency unavailable. Only ambiguous or conflicting evidence requests approval. Recheck on resolution or safe recovery |
| cancelling, cancelled | Stop new steps, signal local processes, preserve audit and existing downstream IDs. Shared Core work may still complete |
| succeeded, failed | Immutable terminal result or permanent contract failure. Start a new session for changed inputs |

Persist intent before side effects. Rediscover a lost discovery acknowledgement by the identical approval key and a lost case acknowledgement by its stable session-derived case key. Never bypass Core's uncertain dispatch protections. For dsh, reserve the existing shared UTC daily launch counter and mark launch intent atomically in Market. At most one reservation per session. A launch counts even if the process fails and may include many model calls. This is no monetary cap. Persist bounded returned bytes durably before artifact upload. A crash with intent and no saved output blocks as launch_unknown. Resume must never relaunch it. Require cancellation and a separately authorized new session if unrecoverable. A cancellation racing completion wins if committed before final publication.

## Automated verification and promotion

Core owns the decision. Run evaluation automatically on every session, including collection-only sessions, before dependent work. Collection-only can persist verified facts without launching paid discovery or a model. No per-company approval flag, manual registry entry or per-edge confirmation is required for clear evidence. Existing provider permissions govern spend separately.

### Decision rules

| Evidence | Decision | Effect |
|---|---|---|
| Unique authoritative identity or explicit supported relation meeting all checks | verified | Create or reuse the verified issuer or promote the observation immediately |
| Multiple plausible matches, unclear role, scope, date or attribution | ambiguous | Open one review item for the affected fact |
| Incompatible identifiers or credible contradictory statements about the same role and period | conflicting | Withhold disputed support and open one review item |
| Absent, stale or insufficient evidence | insufficient | Record a gap and re-evaluate when evidence changes |
| Invalid, unsupported, disabled, superseded or clearly negated claim | rejected | Exclude it and record a reason |

Missing data, failed lookups, budget limits and unsupported relation types never create approval requests. Retry transient errors under the normal job policy. A direct denial contradicting another credible assertion for the same period is a conflict. A later change of role can coexist with a dated historical fact.

**Company.** Resolve the instrument against exactly one current DuckDB directory row and a trusted, dated issuer registry snapshot in Core. Support a versioned bulk import from a configured authoritative data export so that onboarding does not depend on hand-curating RESEARCH_ISSUERS for every company. Retain the Step 1 registry as a compatible source. Record source URL, observation date, digest and configured freshness bound. Match instrument, ticker, ISIN, legal entity, Swedish registration number and profile key across the fields each source provides. Validate both checksums, validity intervals, alias collisions and existing ownership of identifiers. Never use a ticker or name alone. Create or reuse the canonical company and identifiers atomically through the existing issuer checks. A missing Core entity is a normal first run. A missing authoritative mapping is a gap. A competing mapping requires review. Never silently reassign identifiers.

**Relations.** Evaluate all current proposals for the verified issuer together after intake, including relevant existing support, before writing edges. Core reloads the immutable raw ID, revision, digest, exact proposal and surrounding text. Require a dated, attributable primary disclosure from an issuer-bound trusted source, an exact quote and uniquely resolved endpoints. An enabled domain alone does not establish authorship. Resolve a counterparty through an unambiguous canonical identity or authoritative record. A name match alone cannot create a person. Apply versioned Swedish and English rules for explicit affirmative statements, role direction, date and context. Only the existing four roles qualify.

| Role | Required statement |
|---|---|
| certified_adviser_for | Named adviser explicitly serves the issuer |
| issuing_agent_for | Named agent serves the issuer for the identified issue |
| partners_with | Both parties explicitly entered a collaboration. Canonicalize the symmetric pair |
| employed_by | A uniquely identified person is explicitly named CEO of the issuer. Keep person evidence private |

A clear issuer disclosure is sufficient. Keep its actual provenance without fabricating a second review URL. An extraction score, keyword, search snippet or syndicated copy cannot establish a fact. Exclude speculation, future plans and implied investment from underwriting. Route genuinely ambiguous language or competing credible claims to review. Preserve the observation date and any explicit effective period. Never infer a continuing mandate.

### Exceptions, audit and recovery

- Worker calls supply instrument and directory observation or issuer and document references. Core derives the decision from trusted inputs. Never accept caller-selected verdicts, roles, review URLs or model-written confirmations. Return decision IDs, reason codes, affected issuer or edge IDs and optional review IDs.
- Persist a versioned decision with source references, evidence fingerprints, policy version, outcome, actor, timestamps and supersession link. Deduplicate by fact, evidence set and policy version across sessions. Recheck eligibility and competing evidence under entity and graph locks. Commit decision, support and graph changes together. Replay after a lost response returns the existing result.
- Expose private Core review list, detail and resolve operations through the operator MCP profile. Show candidates, source excerpts, dates and the precise ambiguity or conflict. Allow selection of a supported candidate or rejection with a reason, reviewer identity and expected evidence version. Reject stale resolutions and attempts to bypass trust, privacy or identifier constraints. Reuse an adjudication for unchanged evidence. Changed inputs trigger fresh evaluation and close obsolete items.
- Unresolved issuer identity blocks issuer-specific work before spend. Recheck blocked sessions after resolution or registry refresh. A rejected issuer ends that attempt. Relation exceptions stay out of verified paths while unrelated research continues. Record them as gaps in the result. A resolved relation updates Core immediately and appears in subsequent snapshots without rewriting completed sessions or launching a second draft.
- Recheck support on current reads and invalidate it on source withdrawal, changed revision, retired identity or unresolved contradiction. Preserve independent valid support and the audit trail. Keep public graph, private person reads, case paths and change events consistent. Never export private review material to the Harness.

## Fixed workflow

1. **Resolve.** Use find_instrument, evaluate_company and get_entity to verify or reuse the issuer automatically. Apply the decision rules above before spend.
2. **Collect.** Search existing posts, events and relations. With discovery enabled, match one to five pinned keys against list_discovery for this issuer and submit queue_discovery once per key. Persist each job ID. Poll get_discovery every few seconds with bounded backoff. Respect existing budgets, expiry, attempts and uncertain outcomes. A filtered search still needs per-URL intake checks. Record rejected, expired, exhausted and missing outcomes explicitly. Bound waiting by a configurable deadline, then block unresolved jobs for inspection.
3. **Reconcile.** Follow raw IDs, public posts, traces and get_history where eligible. Refresh Core reads after intake. Preserve the seven-day news cutoff and existing historical report and announcement exceptions. Count shared raw IDs and syndicated copies once while retaining all source references. Separate proposals, verified public edges and restricted person evidence. Read current support through Core. Run evaluate_relations, checkpoint every decision and refresh verified edges before starting a case. Continue past individual exceptions.
4. **Snapshot.** Capture bounded fundamentals, prices and insiders for the matched instrument with the session date as through. Record source, units, currency, period, observation time, missing values and truncation. These are current snapshots with date filters. Empty results are gaps. When requested and eligible, use the reviewed case template with start_case, poll get_case and collect case_paths. Label skipped or unavailable evidence. Never fabricate a case thesis.
5. **Draft if enabled.** Require approved query strings and use the existing QueryPrompt and Runner. Only include explicitly permitted matching history, refreshed before disclosure. Reject mismatches and oversize inputs. Enforce existing five-query, 300-byte per query, 256000-byte input, 96000-byte normalized, four-minute and 64 KiB output limits. Do not feed private person evidence, traces or case internals to the model. Keep the unverifiedDraft envelope separate from validated findings. Record prompt/profile versions and tool availability. Live model reads may differ from the snapshot.
6. **Finalize.** Publish a versioned private manifest after all required artifacts verify. Include requested and executed phases, timestamps, evidence IDs, URLs, dates, revisions, digests, deduplication groups, edge visibility and support at capture, case/path references, numerical provenance, gap codes and artifact hashes. Separate proposals, automatic promotions, reused support, human resolutions, pending exceptions and excluded evidence. Include decision IDs and policy version. Record missing citations as gaps. A snapshot never certifies current support. Current claims require fresh Core reads.

## Artifact storage

Use one private immutable byte-store interface with put, open and stat. PostgreSQL holds ownership, provenance, sizes, media types, SHA-256, logical names and publication state. Store session evidence JSON, normalized permitted input, optional draft JSON and manifest JSON as objects. Keep Core originals in Core. Keep active PostgreSQL, DuckDB and temporary work on SSD. No database operates over an object-store mount.

| Setting | Development | Production |
|---|---|---|
| RESEARCH_STORAGE | fs | s3 |
| Location | RESEARCH_STORAGE_ROOT, absolute persistent directory outside the checkout | Private UpCloud Managed Object Storage bucket via S3 API |
| Configuration | Owner-only directory and files, no cloud credentials | RESEARCH_S3_ENDPOINT, RESEARCH_S3_REGION, RESEARCH_S3_BUCKET, RESEARCH_S3_PREFIX and dedicated access key pair supplied as secrets |

- Generate keys internally as `v1/sessions/<uuid>/<kind>/<sha256>` under the configured prefix. Whitelist kinds. Cap each artifact at 8 MiB and split larger evidence into numbered manifest entries. Never trust a client filename or expose a path. Version the manifest schema separately.
- Stage bounded bytes and pending metadata transactionally in Market. Write outside the transaction, verify size and digest by reading back, then link under the lease fence and clear staging bytes. Publish the final manifest pointer and success together. Retry the same bytes and key after interruption. Reuse an identical object, stop on a mismatch. Verify on retrieval before returning bytes. Do not rely on ETags as hashes. Report unreachable objects and orphans without automatic deletion.
- Filesystem writes use a rooted directory, reject symlink escapes, sync temporary files and atomically install without replacing existing content. Persist the directory entry. S3 uses an explicit TLS endpoint and scoped private credentials with read/write only for the research prefix. Use content-addressed keys and identical retry bytes without assuming vendor-specific conditional writes. Fail closed on bad configuration, never fall back to a local production directory.
- Keep objects private and treat historical snapshots as sensitive even after source changes. Block further model reuse on revoked support. Define operator retention, deletion and recovery procedures before production. Back up Market and object bytes independently and rehearse a restore against manifest hashes.

## Operations and acceptance

Run locally with isolated Core through the new additive verification migration after 016, dedicated Market PostgreSQL, a read-only DuckDB fixture and filesystem storage. Production target is a separate private UpCloud worker in Stockholm with persistent SSD, private connectivity to Core and Market, and an UpCloud S3 endpoint reachable from its network. Confirm [region availability](https://upcloud.com/docs/products/managed-object-storage/availability/) when provisioning. Follow [existing infrastructure conventions](../../../infra/README.md) for Haloy, OpenTofu and SOPS. Ship disabled configuration and a runbook. No provisioning or production cutover in this step.

Expose private metrics for queue age, lease recovery, phase duration, intake outcomes, launch reservations, uncertain calls, storage errors, bytes and disk headroom. Log opaque IDs and reason codes. Exclude source bodies, queries, prompts, drafts and secrets. Readiness checks database, selected storage and enabled tools without paid calls.

Acceptance requires the same logical manifest and hashes for identical frozen inputs on both backends, restart recovery without duplicate spend, cancellation, authenticated retrieval automatic first-run issuer verification and relation promotion, exception-only review and an isolated QBIM run using the [three existing queries](../../market/mcp.md). Compare unique evidence, graph visibility, paths and gaps against a manual run on the same fixtures. No fixed live result counts. The [plan](../plans/2026-12-24-research-server.md) defines the failure tests.

## Deferred work

| Later step | Boundary |
|---|---|
| 3 — Primary documents | Acquire filings and PDFs, run Docling/OCR, extract tables, manage document versions and cache large files |
| 4 — Research iteration | Plan follow-up searches, resolve gaps autonomously, reconcile conflicting sources and expand research loops |
| 5 — Financial analysis | Normalize statements, compute financial drivers, forecasts, scenarios, peer comparisons and valuation |
| 6 — Equity case | Compile and verify the complete Markdown report, validate claims and citations, review and publish |

Also defer public or multi-tenant access, remote MCP transport, distributed scheduling, automatic storage lifecycle policies and migration of prior archives. Defer new relation families, arbitrary registry crawling and model-only trust decisions. Preserve news eligibility and provider budgets.
