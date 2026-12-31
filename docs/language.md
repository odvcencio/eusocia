# Eusocia language

Eusocia source files use the `.eus` extension. A recipe describes named work, its inputs, and the results each step needs. Eusocia checks a recipe and compiles it to a typed execution graph. The scheduler can run independent work together, and run history records what completed.

This specification describes the core Eusocia language (v0.9.0 syntax, current runtime **v0.11.0** on Kuda `0.21.0`). The [source grammar](../grammar/eusocia.grammar) defines the parser. The [generated EBNF](../grammar/eusocia.ebnf) lists its productions in source order. Bracketed dependencies, `std.has_output`, `batches`, and `group_by` were added in v0.9.0.

## A small recipe

```eus
param message: string = "Hello, Eusocia!"

exec "hello" {
  argv = ["echo", message]
}
```

A `param` declares an input and may provide a default. The named `exec` step sets its command arguments with `argv`. Check a recipe without running it with `eusocia check pipeline.eus`, inspect its plan with `eusocia explain pipeline.eus`, and execute it with `eusocia run pipeline.eus`.

## Lexical rules

Whitespace separates tokens. Newlines are not statement terminators, and the grammar does not define semicolon-terminated statements. Comments start with `#` or `//` and continue to the end of the line.

Identifiers start with an ASCII letter or underscore. Later characters may also include digits and hyphens. Qualified names join identifiers with dots, as in `std.has_output`.

Double-quoted strings support backslash escapes. Triple double quotes delimit multiline strings. A leading `r` makes a triple-quoted string raw. Single-quoted strings and backtick-delimited raw commands are also available.

In a string, Eusocia replaces `${name}` with the value of a parameter, a `let`, a template argument or a list item, and `${step.stdout}` with the output of a step. It leaves other `${...}` text as it is. This also applies to shell scripts in strings: inside `for_each f in [...]`, Eusocia fills in `${f}` before the shell sees it. Write `$f` for a shell variable of the same name.

A `let` value or a template argument is worked out where you write it. The names in it keep that meaning in the place that uses the value. If a step there has the name of a step in the value, the compiler asks you to rename one of them.

The body of a function, a template or a `defaults` block works the other way round: its names take their meaning where it is used. A template argument or a list item there hides a workflow parameter of the same name.

Eusocia recognizes these literal forms.

- `true`, `false`, and `null`
- Integers with an optional minus sign and no leading zeroes except for `0`
- Decimal numbers with an optional minus sign and digits on both sides of the decimal point, optionally followed by an exponent
- Durations made from one or more numeric units, using `ns`, `us`, `µs`, `μs`, `ms`, `s`, `m`, `h`, or `d`
- Byte sizes using an integer and one of `Ki`, `Mi`, `Gi`, `Ti`, `KB`, `MB`, `GB`, or `TB`
- Dollar-prefixed money amounts such as `$12.50`
- The string and raw-command forms described above

Durations can combine units and can use fractional amounts. Byte sizes use the units as written, so both binary-style units such as `Mi` and decimal-style units such as `MB` are available. Money is represented exactly in millionths of a US dollar, not as a floating-point value.

Lists use square brackets and records use braces. Record entries use `=` between each key and value. A record key may be an identifier or a string.

```eus
let names = ["Ada", "Grace"]
let settings = {region = "west", retries = 3}
```

## Declarations and blocks

A recipe is a sequence of items. Items may appear at the top level or inside a block. The grammar defines these declarations and statements:

- `use source` optionally followed by `as alias` names a qualified source.
- `target name` declares a target using an identifier or string.
- `param name: Type` declares a typed input and may give it a default value.
- `let name = value` binds a value. A type annotation is optional.
- `defaults` optionally takes a kind and a block body.
- `template name(...) { ... }` defines a named template with typed parameters.
- `fn name(...) -> Type = value` defines a named function with typed parameters and a return type.
- `pipeline "orders" { ... }` groups work in a named pipeline. It uses the same invocation syntax as other kinds.
- `for item in source { ... }` and `for_each item in source { ... }` introduce an item for the block.
- Named invocations and assignments describe work or set attributes, as in `exec "hello" { ... }` and `timeout = limit`.

