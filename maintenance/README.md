# Run unattended maintenance on Eusocia

> **Legacy note**: This document describes the pre-pure-Kuda Go-era `Reeve`/`Tiller`/`Buckley` maintenance controller. The `.go` files referenced below were removed when Eusocia moved to pure Kuda (`0.21.0`), and the legacy `maintenance/run` POSIX shell wrapper (invoking `go build`) has also been removed. For current pure-Kuda builds and tests, use `kuda run build.kd -- build|test|e2e|all`.

From the root of a trusted Eusocia checkout, run one pass.

```sh
local-heavy ./maintenance/run
```

On Linux hosts without the `local-heavy` resource wrapper, use `./maintenance/run` for a manual pass. It builds this checkout and its siblings `../reeve`, `../tiller` and `../buckley` into `dist/`. It leaves installed tools untouched. Scheduled jobs use Buckley’s provider configuration; set the default provider to `openai` and keep the key in your private `~/.buckley/config.env`. The timer does not inherit your terminal’s credentials.

## Run continuously on Linux

On the build host, install the existing hourly job below first if you need its environment and rollback timer. From `~/work/eusocia`, build the controller and switch to the [user service](eusocia-watch.service).

```sh
local-heavy ./maintenance/run --build-only
./maintenance/watch-install
systemctl --user status eusocia-watch.service
journalctl --user -u eusocia-watch.service -n 30
```

The installer disables the hourly timer. The watcher runs one initial pass, then waits for source changes, Git ref changes, a manual request, another local run finishing, or the next cooldown or quota deadline. It groups bursts of edits for three seconds, up to thirty seconds. Arbiter still controls eligibility.

Each wake starts [reeve-pass.eus](reeve-pass.eus), paused at `arm`. The watcher starts [reeve-sync.eus](reeve-sync.eus) with that exact producer run ID. It checks the durable subscription before signaling `start_pass`. Only success at `root.scheduled_maintenance.pass` releases the subscriber. The pass runs the existing [Reeve and Tiller loop](improve.eus). A clean no-op pass still permits Buckley’s own sync checks. The watcher ignores both recipes, `tick` and `improve` when looking for external completions.

The Linux watcher uses the default local journal in this trusted checkout. It keeps one scheduled pair outstanding through sync. Later wake requests coalesce until the pair finishes. The cursor records the run IDs, recipe hashes and dispatch phase. A restart before dispatch can continue the same pair. After dispatch starts, recovery checks the recorded outcomes without repeating the pass. Inspect `eusocia status RUN_ID` for both runs and the service log if recovery reports an error.

Use `./dist/maintain wake` to request a pass. Repeated requests before a pass coalesce. The service monitors the trusted checkout on `main`. It saves its last workspace fingerprint, completed run IDs and deadline in `.eusocia/maintenance/watch/cursor.json`. On restart it compares the current workspace and run journals against that cursor. If a pass was interrupted after recording intent, inspect its evidence before issuing another wake. The watcher avoids blindly repeating a possibly charged dispatch.

### Connect a hook

In the trusted checkout, create `.eusocia/maintenance/watch/hooks.json` with mode `0600`. Add a source name and route for each sender. For example, this configuration lets CI request a normal pass and sends feedback and GitHub activity to the planner.

```json
{
  "sources": {"ci": "wake", "feedback": "astra", "github": "astra"},
  "github": true
}
```

From the checkout root, have a local tool or authenticated webhook receiver pipe a summary into the CLI. Verify the sender in the receiver. Keep credentials and private data out of summaries.

```sh
printf '%s' "CI passed for $GIT_COMMIT" | ./dist/maintain hook ci "$GIT_COMMIT"
printf '%s' "Resume loses the selected environment after a restart" |
  ./dist/maintain hook feedback ticket-42-v1
```

Source and event IDs accept 1–192 ASCII letters, digits, dots, underscores, colons or hyphens. The first submission for each source and ID wins across restarts. Use a new ID for each revision. The CLI accepts up to 4096 bytes of UTF-8 on stdin. The local configuration determines how the watcher handles the event.

- `wake` coalesces requests into the normal Reeve/Tiller cycle. The payload stays local.
- `astra` passes the summary as evidence to two Luna scouts and, if their findings pass Arbiter, to Astra via Buckley. This sends the summary to OpenAI. Triage shares the design budget and requires five available slots. It stops after a recommendation or decline, without dispatching implementers or posting to GitHub. A budget hold defers triage until the next UTC day.

