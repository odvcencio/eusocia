# Eusocia language

Eusocia source files use the `.eus` extension. A recipe describes named work, its inputs, and the results each step needs. Eusocia checks a recipe and compiles it to a typed execution graph. The scheduler can run independent work together, and run history records what completed.

This specification describes the current checkout. The [source grammar](../grammar/eusocia.grammar) defines the parser. The [generated EBNF](../grammar/eusocia.ebnf) lists its productions in source order. Bracketed dependencies, `std.has_output`, `batches`, and `group_by` postdate v0.8.0.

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

Double-quoted strings support backslash escapes. Triple double quotes delimit multiline strings. A leading `r` makes a triple-quoted string raw. Single-quoted strings and backtick-delimited raw commands are also available. The parser treats strings as tokens rather than parsing interpolation expressions. At runtime, supported execution paths can interpolate known variables in strings.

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

`retry` specifies the number of additional attempts and may specify a duration backoff and fallback. For example, `retry 2` allows one initial attempt plus two retries, for up to three attempts total.

```eus
exec "fetch" {
  argv = ["echo", "fetch"]
  retry 2 backoff 1s
}
```

The compiler checks graph and capability requirements. A capability that is not supported fails statically with `EUS4201` rather than silently changing the recipe's meaning.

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

Omit `node` to wait for the whole run to succeed. A node can release its subscriber while later steps are still running. Already recorded successes return immediately. The step exposes `ok`, `run_id`, `node_id` (empty for a whole run) and `payload` (the source run ID). Source outputs stay in the source journal. Missing runs, failed or skipped steps, and unknown nodes in a finished run cannot satisfy a subscription.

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

This feature postdates v0.8.0.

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

Eusocia can compile source against built-in dialects, Go-provided dialects, or adapter schemas. Compilation produces IR and does not execute user code or adapters.

Follow these steps to try an out-of-process adapter.

1. Open the [Python `py.eval` adapter example](../examples/adapters/python-eval/README.md). It implements the `eusocia.adapter/v1` NDJSON protocol with `prepare`, `invoke`, `event`, and `result` messages. Its Python 3 standard-library implementation evaluates basic math expressions using an AST allowlist.
2. Declare the adapter dialect and kind in Eusocia source. The example schema defines dialect `py`, kind `eval`, and a required string attribute named `expr`. The example uses `py.eval "calc"` with `expr = "(2 + 3) * 7"`.
3. Check a source file against the adapter schema with `go run ./cmd/eusocia check --adapter-schema examples/adapters/python-eval/adapter.schema.json /tmp/math.eus`. The schema makes the adapter kind available for checking and compilation. It does not change the Eusocia grammar.
4. Before running an adapter, pin its command and SHA-256 digest in `eusocia.adapters.lock`. The example README shows how to make the script executable, calculate its digest with `sha256sum`, and verify the lock with `go run ./cmd/eusocia adapters verify eusocia.adapters.lock`. Verification checks the pinned command digest.

For Go integrations, package `compile` provides `compile.Source(filename string, src []byte, opts Options) (*eusocia.IR, []eusocia.Diagnostic, error)`. `compile.Options` accepts `Dialects []eusocia.Dialect` and `AdapterSchemas []string`, as well as target, parameter, and compilation settings. Adapter schema paths are loaded as manifests and registered as dialects. `compile.Source` compiles to IR without executing adapters.

A Go dialect can provide a `eusocia.Schema`, whose `Types` and `Kinds` maps describe named types and kinds. `eusocia.KindSpec` describes a kind's attributes, children, ports, effects, and supported controls. `eusocia.NewKind(name)` starts a fluent kind builder, with the supplied name used as the schema key. Adapter manifests provide another extension mechanism for out-of-process implementations, with kind attributes, ports, and capabilities declared in `adapter.schema.json`.
