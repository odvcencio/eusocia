# Eusocia (`.eus`)

Write a **recipe** in a `.eus` file. Give each step a name and say which results it needs. Eusocia works out what can run together and records what finished so you can pick up after a pause. The language, CLI, local cache and run history are MIT licensed. No account is required.

**Language references** · [Language specification](docs/language.md) · [Eusocia grammar](grammar/eusocia.ebnf)

[First steps](https://eusocia.m31labs.dev/docs) · [Visual guide](https://eusocia.m31labs.dev/docs/concepts#patterns) · [Recipes](https://eusocia.m31labs.dev/examples) · [Community](https://eusocia.m31labs.dev/community) · [Cloud pilot](https://eusocia.m31labs.dev/cloud)

## Run your first recipe

Download an [archive for your system](https://github.com/odvcencio/eusocia/releases/latest) and verify its SHA-256 against `SHA256SUMS`. Extract the executable onto your path. With **Kuda 0.26.0** (`deltadb@v0.9.0`, `kudanetes@v0.26.0`, `shimu@v0.11.0`), build from source with zero Go and zero CGO:

```sh
kuda run build.kd -- build
dist/eusocia version
dist/eusocia init
dist/eusocia check pipeline.eus
dist/eusocia explain pipeline.eus
dist/eusocia run --format json pipeline.eus

# Durable ops, adapters & persistent DeltaDB BM25 history recall
dist/eusocia adapters pin --dialect kuda_eval --name kuda-eval --command ./dist/kuda-eval --schema examples/adapters/kuda-eval/adapter.json
dist/eusocia recover --resume
dist/eusocia backfill --param day --range 1..3 --dry-run pipeline.eus
dist/eusocia cron install --every 1h --name my-job pipeline.eus
dist/eusocia history list --format json
dist/eusocia history search "refund rounding" --limit 10
dist/eusocia history recall "PASS add"
dist/eusocia history compact --keep 10

# Zero-checkout CoW `cells ws` worktrees, deterministic replay, multi-model forking & proof-carrying `prbot race`
dist/eusocia mod lock pipeline.eus && dist/eusocia mod verify pipeline.eus
dist/eusocia check --locked pipeline.eus
dist/eusocia lsp                                # embedded pure-Kuda JSON-RPC 2.0 LSP over stdio
dist/eusocia memory index race.prov.json && dist/eusocia memory recall "bounds overflow" --json
dist/eusocia ws exec --tier=1 --kuda --base . --record-tape run.eus.tape pipeline.eus
dist/eusocia replay run.eus.tape --tier=1 --json
dist/eusocia replay <run-id|inu.tape.json> --from-step 1 --fork-models "cursor:gpt-5,openrouter:claude-opus-4" --races-dir .eusocia/races --json
dist/eusocia diff-runs <runA> <runB> --json
dist/eusocia run --ws-ephemeral --tier=1 --kuda pipeline.eus
dist/prbot race --agent inu --agent-harness /abs/harness --base . --candidate fix1="fix bug A" --candidate fix2="fix bug B" --pkg ./cmd/app --diff-scope "src/*.kd" --max-cap-delta none --require-verify --require-zero-alloc --derive-sandbox --escalate-backend openrouter:claude-opus-4 --memory-db .eusocia/memory.tbs1 --budget '$0.05' --races-dir .eusocia/races --provenance race.prov.json
dist/eusocia ui --port 7891 --dir . --races-dir .eusocia/races --token SECRET pipeline.eus  # /, /cluster, /runs, /races, /forks

# Standalone Kudanetes (k8d) lives in github.com/odvcencio/kudanetes@v0.26.0
# Lockfile kuda.lock is committed and verified with `kuda lock --verify`.
dist/eusocia import k8s deploy.yaml             # pure zero-capability K8s YAML translation
dist/eusocia import k8s deploy.yaml --apply --skip-secrets
dist/eusocia emit --target kudanetes --isolation cells --volume repo:/work:ro pipeline.eus > job.json
dist/eusocia emit --target kudanetes --isolation vm --fed-region us-west --fed-tier gpu --fed-max-cost-micros 1000 --fed-spillover pipeline.eus > job-fed.json
dist/eusocia run --cluster 127.0.0.1:6443 --cluster-token SECRET --isolation cells --volume repo:/work:ro pipeline.eus
dist/eusocia cluster search "job failed" --limit 10
dist/eusocia inspect .eusocia/runs/<run-id>/provenance.json
dist/prbot demo clean                           # pure-Kuda pr-bot demo (zero Go, zero sh)

# Multi-arch static release packaging (linux/amd64 + linux/arm64 + SHA256SUMS)
kuda run build.kd -- release

# Built-in `eusocia cluster` commands backed by kudanetes.cluster
dist/eusocia cluster up --detach
dist/eusocia cluster status
dist/eusocia cluster top
dist/eusocia cluster backup state.bak.tbs1
dist/eusocia cluster restore state.bak.tbs1
dist/eusocia cluster down
dist/eusocia cluster self-check
dist/eusocia cluster doctor
dist/eusocia cluster submit pipeline.eus
dist/eusocia cluster logs <job-id> --follow
dist/eusocia cluster events --follow
dist/eusocia cluster exec <actor-id> -- /bin/echo hello
dist/eusocia cluster cron list --json
dist/eusocia cluster cron add tick --every 60 -- /bin/echo ok
dist/eusocia cluster cron delete tick
dist/eusocia cluster artifacts put <run-id> notes.txt ./notes.txt
dist/eusocia cluster artifacts list <run-id> --json
dist/eusocia cluster artifacts get <run-id> notes.txt -o ./out.txt
dist/eusocia cluster secret set API_KEY --from-env API_KEY --ns default
dist/eusocia cluster secret rotate API_KEY --from-env API_KEY_NEW --ns default
dist/eusocia cluster secret transit encrypt API_KEY "payload" --aad ctx --ns default
dist/eusocia cluster secret transit decrypt API_KEY "vault:v1:..." --aad ctx --ns default
dist/eusocia cluster secret transit rewrap API_KEY "vault:v1:..." --aad ctx --ns default
dist/eusocia cluster secret list --json
dist/eusocia cluster secret delete API_KEY
dist/eusocia cluster vault init --shares 3 --threshold 2 --json
dist/eusocia cluster vault status --json
dist/eusocia cluster vault seal
dist/eusocia cluster vault unseal <share_hex>
dist/eusocia cluster rollout my-svc --image local://app:v2 --json
dist/eusocia cluster factotum sign API_KEY "payload" --ns default
dist/eusocia cluster factotum verify API_KEY "payload" <hmac_sha256> --ns default
dist/eusocia cluster factotum seal API_KEY "plaintext" --nonce-hex <24-hex> --aad ctx --ns default
dist/eusocia cluster factotum open API_KEY <nonce_hex> <sealed_hex> --aad ctx --ns default
dist/eusocia cluster 9p ls /
dist/eusocia cluster 9p cat /status
dist/eusocia cluster cpu --mount ./workspace --rw -- /bin/sh -c "ls -la"
dist/eusocia cluster ingress routes --json
dist/eusocia cluster ingress set /api 127.0.0.1:9000 --json
dist/eusocia cluster ingress serve --listen 127.0.0.1:8443 --upstream 127.0.0.1:6443
dist/eusocia cluster ca status --dir . --json
dist/eusocia cluster ca cert --dir .
dist/eusocia cluster ca issue --cn worker-1 --client --out-dir ./worker-pki --dir . --json
dist/eusocia cluster ca join-token --node-hint worker-2 --dir .
dist/eusocia cluster ca revoke --sha256 <hex> --cn worker-1 --reason rotated --dir .
dist/eusocia cluster ca crl --dir .
dist/eusocia cluster ca rotate --revoke-old --dir .
dist/eusocia cluster join --server 127.0.0.1:7895 --node-id worker-2 --join-token <tok> --dir ./worker-2
dist/eusocia cluster fed peer --id west --endpoint 127.0.0.1:7896 --ca-file ./west/.k8d/pki/ca.pem --region us-west --tier gpu --cost-micros 500 --dir .
dist/eusocia cluster fed peers --dir .
dist/eusocia cluster fed status --dir .
dist/eusocia cluster fed probe --dir .
dist/eusocia cluster fed dispatch job.json --region us-west --tier gpu --max-cost-micros 1000 --spillover --dir .
dist/eusocia cluster fed pull-artifact --peer west --key out.txt --run-id <run-id> --dir .
dist/eusocia cluster fed remove --id west --dir .
dist/eusocia cluster fn deploy --name echo-fn -- /bin/echo hi
dist/eusocia cluster fn list
dist/eusocia cluster fn invoke echo-fn --data '{"ok":true}'
dist/eusocia cluster fn traffic echo-fn --split r1=80,r2=20
dist/eusocia cluster fn stats echo-fn
dist/eusocia cluster fn rm echo-fn
dist/eusocia cluster vol create data
dist/eusocia cluster vol put data hello.txt "hello"
dist/eusocia cluster vol get data hello.txt
dist/eusocia cluster vol snapshot data s1
dist/eusocia cluster vol clone data s1 data-copy
dist/eusocia cluster vol list
dist/eusocia cluster svc-mesh register --name api --kind http --target 127.0.0.1:9000 --require-mtls
dist/eusocia cluster svc-mesh list
dist/eusocia cluster svc-mesh rm api
dist/eusocia cluster gpu
dist/eusocia cluster mesh keygen --dir . --json
dist/eusocia cluster mesh status --json
dist/eusocia cluster mesh listen --addr 127.0.0.1:8444 --peer-pub ./peer.pub
dist/eusocia cluster mesh ping --peer 127.0.0.1:8444 --peer-pub ./peer.pub --msg hello --json
dist/eusocia cluster gc --dry-run
```

`init` creates [pipeline.eus](examples/pipeline.eus) in the current directory and refuses to overwrite a file. The example runs `echo` from your path. On Windows, use a shell environment with an `echo` executable or change `argv` to a command on your path.

```eus
param limit: duration = 1m30s

exec "hello" {
  argv = ["echo", "Hello, Eusocia!"]
  timeout = limit
}
```

The recipe has one step, `hello`. The **plan** from `explain` shows when it can start without executing the command. A **run** executes the plan and gets its own ID. Look for the text that `echo` printed in the JSON **receipt**, the result of this run.

Try `eusocia explain --param limit=2m0.5s pipeline.eus`. The compiler resolves overrides using the declared units, so a string like `"1h"` stays a string. Durations accept compound and fractional units, byte sizes accept `Mi` and `MB`, and money uses exact millionths of a US dollar. Try the [Go build](examples/release.eus), [retry](examples/retry.eus), and [approval](examples/approval.eus) examples in a trusted Go module.

### Skip a step when a command returns nothing

`std.has_output` accepts a quoted string or a reference. It returns false for the empty string and the exact text `"null"`. Whitespace counts as output. Eusocia compiles the predicate to ordinary comparisons, so it adds no command or model call.

```eus
exec "pick" {
  argv = ["printf", "ready"]
}
exec "report" {
  when = std.has_output(pick.stdout)
  argv = ["echo", "A result is available"]
}
```

### Group and batch data

The [partitions example](examples/partitions.eus) reads a CSV with `region` and `order_id` columns. `manifest(source, required = ["region", "order_id"])` checks those required columns. `group_by(..., "region")` makes one group per region, preserving the order in which regions first appear. Each group provides its `key`, `rows`, and `count`. `batches(market.rows, 2)` splits each region's rows into batches of two, with the final batch allowed to be smaller. Each batch provides its zero-based `index` and its row `count`.

```eus
param source: string = "examples/orders.csv"

pipeline "orders" {
  for_each market in group_by(manifest(source, required = ["region", "order_id"]), "region") {
    for_each batch in batches(market.rows, 2) {
      exec "report" {
        argv = ["printf", "%s batch %s: %s orders\n", market.key, batch.index, batch.count]
      }
    }
  }
}
```

Run `./dist/eusocia run examples/partitions.eus` from the repository root.

`after [prepare, validate]` is equivalent to `after prepare, validate`.

```eus
exec "prepare" { argv = ["echo", "ready"] }
exec "validate" { argv = ["echo", "valid"] }
exec "report" {
  after [prepare, validate]
  argv = ["echo", "Ready"]
}
```

## Inspect a trusted run in your browser

Open the full workspace Control Center (`eusocia ui`) to discover workflows, compose/check new `.eus` pipelines, monitor fleet rollups and run timelines, or launch one workflow directly:

```sh
eusocia ui
eusocia ui examples/console.eus
```

Open the private loopback URL printed in your terminal. Select **Run workflow**. Two checks run together, then **Approve** or **Reject** records a decision. **Resume** applies the decision. On rejection, the checksum stays blocked. A failed prerequisite also blocks dependent steps until a successful retry. The example needs the Unix commands `test`, `wc` and `cksum`.

- The console pins the selected file. It runs commands in the current directory with your operating system permissions. Review the workflow and its dependencies first. Reopen the console after editing the file.
- **Drain** prevents new starts. **Enable** accepts them again. For a named pause, **Send signal** records the expected signal without a payload. **Cancel run** applies to work started by this console.
- The console reads the latest 40 matching runs from `.eusocia/runs`. Expand a step to see its source line, wave, retry limit and available timing data. **Download report** saves the same JSON that the `get_run` tool returns. Step time sums individual step durations, including parallel work.
- Commands, paths, environment values, secret names and values, messages, and step outputs are excluded from the console data. Use `dist/eusocia ui --redact-labels examples/console.eus` to replace workflow and step names before display or export. Run IDs, environment IDs, source and plan digests, step kinds and timings remain visible. Protect the raw local journal and history separately. Local runs read `secret()` values [from the environment](docs/language.md#secrets). The local console has no credential input or reveal action.

### Use WebMCP or a headless client

Anyone with the session URL can run the selected workflow and decide its approvals. Keep it private. The URL expires when the process stops. Use one operator process per workspace.

Open **WebMCP** to inspect the session's `webmcp.json` manifest. Supporting browsers can register the tools directly. A client can also send JSON-RPC to `mcp` relative to the same session URL with `Content-Type: application/json`.

The manifest includes argument examples, required result fields and write
preconditions for your role. Replace placeholders with fields from a live
read. Keep the manifest private because its endpoint includes the session path.

```json
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"inspect_workflow","arguments":{"environment":"local"}}}
```

| Tools | Inputs |
| --- | --- |
| `list_environments` | Empty object |
| `inspect_workflow` | `environment` |
| `inspect_step` | `environment`, `node` |
| `get_run` | `environment`, `run_id` |
| `start`, `drain`, `enable` | `environment`, `plan` |
| `approve`, `reject`, `resume`, `signal`, `cancel` | `environment`, `plan`, `run_id`, `revision`, `node` |

Use the current plan and run fields verbatim, including an empty `node` when the run has no waiting step. Refresh after each mutation. A stale decision fails. The application never accepts commands, paths, or secret values as tool arguments.

## Schedule a local recipe on Linux

Build this checkout and use a systemd user timer to start a fresh run every hour.

```sh
kuda run build.kd -- build
dist/eusocia cron install --name hourly-check --calendar hourly --now pipeline.eus
dist/eusocia cron status hourly-check
dist/eusocia cron pause hourly-check
dist/eusocia cron resume hourly-check
dist/eusocia cron remove hourly-check
```

Use `--every 30m` for an interval measured from the end of the last run, or `--calendar 'Mon..Fri 09:00'` for a local calendar schedule. The optional `--now` starts the first run immediately. Use `cron run NAME` to start one on demand. The timer skips overlaps. Pausing the timer lets an active run finish.

Jobs run with your user permissions in the installation directory, using the installed CLI path and the recipe on disk. Each launch uses `run --no-cache`. Keep the checkout and executable in place. The terminal's credentials are not copied into the unit. See [how Eusocia schedules its own maintenance](maintenance/README.md) for a working example.

## Editor integration

The parser grammar lives in [grammar/eusocia.grammar](grammar/eusocia.grammar) (with generated [EBNF](grammar/eusocia.ebnf) and highlight queries in `grammar/highlights.scm`). The compiled `GTSV3RAW` parse tables are embedded directly in [syntax/grammar_tables.kd](syntax/grammar_tables.kd) and decoded by `syntax/gtsv3.kd` with zero CGO and zero external scanner.

### Native Kuda parser

Run `kuda run build.kd -- build` to build `dist/eusocia`, `dist/prbot`, and `dist/kuda-eval` with zero Go, zero Python, and zero shell scripts.

```sh
dist/eusocia parse --format json examples/pipeline.eus
```

Use `--format sexpr` for a syntax tree or `--format units` for exact unit values. Parsing does not execute the recipe.

## Stop, crash and resume

A run survives its engine. If you press Ctrl-C, restart the service, or lose the process to `kill -9` or a power cut, continue the run where it was:

```sh
eusocia runs                 # find the run
eusocia status <run-id>      # see what it waits for and what was cut off
eusocia resume <run-id>
```

Finished steps are not run again, including each item of a `for_each` and each round of a `loop`. A step that was cut off runs again by default. Use [`on_interrupt`](docs/language.md#interrupted-steps) when that is not safe. `eusocia stop <run-id>` ends a run for good.

Resume as the same user with the original secrets. Linux and macOS check
for surviving workers before retrying an interrupted step. On macOS, keep
`~/Library/Caches/eusocia/workers` intact until the run ends. A retry
can repeat an external write, so pass `EUSOCIA_IDEMPOTENCY_KEY` to services
that accept one.

Only one engine can work on a run at a time. A second `resume` is refused while the first is active.

Use `eusocia status --follow <run-id>` to watch the run from a second
terminal. Ctrl-C stops the watcher and leaves the run alone. Add
`--format json` for one compact JSON summary per observed change. Use
`status --events` separately when you need the full event history.

Inside Rex, `run`, `resume` and the watcher send OSC 7501 status to terminal
stderr when `REX_BLOCK` is set. The watcher reports pending approvals as
permission requests. It omits commands, reasons and signal payloads.
`status --format osc` explicitly writes the terminal protocol to stdout.

Run `eusocia guide recovery` or `eusocia guide adapters` for instructions
and examples bundled with your installed version.

## Five Invariants

1. **One grammar (`GLR=0`)** — Installing providers or language runtimes never alters the syntax.
2. **One execution algebra** — Pipes (`|>`), fan-out/join (`|> [...] |> join`), `after`, `stage`, `parallel`, `group`, `matrix`, bounded dynamic `scatter`, speculative `race`, bounded `loop ... until`, `verify`/`gate`, and `approve`/`pause`/[subscribe](docs/language.md#subscribe-to-another-run) compile to one typed `eusocia.IR`.
3. **Typed boundaries** — Explicit `Artifact<T>`, `Evidence<T>`, `Secret<T>`, `Env<T>`, durations (`ns`..`d`), byte sizes (`Ki`..`TB`), exact decimal `Money<USD>`, raw `` `...` `` shell commands, and shell-free `argv = [...]`.
4. **Pure compilation** — `parse`, `check`, `fmt`, `explain`, and `emit` never execute user code or adapters.
5. **Honest portability** — Unsupported capabilities fail statically (`EUS4201`) instead of silently degrading semantics.

## Native Run Telemetry & Config Sunsetting

Completed runs record a run number, environment fingerprint, total duration, and per-step timings and costs in `.eusocia/history/`. Compaction replaces older details with statistical summaries by plan and environment. Use `eusocia sunset` to retire a configuration and retain its history.

## CLI

```sh
eusocia parse pipeline.eus
eusocia check pipeline.eus
eusocia fmt -w pipeline.eus
eusocia explain pipeline.eus
eusocia emit --target eusocia-ir-json pipeline.eus
eusocia run --format json pipeline.eus
eusocia backfill --param date --range 2025-01..2025-12 --step 1 pipeline.eus
eusocia recover --resume
eusocia serve --ui pipeline.eus
eusocia run --remote-cache https://cache.example --remote-cache-readonly pipeline.eus
eusocia cache serve --read-only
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