The watcher reads pending events from `.eusocia/maintenance/watch/hooks/` on startup and when notified. The event’s `evidence` field points to a private directory containing `evidence.json` and the planner result (`planner.json` or `declined.json`). Inspect `uncertain` events before resubmitting with a new ID. A reservation may already have incurred a charge.

Set `github` to `true` and approve the `github` source to enable the built-in reader. It calls `gh api` against the issues endpoint for `odvcencio/eusocia` at most once every five minutes, including retries and pagination. It starts at activation and submits the latest title, state and bounded description for each updated issue or pull request. Changes can coalesce. It does not fetch comment text, check out PR code, or guarantee a separate event for each push. See `.eusocia/maintenance/watch/github.json` for the last successful read and next permitted request.

### Subscribe to a run or step

Use [subscribe](../docs/language.md#subscribe-to-another-run) in a local recipe to create a durable subscription when it reaches the wait. No registration command is needed. The watcher resumes the target after the exact source step succeeds or, if no node is specified, after the run succeeds. The executor checks the journal again before continuing.

### Resume a paused run when another succeeds

Run both recipes from the same trusted checkout with the default local runs directory. In the target recipe, wait for a named signal.

```eusocia
pipeline "consumer" {
  pause "wait_for_build" {
    signal = "built"
  }
  exec "report" {
    after wait_for_build
    argv = ["printf", "%s", wait_for_build.payload]
  }
}
```

With the target waiting, use both run IDs to register one delivery.

```sh
./dist/maintain subscribe SOURCE_RUN_ID TARGET_RUN_ID built
```

To wait for one successful node instead, use its full ID.

```sh
./dist/maintain subscribe --node root.build.prepare SOURCE_RUN_ID TARGET_RUN_ID built
```

The source can already have finished. The watcher checks the requested completion in the source journal. On success it sends the source run ID as the signal payload and resumes the target through the local CLI. It checks the waiting node, plan, bindings and recipe digest. Resume runs under the service account, so only subscribe trusted local recipes. Avoid simultaneous manual changes to a subscribed pause.

Each pending subscription lives in `.eusocia/maintenance/watch/links/`. A successful delivery ends in `.done`. Inspect `.failed` and the service logs on errors. An existing matching signal can be reused on restart. External side effects still need their own idempotency checks. The host and user manager must be running to process events.

Stop and start with `systemctl --user stop eusocia-watch.service` and `systemctl --user start eusocia-watch.service`. Restart the service after rebuilding its binary. To return to hourly operation, run both commands.

```sh
systemctl --user disable --now eusocia-watch.service
systemctl --user enable --now eusocia-improve.timer
```

## Run every hour

Build the tools and install a user timer. Use the same checkout for all commands. Run the build command again after changing the tools.

```sh
local-heavy ./maintenance/run --build-only
cli=./dist/maintenance-bin/eusocia
"$cli" cron install --name improve --calendar hourly --now maintenance/tick.eus
"$cli" cron status improve
```

Look for `ActiveState=active` on the timer and `Result=success` after a pass. The service runs once per tick. Between ticks, `SubState=dead` means the last process has exited. `NextElapseUSecRealtime` gives the next calendar time.

- `"$cli" cron pause improve` stops future launches. An active pass can finish.
- `"$cli" cron resume improve` enables the timer again.
- `"$cli" cron run improve` requests an immediate pass.
- `"$cli" cron remove improve` removes the timer and service. It preserves run data.

The [timer recipe](tick.eus) uses `local-heavy` to wait for host capacity and limits work to the `main` branch. A Linux file lock keeps the controller from starting overlapping passes. A timer needs a running systemd user manager. While the host sleeps or WSL is shut down, the system does no work. A missed calendar event can trigger a catch-up pass when the manager returns.

The scheduled tick also invokes `./dist/maintain sync-buckley`. This sync is skipped unless both the Eusocia and `../buckley` checkouts are on their local `main` branches and Buckley’s `go.mod` and `go.sum` are clean or exactly match the previous sync receipt. Staged edits always block an update. It considers only newer stable Eusocia tags merged into the current Eusocia `HEAD`. It verifies the candidate through Go module download and Buckley bridge tests before updating those module files. It never commits or pushes, and does not modify unrelated workspace files.

Buckley dispatch data is stored separately in `.eusocia/dispatch-db`. Maintenance journals and receipts are stored under `.eusocia/maintenance/`. Keep `.eusocia/` private.

## How Arbiter decides when to spend a request

The [recipe](improve.eus) records observations in `observed.json`. Its `arbiter_admit` step runs [architect.arb](architect.arb) locally and writes eligible signals to `scan.json` for Reeve. The controller embeds the policy at build time. Rebuild after changing it. Eusocia schedules each pass. The policy's poll interval does not start another timer.

| Event | Arbiter decision |
| --- | --- |
| Candidate discovered | Hold it during cooldown, for repeated evidence or insufficient quota. Otherwise start recon or repair. |
| Luna scouts finish | Wake Astra only with at least one matching quote and room for planning and implementation. |
| Astra finishes | Authorize the two Luna workers only if the directive passes validation and both requests fit. |
| Workers finish | Send a passing proposal to the independent final checks. Allow one retry for an ordinary repair with feedback and enough quota. |

Inspect `policy-*.json` in the pass directory for each event's reference, facts, rule, action and policy digest. The legacy Go adapter (`policy/arbiter.go`, removed in the pure-Kuda rewrite) evaluates one snapshot per call. It expects one decision per event and stops on missing or ambiguous results. Tiller still controls dispatch. The controller locks the usage ledger before reserving requests. Only the final local proof checks can publish changes.

Run `go test ./policy ./maintenance` to exercise policy transitions and reservations without contacting a model.

## How Reeve chooses a change

The [improvement recipe](improve.eus) runs `go test` with statement coverage across the Go module. Reeve ranks eligible failures first, then runtime behavior, language diagnostics, recurring design problems and measurable performance costs. Coverage-only work is opt-in. It weighs both the number and the fraction of uncovered statements. It deduplicates candidate signals. Each pass can publish one local change, which may span several files.

- **Failing tests.** Eligible standalone-function failures can trigger a proposed function replacement. The controller checks the signature, preserves surrounding code and checks the replacement in an overlay. The scheduler’s graph assignment function has a separate typed check.
- **Behavior probes.** When the ordinary suite is green, the controller runs `go test -tags=reeve -run ^TestReeve ./...`. The legacy retry (`target/local/reeve_test.go`), parser (`internal/parser/reeve_test.go`), and compiler (`internal/compiler/reeve_test.go`) probes check overflow, precise diagnostics and allocations. A worker proposes a function replacement. The selected probe must fail before dispatch and pass against the proposed code before normal checks can accept it.
- **Automatic allocation checks.** The controller finds eligible helpers in `internal/`, `execution/` and `target/local/` that take one or two strings and return a scalar. It samples them with `testing.AllocsPerRun` in Go overlays. A proposal must reduce the measured total across the corpus and reproduce the original digest of all sampled outputs, including Unicode and invalid bytes. This checks sampled inputs only; it does not prove equivalence or measure wall-clock speed.
- **New features.** Reeve can propose a standard string predicate when three or more public recipe guards compare stdout to the same known marker. Workers choose the name and a small set of related values. The controller validates the data and generates a registry entry. The compiler expands it into ordinary comparisons; no new grammar or target syntax is required.
- **Architecture.** When compiler or runtime blocks repeat initialization and loops, workers can propose a shared helper interface. The controller moves existing code, checks that the source shrinks and runs the verification suite. The scanned blocks may be inside methods. In modified files the matching block must also exist in `HEAD`.
- **Coverage gaps.** Set `EUSOCIA_MAINTENANCE_COVERAGE=1` to allow these proposals. For an uncovered function, two workers suggest input and expected output values as JSON. The controller constructs ordinary Go table tests. A candidate must pass and exercise additional statements inside the selected function. Higher coverage wins; the smaller formatted file breaks ties.
- **No eligible change.** If no ordinary work is eligible, the pass can explore a pair of capability labels found in valid public bundled examples, provided that pair has not been used together before. Each pair is explored at most once, with a three-hour cooldown between explorations across pairs. The pair must have a proven example containing both features. The controller compiles and formats the proposed recipe twice, checks its semantic hash and requires an explicit dependency from every approval to an executable step in the same region. It saves the result as a new JSON regression fixture in `testdata/workloads/`. The controller never executes these recipes. When all combinations are covered or attempted, it waits for new evidence.

The scan covers every package. Ordinary repairs target small, standalone functions with supported scalar inputs and outputs and limited operations. The controller excludes generated code, methods and its own maintenance package. For ordinary repairs it skips modified files except when a behavioral probe targets a function whose entire declaration still matches `HEAD`. It checks the file digest again before writing. It never overwrites an existing test file. Coverage can show that an edge case ran, but cannot prove that the expected behavior is correct.

### Let the workers choose a problem

When the ordinary suite passes, Reeve ranks the grammar and each eligible Go package independently. Each pass selects one area. A package needs potential moves with a combined estimated reduction of at least two cross-file calls. The controller rejects proposals outside the selected area. Workers see the same inventory and can return a proposal or abstain. The controller validates the evidence independently. An inventory gets one batch within the design allowance. The ledger records accepted changes so they cannot trigger another batch on their own.

### Design sequence

For design work, dispatch the two Luna recon scouts, maple and pine, to gather exact quotes and observations from the scoped brief. If at least one quote matches the brief, dispatch oak, the `openai/gpt-6.3-astra` designer, to provide the problem, change, and proof. Then dispatch the two Luna workers, birch and cedar, to implement immediately.

Each scout, designer, and worker gets one request. Do not use tools or retries. Do not substitute another model. Non-design repairs bypass recon and the planner.

Before starting, ensure at least five request slots remain in both daily quotas: 24 design requests and 96 total requests per UTC day. Each stage reserves its requests before dispatch, including failed attempts. A sequence uses two requests if recon finds no grounded findings, three if Astra abstains, and five if the full sequence runs.

For standard short context, an older Buckley project can configure estimated OpenAI pricing in `.buckley/config.yaml`:

```yaml
providers:
  openai:
    pricing:
      gpt-6.3-astra:
        input_per_million: 8
        output_per_million: 40
        cache_read_per_million: 0.40
        cache_write_per_million: 10
```

Pricing reference: https://developers.openai.com/api/docs/pricing

- **Language changes** can replace or add up to eight grammar rules. Two recipes with different step counts or kinds must fail to parse before the change and produce the same semantic IR hashes as their working equivalents afterward. Formatting must be stable. Existing compilable example and maintenance recipes must retain their plans. The controller regenerates the compiled parser, EBNF and syntax together, then checks the actual embedded bytes, grammar conflicts and highlighting.
- **Code organization** can move up to 24 existing functions or methods between clean, tracked files in the same package. The controller reuses the original bodies and adjusts imports. The new layout must eliminate at least two distinct direct caller-to-function edges that cross file boundaries without growing the largest affected file. This count omits indirect and method calls. It measures locality, not runtime speed.

Use `./dist/maintain inventory` to inspect the separate briefs for each area. To try a proposal locally, save a JSON object matching that brief outside the checkout and run this command from the root.

```sh
local-heavy ./dist/maintain preview /path/to/proposal.json
```

Preview runs the proof, tests, vet and race checks in overlays. It never dispatches a worker or installs the result. Inspect the printed directory for the overlay, proof and check logs. During a scheduled pass, the selected result must reproduce the same file digests and measurements before publication. The controller saves the old bytes in `originals.json` and rolls back earlier writes if a subsequent file fails. A process interruption can leave a partial update. Inspect the receipt before distributing a build.

### Add a behavior probe

Use a Go test with the `reeve` build tag in the target package. Name it `TestReeveRuntime_functionName`, `TestReeveLanguage_functionName` or `TestReevePerformance_functionName`. Use a deterministic assertion and prefix the diagnostic with `reeve: `. Include the expected behavior and measured result. Send only public examples in this diagnostic; it goes to the model with the target function. Keep the probe independent of the implementation. An unmarked failure stops the pass.

## Limits and evidence

For ordinary failures, Tiller dispatches two tool-free Luna execute roles. Each role has one request per round. A second round can use the first round’s failures for repairs.

Design work has a separate limit of 24 requests per UTC day. The overall allowance is up to 96 requests per UTC day, including failed dispatches. Once the overall allowance runs out, the controller skips scans and dispatches until the next UTC day. Token usage and cost per request can vary. Design evidence and optional coverage or allocation candidates are remembered across daily resets. The same comparison, duplicate block or unchanged function cannot keep triggering paid attempts. Allocation work needs at least 64 allocations on the sampled corpus. Repairs have a 24-hour cooldown between passes. Set `paused = true` in Reeve to block selection across projects.

Worker briefs use selected code and relevant check feedback. The local controller runs package checks, then tests the entire module in a Go overlay, runs vet and the race suite, and checks for concurrent edits before publishing. The process runs with your local permissions. Use a trusted checkout. It never stages, commits, pushes or deploys changes.

Inspect `.eusocia/maintenance/pass-*/scan.json` for the inventory, `decision.json` for the selection and policy digest, and `accepted.json` for the chosen worker, file and checksum. Candidate directories contain check logs. Journals can contain code and model responses. Use `journalctl --user -u eusocia-improve.service` to diagnose scheduler errors.