Type expressions use qualified names and may have type arguments, such as `Artifact<string>` or `list<string>`. Parameters and template parameters require a type. A `let` type annotation is optional.

A `for` or `for_each` item is available in its body, as shown by the nested `market` and `batch` bindings in the [partitions example](../examples/partitions.eus). Blocks group declarations and work. The compiler checks name and type usage. Duplicate declarations, visibility rules beyond bindings used within their blocks, and any additional restrictions are determined by the compiler rather than by the grammar alone.

An invocation may have a qualified name, an optional string label, optional parenthesized arguments, and an optional block body. Arguments may be positional or named. For example, `manifest(source, required = ["region", "order_id"])` is an invocation with named arguments.

## EBNF notation

Start at `source`. Quoted strings match literal tokens. A comma means sequence, `|` separates alternatives, and parentheses group expressions. Square brackets mark an optional part and braces mark zero or more repetitions. A quoted bracket or comma matches the character itself. Lexical rules carry a `[lexical]` marker and `/.../` denotes a regular expression. The parser grammar also records fields and associativity.

```ebnf
after_clause = "after", (identifier, { ",", identifier } | "[", identifier, { ",", identifier }, "]");
```

Both `after prepare, validate` and `after [prepare, validate]` describe the same dependencies. Each list needs at least one identifier. Neither form accepts a trailing comma.

## Expressions and precedence

Value expressions support `||`, `&&`, `==`, `!=`, `<`, `<=`, `>`, `>=`, and unary `!`. Binary operators associate to the left. The list starts with the lowest precedence.

1. `||`
2. `&&`
3. `==` and `!=`
4. `<`, `<=`, `>`, and `>=`
5. Unary `!`
6. Primary expressions, including literals, lists, records, parenthesized expressions, and calls or references

Parentheses make grouping explicit. The grammar does not define arithmetic operators.

A pipe expression begins with an invocation or loop and connects subsequent invocations with `|>`. A pipe stage can fan out to several branches using a bracketed list. For example, `source |> transform |> [check_a, check_b] |> join` is a pipe expression. The fan-out form is a pipe construct, distinct from a list used as a value or a command's `argv`.

## Steps, dependencies, and graph constructs

Give work a name with a label, for example `exec "compile" { ... }`. Dependencies determine which results a step needs. Eusocia builds an execution graph from the recipe and can schedule work without unmet dependencies together.

Use `after` to state dependencies by name. Brackets are optional. Write the identifiers without quotes or an equals sign.

```eus
exec "prepare" {
  argv = ["echo", "ready"]
}

exec "validate" {
  argv = ["echo", "valid"]
}

exec "report" {
  after [prepare, validate]
  argv = ["echo", "done"]
}
```

Reading a value also creates a dependency: a step that uses `prepare.stdout`, or `"${prepare.stdout}"` in a string, starts after `prepare`. If the step it waits for is in another block, its whole block waits.

A name means the nearest step that carries it:

1. Eusocia looks in the same list item, template or block first, and then further out, one level at a time.
2. On each level, a step that stands there directly comes before steps nested in blocks, lists and templates. Of several nested ones, the first in the file counts.
3. In a list, the step of the last item counts.

If that step is skipped because of a `when`, its value comes from the next one of that name on the same level. So `url.stdout` works after two stages of which only one runs.

A step that has its own name in a string means another step of that name: first one that stands directly in a block around it, then one in another block, but only if that runs before it anyway. If there is none, a step in a `loop` gets its own output from the round before. The same step in another item of a list does not count.

`after` also accepts the variable of a list or the label of a template, and then waits for all their steps.

