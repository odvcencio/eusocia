# Eusocia contributor guidance

The [language specification](docs/language.md) and [generated EBNF](grammar/eusocia.ebnf) live in this repository. Regenerate the parser and EBNF together with `go run ./cmd/eusocia-gen`.

- **Core invariants**: One `GLR=0` grammar (`gotreesitter`/`grammargen`, zero CGO, zero external scanner), one typed `eusocia.IR` graph, typed boundaries (`Artifact<T>`, `Evidence<T>`, `Secret<T>`, `Env<T>`, exact micro-USD `Money`), pure compilation (`check`/`fmt`/`explain`/`emit` never execute user code or adapters), and honest capability negotiation (`EUS4201`).
- **Extensibility**: Register domains via `Dialect` and static `adapter.schema.json` manifests; out-of-process BYO language runtime adapters use pinned `eusocia.adapters.lock` + NDJSON stdio protocol (`prepare`, `invoke`, `event`, `result`). Never add target-specific keywords to `grammar/eusocia.grammar`.
- **Native observability & lifecycle**: `telemetry` and `lifecycle`/`retention` are first-class `core` constructs producing monotonic `RunDiagnostic` records, `EnvironmentSnapshot` fingerprints, compacted `RollupSummary` buckets, and queryable `SunsetRecord` tombstones (`history/`).
- **Go style**: Small interfaces, concrete constructor returns, wrapped contextual errors, table-driven tests with `t.TempDir`, `t.Setenv`, `t.Cleanup`. Verify with `CGO_ENABLED=0 go test ./...`, `go test -race ./...`, and `go vet ./...`.
