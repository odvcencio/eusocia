# Eusocia (`.eus`)

A universal, declarative workflow & pipeline language with a deterministic `GLR=0` grammar (`gotreesitter`), a typed graph IR, native run diagnostics and config sunsetting, and Bring-Your-Own (BYO) out-of-process language runtime adapters.

## Five Invariants

1. **One grammar (`GLR=0`)** — Installing providers or language runtimes never alters the syntax.
2. **One execution algebra** — Pipes (`|>`), fan-out/join (`|> [...] |> join`), `after`, `stage`, `parallel`, `group`, `matrix`, bounded dynamic `scatter`, speculative `race`, bounded `loop ... until`, `verify`/`gate`, and `approve`/`pause` compile to one typed `eusocia.IR`.
3. **Typed boundaries** — Explicit `Artifact<T>`, `Evidence<T>`, `Secret<T>`, `Env<T>`, durations (`ns`..`d`), byte sizes (`Ki`..`TB`), exact decimal `Money<USD>`, raw `` `...` `` shell commands, and shell-free `argv = [...]`.
4. **Pure compilation** — `parse`, `check`, `fmt`, `explain`, and `emit` never execute user code or adapters.
5. **Honest portability** — Unsupported capabilities fail statically (`EUS4201`) instead of silently degrading semantics.

## Native Run Telemetry & Config Sunsetting

Every Eusocia run records monotonic `run_number`, sanitized `EnvironmentSnapshot` + `env_fingerprint`, total duration, and per-step durations/costs in `.eusocia/history/`. Older detailed runs compact cleanly into per-`(semantic_plan_hash, env_fingerprint)` statistical `RollupSummary` buckets, and `eusocia sunset` retires old configs while preserving 100% of their run history.

## CLI

```bash
eusocia parse pipeline.eus
eusocia check pipeline.eus
eusocia fmt -w pipeline.eus
eusocia explain pipeline.eus
eusocia emit --target eusocia-ir-json pipeline.eus
eusocia run pipeline.eus
eusocia runs --status running --pipeline release
eusocia status <run-id>
eusocia approve <run-id>
eusocia signal <run-id> <signal-name>
eusocia pause <run-id>
eusocia stop <run-id>
eusocia cancel <run-id>
eusocia resume <run-id> [pipeline.eus]
eusocia history --pipeline release
eusocia sunset --reason "Migrated to v2" --replaced-by v2/release.eus old.eus
eusocia adapters verify eusocia.adapters.lock
```