The compiler refuses `after` with a name that does not exist, and `after` where the order is impossible, such as a step that waits for a later stage or for another part of the same `race`. A value that can never be there in time only gets a warning from `eusocia check`, and is empty.

In a `loop`, a stage can read a value from a later stage. It gets the one from the round before, and nothing in the first round. The exception is a list that has `concurrency` or is read during the run: its items start each round without earlier values from their own steps.

The execution algebra includes pipes and fan-out/join, as well as `stage`, `parallel`, `group`, `matrix`, bounded dynamic `scatter`, speculative `race`, bounded `loop ... until`, `verify` and `gate`, and `approve` and `pause`. These constructs compile into the same typed execution representation. Block-bearing constructs use the language's invocation and block syntax.

A group uses a label followed by a block.

```eus
group "checks" {
  exec "unit" {
    argv = ["echo", "unit checks"]
  }

  exec "lint" {
    argv = ["echo", "lint checks"]
  }
}
```

A loop has a body, a maximum iteration count, and an `until` condition. The condition can use results from the loop body.

```eus
loop "poll"(max = 3) {
  exec "probe" {
    argv = ["echo", "ready"]
  }
} until std.has_output(probe.stdout)
```

`retry` specifies the number of additional attempts and may specify a duration backoff and, after the backoff, a fallback. Local runs, GitHub Actions and Slurm reject `fallback` because they cannot honor it. For example, `retry 2` allows one initial attempt plus two retries, for up to three attempts total.

```eus
exec "fetch" {
  argv = ["echo", "fetch"]
  retry 2 backoff 1s
}
```

`budget` limits spending on a step, a region or the whole pipeline. A step's cost is known when it ends, so a budget never stops a running step. Once the budget is used up, no further step or retry starts, and the run fails with a message that names the budget. Steps that were already running then finish, so parallel steps can take a run over its budget. A loop shares one budget across its rounds, and a resumed run counts what it already spent.

```eus
stage "review" {
  budget = $2.00
  loop "revise"(max = 5) {
    exec "check" {
      argv = ["echo", "ready"]
    }
  } until check.ok
}
```

The compiler checks graph and capability requirements. A capability that is not supported fails statically with `EUS4201` rather than silently changing the recipe's meaning.

## What runs at the same time

A step starts as soon as everything it depends on is done. Steps that do not depend on each other run at the same time.

Blocks such as `stage`, `parallel`, `group`, `matrix` and `loop` are the exception: next to each other, they run one after another in the order you write them. Steps that do not depend on a block run before the first one. Put blocks in a `parallel` block to run them side by side.

The items of a `for`, `for_each` or `scatter` and the combinations of a `matrix` also run at the same time. Each item sees its own results and those of earlier steps, never those of another item. Steps after the loop see the results of its last item.

A list written in the workflow adds its steps straight to the surrounding block, so blocks inside its items run one after another too. Set `concurrency` on the loop to run such items side by side. The loop is then a block of its own and takes its turn among the blocks next to it.

`concurrency` limits how many run at once. It belongs to a `for`, `for_each`, `scatter`, `matrix`, `parallel`, `stage`, `group` or pipeline, not to a single step. Use `concurrency = 1` when items must run in order:

```eus
param source: string = "orders.csv"

pipeline "import" {
  for_each row in manifest(source) {
    concurrency = 1
    exec "load" {
      argv = ["echo", row.id]
    }
  }
}
```

The native local executor can start a group of independent `exec` steps
together on a fresh run. Set `concurrency` from 2 to 32 on the enclosing
graph and set `timeout = 0ms` on each step. This path accepts literal
string argument lists and dependencies. It drains each worker’s output
while its peers run and waits for the group before starting dependents.
Steps with deadlines, dynamic arguments, resource claims, budgets, or
retries use the sequential executor. Resume also uses that executor.

Only local runs apply `concurrency`. The other targets ignore it.

A whole run has a limit too: twice the number of CPUs, but at least 16 steps at once. Change it with `--max-parallel`, for example `eusocia run --max-parallel 4 import.eus`.

