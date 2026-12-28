# Private company research server

Step 2 adds durable orchestration and automatic evidence decisions. Results are private research snapshots. A draft still needs factual verification. PDF acquisition, Docling, iterative searches, financial models and complete report publication remain deferred.

## Process layout

Run Core, its intake and case workers, and a dedicated Market PostgreSQL database. The separate Linux research worker runs researchd and its trusted kharo-mcp subprocess. The operator runs kharo or research-mcp over an SSH tunnel. The operator needs only the research URL and token. Keep the two databases, live DuckDB and working files on SSD.

A draft runs on the research worker with one of two runners. The default is `harness`, DeepSeek Harness through [the Go adapter](../../internal/adapter/harness/run.go) with a [profile without tools](../../agents/research/session.patch.yml). The other is `claude`, [Claude Code](../../internal/adapter/claude/run.go) for local drafts. Both get the same [prompt](../../agents/research/session.md) and evidence. The external executables are supplied separately. No installer runs during Go builds or server startup. Drafts are off by default, so development needs neither a runner nor a model key.

## Core preparation

1. Back up the database. On an isolated Core instance apply migrations through 018 with the existing migrate command. Never point a test at a production DSN.
2. Configure RESEARCH_REGISTRY_FILE on Core with a trusted bulk JSON export. Validate the supplier and freshness outside the model. The importer validates the entire snapshot and activates it transactionally on startup. A bad import is logged and Core starts anyway. The previous snapshot stays in force until it expires, also when the new file was meant to remove a company. Check the log after each change. Registry timestamps are UTC. The maximum supported freshness window is 365 days. Restart with a fresh export before expiration. Removing the file setting alone does not delete previously imported data.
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

The example profile is synthetic. Use a separate versioned JSON array in deployment. Company and ticker are case-insensitive aliases. Each profile pins instrument, ticker, ISIN, language and up to five exact search strings. Discovery and draft each require a matching profile permission, a server enable switch and explicit submission. AllowHistory additionally permits exporting matching history. Treat all other history, public reads and DuckDB results as provider-visible when enabling drafts. The case object supplies a bounded local thesis. Remove it to disable local cases for that profile.

The optional `private` field lists names to withhold from the model, such as `"private": ["Eva Ek"]`. It holds at most 50 names of 2 to 150 bytes each, and not the issuer. An invalid list stops startup. The list is part of the profile, so a change blocks unfinished sessions as profile_changed and a new draft needs a new key.

### Issuer releases

A profile query can be the address of the issuer's [release page](mcp.md#issuer-release-lists). It counts as one of the five. Approve the same address in Core and list it in the registry origins. Submit with `--discover`.

A list session makes no trace or post calls for its releases. These gaps can appear:

- `releases_truncated_<job>`: the page had more than 60 releases from the last 24 months.
- `history_incomplete`: a job has more documents than the paging limit. The rest is not in the evidence.

The worker reads every history page again on each attempt. If documents change during the read, no draft starts and the step is retried.

Deploy Core, kharo-mcp and researchd together. An older worker reads only the first ten documents of a job.

### What reaches the model

Only CEO and board members whose role the issuer itself has published reach the model. The same role proposal must appear in a document under the issuer's registered origins. A CEO also needs a clear CEO title next to the name. Owners, guarantors and investors are withheld unless the name marks them as an organisation. Quotes, titles and URLs that name a withheld person are removed. The worker only knows the names found in relation proposals and saved relations. Another name can still reach the model in these cases:

- A quote, title or URL names someone who is in no extracted relation.
- A person appears only in a company relation, such as a partnership, or as the target of an acquisition.
- A text uses only the first name of a withheld person.
- A person is named only by surname, and a release from the issuer's list has a company of that name, such as Ek and Ek AB.
- A withheld person's name contains a company form as a word, such as Asa. That word is not removed.
- A release writes a person with the surname As in capitals, such as EVA AS. That reads as a company.
- A recorded name contains a company word, such as Bank or Invest, outside a role.
- A name outside a role is recorded in lower case. Words without a capital letter are not treated as names there.
- A saved public relation records the same name as a company. For a certified adviser or issuing agent, AB, Aktiebolag and (publ) are ignored in the comparison.

Read the saved history before a draft and list such names in the profile's `private` field. A listed name is withheld even if the issuer has published the role. Quotes, titles, URLs and relations with the surname are removed, also for others with the same surname. A first name alone is not removed. The session gets the gap private_party_removed, without the name.

### Local drafts

Claude Code writes local drafts. It is refused when `RESEARCH_ENV=production`. Discovery and the draft incur provider charges. The profile must set allowDiscovery, allowDraft and allowHistory and have search strings.

