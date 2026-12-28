# Launch and recovery

## First release

1. Merge the complete release into `main`. Include migrations 006 through 008 for urgency, relevance and events, [009](../../internal/migrations/009_article_flow.sql), [010](../../internal/migrations/010_operations.sql), the new Go files, both workflows and the executable scripts under `infra`. A push to a feature branch does not deploy.
2. Watch [CI/CD](../../.github/workflows/deploy.yml). Tests, an image build and a successful backup rehearsal gate schema changes. The workflow takes a snapshot while the old service is online. It verifies the restore and applies the new migrations to that disposable copy before encrypting and uploading the original dump.
3. Expect API downtime. CI stops the old API, verifies shutdown through Haloy, migrates the database, then deploys the replacement. If migration or deployment fails after shutdown, the API can remain down. Inspect the failed job and schema version before retrying. Do not start a pre-009 worker against the new schema.
4. Verify `GET /posts?limit=1` and the signed-in admin overview. Migration 010 starts ingestion **paused**. Later deployments preserve the saved setting. Check Jev and DeepSeek credentials before resuming. Missing Jev configuration bypasses quality checks for sourced articles.
5. Review the enabled active sources. Start with five to ten known sources and avoid bulk archive requests initially. New sources and approved proposals automatically queue their archives. **Resume ingestion** starts all eligible work, including any backlog. **Pause ingestion** blocks new paid reservations and cancels worker groups within the next three-second polling cycle. Already sent calls can still cost money. Interrupted article leases recover within ten minutes.
6. Review the first 100 publications for relevance, language, dates, duplicates and tag quality. Check queue age, failure counts, database growth and budget use across one full UTC day and one off-peak window. Expand in batches only if enrichment catches up. The suggested first milestone is 10,000 published articles.

## Research release

Migrations 012 through 018 add private research. They run through the same rehearsal and downtime as above. Core keeps running when the issuer registry is missing or invalid and logs the cause. Release lists are read while Brave stays at zero. Turn the registry on in a second release, after its file is on the server. See the [research server guide](../market/research-server.md).

Rehearsed on 2026-12-28 with the production backup from 2026-12-27, 1.8 GB. The seven migrations took 2 to 3 seconds. The new API returned the same posts, events and entities as the old one.

The old API also works on schema 18, so going back needs no restore. Roll back the image with `infra/secrets.sh prod:app infra/haloy.sh rollback api -- <id>`. Do not push a plain revert. It removes migrations 012 through 018, and `migrate` then refuses schema 18. If the old code must be pushed, keep `internal/migrations` as it is.

## Daily spending

The initial application budget is **$5 per UTC day**, up to $155 over 31 days. It resets at 00:00 UTC. This excludes hosting and any other clients using the same API accounts.

| Provider | Daily budget | Initial daily attempts | Reservation per attempt |
| --- | ---: | ---: | ---: |
| Jev | $1 | 2,000 | $0.05 |
| DeepSeek Flash | $4 | 400 | $0.32 |
| Brave | $0 | 0 | Search disabled |

Under Daily provider limits in the admin overview, edit the Jev and DeepSeek call and USD caps independently. Saving applies to new reservations immediately and preserves usage for the current UTC day. Both caps must have room for the next request. Setting either to zero blocks new requests. Brave remains disabled. PostgreSQL reserves capacity before each outbound attempt, including SDK retries. A call waits if its full reservation cannot fit. A valid usage response replaces the hold with a conservative estimate rounded up to a microdollar. Failed, interrupted or unmetered calls retain their hold. Setting a request cap to zero still allows unpaid ingestion to build a backlog. Use the global pause to stop the pipeline.

Rates checked on 2026-12-16 use [Jev text input pricing](https://typesafe.ai/pricing) of $0.042 per million tokens and [DeepSeek Flash peak pricing](https://api-docs.deepseek.com/quick_start/pricing/) of $0.30 per million uncached input tokens and $1.20 per million output tokens. Jev requests are limited to 1 MiB. Flash output is capped at 4,096 tokens. Actual invoices may differ due to caching, discounts, model changes and provider accounting. Review rates and reservations before changing models. Use provider-side prepaid limits for an independent billing safeguard.

## Operations

- The overview refreshes every 30 seconds. Daily usage per publication divides UTC spend including reservations by newly created posts since midnight. Pipeline activity uses rolling 24-hour counts. Stages can include earlier arrivals and resyncs. Fetch counts come from successful trace steps, which include feed fallback. Source rates cover the 30 busiest sources with settled revisions.
- Database size is sampled hourly. The growth estimate needs a sample at least 24 hours old. The daily backup checks the filesystem hosting PostgreSQL and fails at 80% utilization. Monitor failed Actions runs. A database size reading excludes other files on the host.
- A delayed backfill retries after ten minutes. Inspect `SELECT source_id, page, ready_at, last_error FROM backfill_jobs ORDER BY ready_at`. Each page commits together with its cursor. Archive content can move between requests, so cursor recovery cannot guarantee an immutable history.
- The [backup workflow](../../.github/workflows/backup.yml) runs daily at 02:17 UTC and before migrations. GitHub retains encrypted artifacts for seven days. The production environment needs the Haloy token and PostgreSQL password. Keep the private age identity corresponding to `BACKUP_RECIPIENT` accessible independently of the server. Update the recipient on key rotation.

## Restore

Download the appropriate `database-*` artifact and extract `production.dump.age`. Use a fresh PostgreSQL 18 database with the repository's Swedish dictionary image. Point the standard libpq environment variables at that isolated target. Verify the destination before restoring.

```bash
set -o pipefail
age --decrypt -i "$AGE_IDENTITY_FILE" production.dump.age |
  pg_restore --exit-on-error --no-owner --no-acl --dbname="$PGDATABASE"
psql -X -v ON_ERROR_STOP=1 -c 'SELECT version FROM schema_version' -c 'SELECT count(*) FROM raw_posts'
```

Check article counts, the newest published items, source configuration and schema compatibility. Keep ingestion paused during cutover. A restore can lose writes after the snapshot, including paid-call counters. Reconcile today's usage before resuming and keep the original volume until the restored service is verified.