A `matrix` runs its body for every combination of its axes. The body reads each axis by name, or as `matrix.<name>`:

```eus
pipeline "test" {
  matrix "platforms" {
    os = ["linux", "macos"]
    version = ["1.25", "1.26"]
    exec "unit" {
      argv = ["echo", os, version]
    }
  }
}
```

`concurrency`, `budget` and the `timeout` of a block are fixed before the run starts, so they take a literal or a parameter, not the result of a step. The `timeout` of a step can use a result. Apart from `concurrency`, a `for` or `for_each` has no settings: give them to its steps, or to a stage around them. The compiler refuses a setting that would have no effect in these places.

## Interrupted steps

The engine records each step before it starts. If the engine dies during a step, it cannot know whether the step took effect. `on_interrupt` says what a resume does then:

| Value | On resume |
|---|---|
| `"rerun"` (default) | Runs the step again |
| `"ask"` | Waits for `eusocia approve`. Approving runs the step again, rejecting fails it. A later resume asks again |
| `"fail"` | Fails the step, on this and every later resume |

```eus
exec "charge" {
  argv = ["echo", "charge the card"]
  on_interrupt = "ask"
}
```

Each step also gets the environment variable `EUSOCIA_IDEMPOTENCY_KEY`, and adapters get `idempotency_key`. The key stays the same when the step is retried or resumed. It differs for every run, item of a `for_each`, round of a `loop`, and retry of an enclosing region. Pass it to services that accept idempotency keys, and rerunning becomes safe.

On Linux and macOS, `resume` checks for workers from the interrupted step before retrying it. A `stop` after an engine crash uses the same check. Processes left behind by completed steps can keep running.

Linux matches the step's origin in the process environment. On macOS, workers inherit a locked file under the current user's `~/Library/Caches/eusocia/workers`. Recovery uses `/usr/sbin/lsof` to find the workers that hold it. Resume as the same user and keep these files while a run is active. If a lock remains held and recovery cannot identify or stop the worker, resume returns an error.

An old process can overlap with a retry if it discarded its origin or closed the inherited file, if the macOS run predates this tracking, or if the platform lacks process recovery. Stopping a worker cannot undo an external write. Use the step's idempotency key or `on_interrupt = "ask"` for work that must not repeat.

## Approvals and signals in loops

Every item and round waits for its own decision. `eusocia status` lists the exact names, such as `root.release.for_row[2].gate`:

```sh
eusocia approve --node 'root.release.for_row[2].gate' <run-id>
```

A signal sent to a `pause` in a loop releases one round. Send it again for the next one.

## Subscribe to another run

Wait for a build step in another local run. Pass the source run ID with `--param source=RUN_ID`. Use the exact node ID from the source journal.

```eusocia
param source: string

pipeline "deploy" {
  subscribe "done" {
    run = source
    node = "root.build.prepare"
  }
  exec "report" {
    after done
    argv = ["printf", "%s", done.run_id]
  }
}
```

Omit `node` to wait for the whole run to succeed. A node can release its subscriber while later steps are still running. A node inside a loop or `for_each` releases its subscriber when the whole run succeeds. Already recorded successes return immediately. The step exposes `ok`, `run_id`, `node_id` (empty for a whole run) and `payload` (the source run ID). Source outputs stay in the source journal. Missing runs, failed or skipped steps, and unknown nodes in a finished run cannot satisfy a subscription.

