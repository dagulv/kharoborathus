# Market research worker

Market reads the core [change feed](../kb/change-feed.md) into a dedicated PostgreSQL database. The research command claims one event for a selected entity, runs DeepSeek Harness and saves a finding with citations. The core ingestion process and its model budget are independent.

## Build and sync

Use a dedicated empty PostgreSQL database. Supply its connection string in `MARKET_DATABASE_URL` and the public API base URL in `KHARO_API`. Market creates its [tables](../../internal/market/schema.sql) on startup. Build from the repository root.

```sh
export PATH="$PWD/bin:$PATH"
mkdir -p bin
go build -o bin/market ./cmd/market
go build -o bin/kharo-mcp ./cmd/mcp
go build -o bin/research ./cmd/research
market -pages 10
market -entity volvo-cars
```

Replace the example key with a canonical public entity key. Each sync reads up to 100 changes per page and exits at the end of the feed. Schedule repeated invocations to keep up. Listing prints up to 50 records as JSON lines, newest revision first. Neither command calls a model.

The worker groups event and membership changes by event UUID and refreshes the public snapshot. Changes to known entities, tracked posts and their duplicates can refresh it too. It retains up to 12 recent original post summaries with source IDs, trust flags, timestamps and URLs. Duplicate counts are separate. A missing public event removes its projection. A failed fetch leaves the page uncommitted. The cursor and event updates commit together.

## Optional market reaction

Use the event and entity UUIDs from the listing. Supply adjusted closes for the same two timestamps, in comparable currencies, with a named benchmark and data source. The interval must start before the event and end at or after it. This synthetic example shows the input shape.

```sh
market -reaction <<'JSON'
{
  "eventId": "00000000-0000-4000-8000-000000000001",
  "entityId": "00000000-0000-4000-8000-000000000002",
  "instrument": "EXAMPLE", "benchmark": "EXAMPLE-INDEX", "source": "fixture",
  "before": "2026-01-01T16:00:00Z", "after": "2026-01-02T16:00:00Z",
  "stockStart": 100, "stockEnd": 105, "indexStart": 200, "indexEnd": 204
}
JSON
```

Market calculates each simple return as end divided by start minus one. The example gives a 5% instrument return and a 2% benchmark return, so abnormal return is 0.03, or three percentage points. The caller supplies the instrument mapping. Market checks the event, entity and dates. One measurement is kept per event. Replacing it invalidates a prior finding.

## Run one investigation

Install the tested CLI in a worker environment with Node satisfying the package engine range (`^24.22.3 || >=26.13.1`). Put its executable and the Go binaries on an absolute PATH. Supply `DEEPSEEK_API_KEY` from the worker secret store. The research command sends evidence and tool results to the model provider and incurs API charges.

```sh
pnpm add --dir "$PWD/bin/harness" @deepseek-ai/dsh@0.3.0-rc.4
export PATH="$PWD/bin/harness/node_modules/.bin:$PATH"
research -entity volvo-cars -daily-limit 10
market -entity volvo-cars
```

Use the same daily limit across workers. The shared UTC counter counts reserved runs, including failures. It does not impose a dollar or token cap. A claim lasts ten minutes, the CLI times out after four minutes, and failed jobs can be retried on later invocations up to three attempts per evidence version. No scheduler is installed. A changed snapshot invalidates an in-flight claim. Invalid JSON, mismatched events, unknown or repeated citations and incomplete findings are rejected. Citation checks establish membership only. Review factual accuracy before using findings.

The [profile overlay](../../agents/research/cordis.patch.yml) loads the [Harness MCP client](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/subsystems/mcp.md) in a temporary [headless session](https://github.com/deepseek-ai/deepseek-harness/blob/master/packages/bundle/headless/README.md). It disables shell, filesystem, web and delegation tools. The [research MCP server](mcp.md) supports public reads and optional read-only local DuckDB access. See the same guide for query-only drafts without an event. The runner omits database credentials and discards the temporary session after execution.

Run the optional integration test with both executables on PATH. It uses local fixtures and a dummy key.

```sh
TEST_DSH=1 go test -count=1 ./internal/adapter/harness
```

## Current limits

Market follows public events. It has no provider subscriptions, instrument directory, forecasting, notifications or user interface yet. The feed does not replay a hidden event solely because its entity later becomes public. A new event or membership change will refresh it. The price window is supplied externally.

## Persistent research sessions

Use the [research server runbook](research-server.md) to submit and recover company research by ID. The operator machine needs only the CLI or jobs MCP client. Paid drafts need a runner on the research worker, DeepSeek Harness by default or Claude Code for local drafts.
