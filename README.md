# Eusocia (`.eus`)

Define a workflow in a text file, check it without executing commands, then run it locally. The language, CLI, local cache, and run history are MIT licensed. No account is required.

[Docs](https://eusocia.m31labs.dev/docs) · [Community](https://eusocia.m31labs.dev/community) · [Cloud pilot](https://eusocia.m31labs.dev/cloud)

## Run your first workflow

Download an [archive for your system](https://github.com/odvcencio/eusocia/releases/latest) and verify its SHA-256 against `SHA256SUMS`. Extract the executable onto your path. With Go 1.26.11 or later, you can also install from source.

```sh
go install github.com/odvcencio/eusocia/cmd/eusocia@v0.8.0
eusocia version
eusocia init
eusocia check pipeline.eus
eusocia run pipeline.eus
```

`init` creates [pipeline.eus](examples/pipeline.eus) in the current directory and refuses to overwrite a file. The example runs `echo` from your path. On Windows, use a shell environment with an `echo` executable or change `argv` to a command on your path.

```eus
param limit: duration = 1m30s

exec "hello" {
  argv = ["echo", "Hello, Eusocia!"]
  timeout = limit
}
```

Try `eusocia explain --param limit=2m0.5s pipeline.eus`. The compiler resolves overrides using the declared units, so a string like `"1h"` stays a string. Durations accept compound and fractional units, byte sizes accept `Mi` and `MB`, and money uses exact millionths of a US dollar. Try the [Go build](examples/release.eus), [retry](examples/retry.eus), and [approval](examples/approval.eus) examples in a trusted Go module.

## Editor integration

Each release ships `grammar.bin` and `highlights.scm`. Load the binary with gotreesitter's `LoadLanguage` and pass the language and query to `NewHighlighter`. In Go, `compile.GrammarBlob()` and `grammar.Highlights()` provide the same pair. After changing the grammar, regenerate the embedded blob with `go run ./cmd/eusocia-gen`. The grammar tests check for conflicts and stale output.

## Five Invariants

1. **One grammar (`GLR=0`)** — Installing providers or language runtimes never alters the syntax.
2. **One execution algebra** — Pipes (`|>`), fan-out/join (`|> [...] |> join`), `after`, `stage`, `parallel`, `group`, `matrix`, bounded dynamic `scatter`, speculative `race`, bounded `loop ... until`, `verify`/`gate`, and `approve`/`pause` compile to one typed `eusocia.IR`.
3. **Typed boundaries** — Explicit `Artifact<T>`, `Evidence<T>`, `Secret<T>`, `Env<T>`, durations (`ns`..`d`), byte sizes (`Ki`..`TB`), exact decimal `Money<USD>`, raw `` `...` `` shell commands, and shell-free `argv = [...]`.
4. **Pure compilation** — `parse`, `check`, `fmt`, `explain`, and `emit` never execute user code or adapters.
5. **Honest portability** — Unsupported capabilities fail statically (`EUS4201`) instead of silently degrading semantics.

## Native Run Telemetry & Config Sunsetting

Completed runs record a run number, environment fingerprint, total duration, and per-step timings and costs in `.eusocia/history/`. Compaction replaces older details with statistical summaries by plan and environment. Use `eusocia sunset` to retire a configuration and retain its history.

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