1. Stop researchd.
2. Approve every search string of the profile in Core's [RESEARCH_QUERIES](mcp.md#optional-discovery-without-a-post). Instrument, company, lang and query must match the profile exactly. Core reads the variable from its process environment, not from .env. Export it in Core's shell and restart Core.
3. The search and intake workers start with the Core server. Search needs a search provider key, a Brave budget above zero and the quality classifier. Ingestion must not be paused. A search that stalls ends as poll_deadline, after 30 minutes by default. Use RESEARCH_POLL_DEADLINE=6h for release lists. Three attempts take 30 minutes, and DeepSeek's peak hours last up to four hours. Update Core before the worker, and both before collecting a list. Deploy Core, kharo-mcp and researchd from the same commit. An older worker cannot read the decision pages and does not wait for releases Core already knows.
4. In the researchd shell from [Development](#development), set the switches and the draft settings. Add `export KHARO_LOCAL_CASES=true` only for `--case`.

```sh
export KHARO_DISCOVERY=true
export RESEARCH_DRAFT=true RESEARCH_DAILY_LIMIT=1
export RESEARCH_RUNNER=claude
export RESEARCH_CLAUDE="$(command -v claude)"
```

5. Start `bin/researchd` again.
6. In the [operator shell](#operator-commands), first run the searches without a draft. No draft model is launched.

```sh
bin/kharo research QBIM --discover --key qbim-history-a
bin/kharo research result "$ID"
```

7. When the session has succeeded, check the saved history. It is in the `history-` records of the evidence artifacts. `kharo research artifact` returns base64 pages that must be decoded and joined. This download without a cursor returns the plain JSON. It uses RESEARCH_URL and RESEARCH_TOKEN from the operator shell. Set ID to the session id. Repeat for every evidence artifact that `result` lists.

```sh
curl -fsS -H "Authorization: Bearer $RESEARCH_TOKEN" \
  "$RESEARCH_URL/v1/research/sessions/$ID/artifacts/evidence-0000" |
  jq 'with_entries(select(.key | startswith("history-")))'
```

Add the full name of every private person you find to `private` in the profile. Then restart researchd.

8. Submit the draft with a new key. The approved searches are reused. A [release list](#issuer-releases) is reused only on the same UTC day. On a later day new releases can enter the draft, so repeat steps 6 and 7 first.

```sh
bin/kharo research QBIM --discover --draft --key qbim-local-a
```

A draft without `--discover` is paid for but has no documents. An unapproved query blocks a `--discover` session as approval_changed. Fix the approval, restart Core and resume. Without `--discover` it blocks a draft session as dependency_unavailable. Do not resume that session. Cancel it, fix the approval and submit again with `--discover` and a new key.

The daily limit counts launches per UTC day. With a limit of 1, an earlier launch the same day blocks the session as budget, before its evidence is published. Resume it the next day, or raise the limit, restart researchd and resume.

The runner asks for the `opus` model alias. It uses the saved login under HOME, or CLAUDE_CODE_OAUTH_TOKEN when set. Each session runs without tools in a temporary directory and times out after four minutes. The worker logs the cost Claude Code reports as total_cost_usd, also for a failed session.

For a local draft with DeepSeek Harness, use this block in place of the one in step 4, and keep `export KHARO_DISCOVERY=true`. Your secret manager must put DEEPSEEK_API_KEY into the environment. Node must satisfy `^24.22.3 || >=26.13.1`. The install command is untested here, so check that `--version` works before the first paid run.

```sh
pnpm add --dir "$PWD/bin/harness" @deepseek-ai/dsh@0.3.0-rc.4
export RESEARCH_DSH="$PWD/bin/harness/node_modules/.bin/dsh"
export RESEARCH_DRAFT=true RESEARCH_DAILY_LIMIT=1
unset RESEARCH_RUNNER
"$RESEARCH_DSH" --version
```

A bad draft setting stops startup. Both runner paths must be absolute and executable.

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

The following full request incurs provider charges when enabled. Matching discovery approvals reuse their existing Core jobs. The shared UTC limit counts model launches across Market commands, for both runners. It is not a dollar or token cap. This request needs KHARO_DISCOVERY=true and KHARO_LOCAL_CASES=true on researchd.

```sh
bin/kharo research QBIM --discover --case --draft --key qbim-step2-a
```

Register research-mcp as a separate operator stdio process to use submit_research, get_research, cancel_research, resume_research, get_research_result and read_research_artifact. The [private HTTP contract](../superpowers/specs/2026-12-24-research-server-design.md#operator-contract) uses the same inputs. Reads use id and optional integer cursor. For artifact reads supply artifact and concatenate decoded base64 chunks until nextCursor is zero. Verify SHA-256 against the result. Authenticated HTTP downloads without a cursor return raw verified bytes.

`--cutoff YYYY-MM-DD` sets the last date of evidence, inclusive, in Stockholm time. The default is the day of submission. A future date is refused. A past date cannot be combined with `--case`. The cutoff filters posts, events, relations, reports, prices, insiders and the history sent to the model. Stored discovery job, history, entity, trace and post records are not filtered. The model input can carry capture dates after the cutoff. To replay a key, repeat the same cutoff. This request needs KHARO_DISCOVERY=true on researchd.

```sh
bin/kharo research QBIM --discover --draft --cutoff 2026-09-30 --key qbim-cutoff-a
```

## Exceptions and recovery

- Use an authenticated human kharo-mcp with KHARO_REVIEWS=true. Call list_verification_reviews, then get_verification_review with id. Inspect the proposal, evidence, candidate identities and competing statements. Call resolve_verification_review with id, version, action (accept or reject), reason and candidate when several identities are supported. A candidate is a registry party key or directory candidate hash. A mismatched identifier requires corrected source data. Review cannot override checksums or ownership. Re-read on version conflict.
- Identity exceptions pause paid work. Relation exceptions leave unrelated work running. A completed session is immutable. Use a new key for a refreshed snapshot. Correct missing registry data or stopped workers and resume a recoverable block. A changed profile requires restoring the original profile or submitting a new key.
- A failed or interrupted draft publishes the evidence. A failed launch also publishes its input. The input may be missing if the worker stopped during the launch. The session still finishes, with the draft_unavailable gap, and kharo says that the draft is missing. A new draft needs a new key. Check the worker log. If the status shows reserved true, the launch counted and the provider may have charged, so inspect the provider ledger.
- For an uncertain search, inspect the original discovery ID and follow Core recovery rules. Cancelling a session cannot undo a shared Core job.
- Check /live and /ready locally. Monitor authenticated /metrics, disk headroom, pending uploads, old jobs, expired leases, blocked reasons and daily provider balances. Rotate tokens by supplying the retiring value in RESEARCH_PREVIOUS_TOKEN during a restart, switching clients, then removing it. Restart workers to rotate service credentials.
- Back up Market and object bytes independently. To restore, stop claims, restore both to an isolated instance, verify each session manifest and every listed digest, then test retrieval before enabling workers. Compare object listings with research_artifacts using session, kind and digest. Investigate orphans and missing keys. Keep deletion manual under the data owner's retention schedule. Expire sensitive archives and associated backups together. Never remove a referenced key independently.
- For rollback, disable new clients, drain or cancel local work and stop researchd. Leave the additive migrations, audit records, pending bytes and bucket intact. Inspect unresolved launch intents before restarting.

Policy issuer-v3 evaluates existing decisions again. Before rollout on a database with existing decisions, list human rejections and human issuer choices. They are the current rows in research_decisions with a resolution. A new evaluation replaces them.

## Production on UpCloud

The worker runs on its own server, apart from the news site. [infra/tofu-research](../../infra/tofu-research) creates the server and a private bucket. Only SSH is open. `researchd` listens on the server's loopback address and calls Core over its public HTTPS address. Market PostgreSQL runs on the same server and takes logins from the `research` system user only. The bucket's user can read, write and list, but not delete.

[deploy.sh](../../infra/research/deploy.sh) runs on your computer. The [settings](../../infra/research/worker.env) and the [service](../../infra/research/researchd.service) keep search and drafts off.

### Create the server

Run this from the main checkout, never from a worktree. OpenTofu's state is a local file, and it disappears with the worktree.

1. Check the price of the server plan, its daily backup and the object storage. The backup keeps one day.
2. Copy `terraform.tfvars.example` to `terraform.tfvars` in `infra/tofu-research` and set your SSH public key.
3. Prepare OpenTofu and commit the new `.terraform.lock.hcl`:

```bash
tofu -chdir=infra/tofu-research init
```

4. Read the plan. It must only add resources, and none may be named `kharoborathus`. The bucket `kharoborathus-research` is the exception.

```bash
infra/secrets.sh prod:tofu tofu -chdir=infra/tofu-research plan -out=research.tfplan
```

5. Create everything. Billing starts here. Then back up `infra/tofu-research/terraform.tfstate`. It holds the only copy of the storage secret until step 8.

```bash
infra/secrets.sh prod:tofu tofu -chdir=infra/tofu-research apply research.tfplan
```

6. Set the address and check the first start. Both commands must succeed. Otherwise read `/var/log/cloud-init-output.log` on the server.

```bash
export RESEARCH_HOST="deploy@$(infra/secrets.sh prod:tofu tofu -chdir=infra/tofu-research output -raw ipv4)"
```

```bash
ssh "$RESEARCH_HOST" 'cloud-init status --wait; test -e /var/lib/kharo-setup-done && sudo -n true && echo ready'
```

7. Turn on versioning for the bucket in UpCloud's control panel, before any real data. The research user cannot delete, but it can overwrite.
8. Create `infra/secrets/prod/vault.sealed/kharoborathus/research.yaml` with the names below under `stringData`. Follow [the steps for a new vault file](../../infra/README.md#secrets), and commit it once every value reads `ENC[...]`. These two commands print the storage keys:

```bash
infra/secrets.sh prod:tofu tofu -chdir=infra/tofu-research output -raw s3_access_key
```

```bash
infra/secrets.sh prod:tofu tofu -chdir=infra/tofu-research output -raw s3_secret_key
```

| Name | Value |
|---|---|
| `MARKET_DATABASE_URL` | `postgres:///market?host=/var/run/postgresql&user=research` |
| `KHARO_ADMIN_SESSION` | The `session` cookie of a separate Core account that is not a reviewer |
| `RESEARCH_TOKEN` | `openssl rand -hex 32` |
| `RESEARCH_S3_ACCESS_KEY`, `RESEARCH_S3_SECRET_KEY` | From OpenTofu |
| `DEEPSEEK_API_KEY` | A key with a prepaid limit |
| `RESEARCH_PREVIOUS_TOKEN` | Only while changing the token |

9. Test the bucket. The test also checks that a delete is refused. Its small objects stay under `check/`.

```bash
export RESEARCH_S3_ENDPOINT="$(infra/secrets.sh prod:tofu tofu -chdir=infra/tofu-research output -raw s3_endpoint)"
```

```bash
RESEARCH_S3_REGION=europe-3 RESEARCH_S3_BUCKET=kharoborathus-research TEST_RESEARCH_S3=1 infra/secrets.sh prod:research go test -count=1 ./internal/adapter/researchstore -run TestLiveStore -v
```

### Deploy

The first time, send everything in this order. Later, send only what changed. Keep the profile file outside the repository, since it names private persons. Close DuckDB before sending its file.

```bash
infra/secrets.sh prod:research infra/research/deploy.sh secrets
```

```bash
infra/research/deploy.sh profiles <profiles.json>
```

```bash
infra/research/deploy.sh market <market.duckdb>
```

```bash
infra/research/deploy.sh app
```

- `app` needs `RESEARCH_HOST`, `RESEARCH_S3_ENDPOINT` and a checkout without uncommitted or untracked files. Any clean checkout of the released commit works, also a worktree. It waits up to 60 seconds for `/ready`. If the new version is not ready, the previous one returns with its settings.
- `rollback` starts the next older version and keeps the current settings. The server keeps three versions. After a deploy that was cut off by a server restart, `rollback` first returns to the version before it and stops there.
- `secrets` and `profiles` restart the service but do not wait for it. Check `/ready` afterwards. An invalid profile replaces the old file and stops the service, so keep the last good one.
- Stopping PostgreSQL by hand also stops `researchd`. Start both again.
- `app` stops while another deploy runs. If your computer lost its network in the middle, the lock clears by itself after a few minutes.
- To turn search or drafts on, change `KHARO_DISCOVERY` or `RESEARCH_DRAFT` in `worker.env`, commit and run `app`. Turn them off the same way.

### Daily use

Keep the tunnel open in one terminal and use the [operator commands](#operator-commands) in another, with `RESEARCH_URL=http://127.0.0.1:8790`. Build `kharo` as in [Development](#development) and load only its token:

```bash
export RESEARCH_TOKEN="$(infra/secrets.sh prod:research printenv RESEARCH_TOKEN)"
```

```bash
infra/research/deploy.sh tunnel
```

```bash
curl -fsS http://127.0.0.1:8790/ready && echo ready
```

The log is on the server:

```bash
ssh "$RESEARCH_HOST" sudo journalctl -u researchd -n 100
```

The Core session lasts 30 days. When it has expired, `/ready` fails and so does `app`. Sign in again with the same account, update `KHARO_ADMIN_SESSION` in the vault and run `secrets`. `/ready` stays good while Core is down.

### Restore

UpCloud's daily backup covers the whole disk, with Market PostgreSQL, settings and secrets. The bucket is not in it. To check a backup, restore it to a new disk and attach that as an extra disk to a throwaway server. Do not boot from it, because `researchd` would start as a second worker with live access. Then compare the database with the bucket as in [recovery](#exceptions-and-recovery). Delete the disk and the server afterwards, since they hold live secrets.

## Offline verification

Run `go test -v ./internal/researchserver -run TestQBIM` with the embedded PostgreSQL prerequisites and DuckDB CLI. The fixture starts from empty Core, runs the Go CLI, stdio MCP, simulated search/filter, a synthetic archived announcement, real PostgreSQL and DuckDB queries, automatic verification, casework and a fake draft. It reopens the queue after staging and replays a completed object write. No model installation or API key is required.
