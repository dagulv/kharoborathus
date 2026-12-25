# QBIM acceptance fixture

The instrument and three exact search strings reproduce the operator sequence in [the MCP guide](../../../../docs/market/mcp.md). All provider replies, registry bindings, source text, financial values and draft prose are synthetic. The test authorizes a fixture host in an isolated database. Never reuse that binding in a live registry. These are engineering checks and make no claims about the company.

| Check | Expected | Observed in the offline test |
|---|---|---|
| Initial posts and active issuer | Empty Core | Empty Core |
| Discovery | Three approved queries with a repeated link | Three jobs, one archived release |
| Identity and graph | One partnership with no manual step | One verified partnership, zero review items |
| Case | One supported path | One path |
| Local fundamentals | Fixture quarterly revenue of 123 SEK | 123 SEK |
| Draft | One simulated launch and unverified output | One launch across replay and restart |
| Publication | Four private artifacts | Evidence, input, draft and manifest |
| Storage recovery | Identical bytes on filesystem and simulated S3 | All four readbacks matched after replaying a lost acknowledgement |
| New request key | Reuse jobs and relation | All three job IDs reused, one reused decision |
| Contradictory evidence in the separate Core test | Withhold disputed support until a versioned resolution | Edge withdrawn, unauthorized and stale resolutions denied, authorized decision reused |

The fixture pins financial dates. Session IDs, downstream UUIDs and capture times vary. The storage comparison uses the same staged bytes during one run. Each manifest records the SHA-256 of every data artifact. The result listing supplies the digest of the manifest itself. The test verifies the downloaded manifest independently. Expected coverage gaps include absent insider rows and unavailable annual and trailing reports. The synthetic draft has no verified citations.

Run `go test -count=1 -v ./internal/researchserver ./internal/adapter/postgres -run 'TestQBIM|TestAutoIssuer|TestInterruptedDraft'`. The workflow uses a real Go CLI, stdio tool server, local DuckDB, ephemeral PostgreSQL databases, the existing discovery worker and local case worker. It injects a fixture extraction into the archive adapter after discovery. A fake Runner substitutes for the paid model. The jobs MCP uses an in-memory SDK transport. Live UpCloud, search, extraction and DeepSeek are outside this test.
