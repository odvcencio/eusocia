# Eusocia contributor guidance

Eusocia is implemented in pure **Kuda (`0.16.0`)** with **`deltadb@v0.6.0`** as its embedded ACID SQL / orchestration state plane. There is zero Go and zero CGO in this repository.

The [language specification](docs/language.md), [source grammar](grammar/eusocia.grammar), and [generated EBNF](grammar/eusocia.ebnf) live in this repository. Embedded GTSV3RAW parse tables live in [syntax/grammar_tables.kd](syntax/grammar_tables.kd).

- **Core invariants**: One `GLR=0` grammar (`syntax/gtsv3.kd`, zero CGO, zero external scanner), one flat zero-GC typed `ir.Program` graph, typed boundaries (`Artifact<T>`, `Evidence<T>`, `Secret<T>`, `Env<T>`, exact micro-USD `Money`), pure compilation (`parse`/`check`/`fmt`/`explain`/`emit` declare no `/proc:exec`, `/net`, `/env`, or `/fs:wo` capabilities), and honest capability negotiation (`EUS4201`).
- **Extensibility**: Register domains via `dialect/` and static `adapter.schema.json` manifests; out-of-process BYO language runtime adapters use pinned `eusocia.adapters.lock` + SHA-256 verification (`adapter/`). Never add target-specific keywords to `grammar/eusocia.grammar`.
- **Native observability, lifecycle & orchestration**: `telemetry` and `lifecycle`/`retention` are first-class `core` constructs producing `EnvironmentSnapshot` fingerprints, `RunDiagnostic` records, and `SunsetRecord` tombstones (`history/` with JSON and DeltaDB backends). `cluster/` implements the DeltaDB-backed declarative agent orchestration state plane (`WorkerPool`, `ActorTemplate`, `Gateway`, `Actor`, `WorkflowRun`, `Checkpoint`).
- **Kuda style**: Go-style capitalization (no `pub`), no unused imports (`KD2050`), never name identifiers `at` or `cap`, use `u8` literals instead of single-quoted chars, `.{ ... }` struct literals, flat index slabs instead of recursive heap pointers, and explicit `uses /...` capability annotations.
- **Verify**:
  - `kuda check --no-cache ./cmd/eusocia`
  - `kuda build --no-cache -o dist/eusocia ./cmd/eusocia`
  - `kuda build --no-cache -o /tmp/eusocia-kuda-tests tests/kuda_unit_test.kd && /tmp/eusocia-kuda-tests`
  - `python3 tests/e2e_parity_test.py --binary ./dist/eusocia`