Run `eusocia resume TARGET_RUN_ID` to check again. Sending a signal cannot satisfy a native subscription. For automatic resume, use the [Linux watcher](../maintenance/README.md#run-continuously-on-linux) and trusted recipe files in the same checkout with its default runs directory. A running watcher can resume these recipes under its user account. Custom journal directories require manual resume. GitHub Actions and Slurm reject subscriptions.

## Typed boundaries

Types express the boundaries between recipe values and execution capabilities. The language includes explicit `Artifact<T>`, `Evidence<T>`, `Secret<T>`, and `Env<T>` boundaries, along with durations, byte sizes, and exact decimal `Money<USD>`. Raw backtick command values and shell-free `argv = [...]` are distinct command forms.

Use `exec` with `argv` to pass arguments without asking a shell to interpret them.

```eus
exec "list" {
  argv = ["echo", "one argument"]
}
```

Use `shell` with a backtick command when the command should be interpreted by a shell.

```eus
shell "shell-command" {
  command = `echo hello`
}
```

The compiler checks types and capabilities at these boundaries. Installing providers or language runtimes does not change the grammar. Unsupported capabilities are errors rather than implicit fallbacks.

## Secrets

`secret("deploy-token")` reads the environment variable `EUSOCIA_SECRET_DEPLOY_TOKEN` in local runs: uppercase, with other characters replaced by `_`.

```eus
exec "publish" {
  env = { TOKEN = secret("deploy-token") }
  argv = ["echo", "publish"]
}
```

Only a step that asks for a secret receives it. Values of four or more characters are replaced with `***` in step outputs before they reach the journal, the run history, the cache or later steps. A step that transforms a secret, for example by encoding it, can still reveal it.

## Standard output predicate

The current checkout adds `std.has_output`. It accepts a quoted string or a reference and returns false for the empty string and the exact text `"null"`. Whitespace counts as output. The predicate compiles to ordinary comparisons and does not add a command or model call.

```eus
exec "pick" {
  argv = ["printf", "ready"]
}

exec "report" {
  when = std.has_output(pick.stdout)
  argv = ["echo", "A result is available"]
}
```

Added in v0.9.0.

## Local collections

The local `batches` and `group_by` functions partition rows already loaded by `manifest`. They operate eagerly on in-memory values. Rows remain row maps and are not serialized as strings.

Each batch or group has a `.rows` list, a `.count` equal to its number of rows, and a zero-based `.index`. Grouping preserves the first-seen order of groups and the row order within each group. Group keys retain their types, so a string key such as `"1"` is distinct from an integer key such as `1`. Batches may be nested inside groups, and the final batch may contain fewer rows than the requested size without padding.

`batches` requires a positive integer size. `group_by` takes one column, which must exist in every row. Its keys must be scalar booleans, integers, decimals, strings, or artifact references.

The following is `examples/partitions.eus` verbatim.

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

The input CSV is

```csv
order_id,region
101,west
102,east
103,west
104,west
```

From the repository root, run `eusocia run --no-cache examples/partitions.eus`. The local executor captures one line per batch. The three steps produce these values in any order. The summary lists step statuses and can show the same node ID for multiple batches.

```text
west batch 0: 2 orders
west batch 1: 1 orders
east batch 0: 1 orders
```

## Compilation and extensibility

Eusocia compiles source against built-in dialects or adapter schemas. Compilation produces IR and does not execute user code or adapters.

Follow these steps to try an out-of-process adapter.

1. Open the [pure-Kuda `kuda_eval.eval` adapter example](../examples/adapters/kuda-eval/README.md). It implements the `eusocia.adapter/v1` NDJSON protocol with `prepare`, `invoke`, `event`, and `result` messages using a zero-alloc pure-Kuda recursive-descent parser.
2. Declare the adapter dialect and kind in Eusocia source. The example schema defines dialect `kuda_eval`, kind `eval`, and a required string attribute named `expr`. The example uses `kuda_eval.eval "calc"` with `expr = "(2 + 3) * 7"`.
3. Check a source file against the adapter schema with `./dist/eusocia check --adapter-schema examples/adapters/kuda-eval/adapter.json /tmp/math.eus`. The schema makes the adapter kind available for checking and compilation. It does not change the Eusocia grammar.
4. Before running an adapter, pin its binary and SHA-256 digest in `eusocia.adapters.lock` using `./dist/eusocia adapters pin --dialect kuda_eval --name kuda-eval --command ./dist/kuda-eval --schema examples/adapters/kuda-eval/adapter.json`, and verify with `./dist/eusocia adapters verify eusocia.adapters.lock`. Verification checks the pinned command digest.

In Kuda, package `compile` provides `compile.CompileSource(file: str, src: []u8, a: &mut syntax.AstSlab, p: &mut ir.Program, reg: &dialect.Registry, opts: CompileOptions, ds: &mut diag.DiagSlab) -> bool` (with no `/proc:exec`, `/net`, `/env`, or `/fs` capabilities). Package `dialect` registers static `adapter.schema.json` manifests via `dialect.LoadManifestBytes(r: &mut Registry, data: []u8) -> bool`, declaring kind attributes, ports, effects, and capabilities without altering the grammar.

### Declared effects, caching and retries

An adapter that publishes a result can declare `"effects": ["external.write", "idempotent"]` on its kind in `adapter.schema.json`. Declare `idempotent` only when repeating the step with the same key is safe. For example, a service can record the adapter's `idempotency_key` and ignore a second request with that key. `dialect.GetKindEffects` reads the same declared effect list during compilation.

The table shows which controls the effects allow. A step still needs an explicit cache or retry setting. `eusocia explain` shows the rules for each step with declared effects in text and in the JSON field `effect_policies`.

| Declared effects | Local cache | Step retry | Enclosing retry |
| --- | --- | --- | --- |
| `pure`, `execute`, or no declaration | Allowed | Allowed | Allowed |
| `clock`, `random`, `filesystem.read`, `network.read`, `external.read` | Bypass | Allowed | Allowed |
| `network`, `network.write`, `filesystem.write`, `external.write`, `write` | Bypass | Requires `idempotent` | Rejected |
| `approve`, `pause`, `subscribe`, or an unknown effect | Bypass | Rejected | Rejected |

The most restrictive rule applies. Adding `pure` never overrides another effect. `idempotent` permits a step retry for a known write and always bypasses the cache. Retrying a region gives its steps new keys, so a service can treat a repeated write as a new request. The compiler warns when effects prevent local caching (`EUS1505`) and rejects unsafe retries (`EUS1506`). [Interruption handling](#interrupted-steps) is separate.

The engine trusts these declarations. It does not inspect shell commands or restrict their access to the network or filesystem. For opaque commands and legacy kinds, enable caching only when the declared inputs cover everything the step reads and reuse can safely skip execution.

The local cache checks an adapter's executable against its pin before reuse. Its key includes the ordered lockfile arguments, the compiled kind schema, evaluated configuration, explicit step environment, platform, inputs, direct dependency outputs and piped data. A fixed user key cannot override those inputs. Steps with secret references, unpinned in-process handlers, and adapters missing a compiled schema digest bypass this cache. Pass secrets through the secret mechanism, never through lockfile arguments.

### Check fixture coverage without running a pipeline

Run `eusocia explain --fixtures fixtures.json demo.eus` to check which steps have a test double described in a fixture file. For example, this file covers a shell step and an adapter that declares `external.write`.

```json
[
  {"node_id":"root.demo.build","effects":["execute"],"status":"ok","outputs":["stdout"]},
  {"node_id":"root.demo.send","effects":["external.write"],"status":"domain_failed"}
]
```

Use the full step IDs shown by `eusocia explain`. Give each selected step one entry, including steps inside loops and conditional branches. List its declared effects in any order, using `[]` when the kind declares none. The status must be `ok`, `domain_failed` or `infra_error`. The optional `outputs` array lists declared output names only. The JSON file can be up to 1 MiB.

The preview checks metadata. It never runs steps, evaluates branches, checks output values or accesses the action cache. With `--format json`, read `fixture_preview.steps` and the count in `fixture_preview.missing`. Missing entries appear with status `missing` and cause exit code 1. Invalid entries also fail. A declared failure status is a test case and counts toward coverage.
