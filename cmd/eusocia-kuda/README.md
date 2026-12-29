# Parse Eusocia recipes with Kuda

From the Eusocia repository root, build the native parser with a matching
Kuda checkout. The default checkout is `../kuda`. Set `KUDA_ROOT` to use
another path and `KUDA` to select the compiler.

```sh
KUDA_ROOT=../kuda KUDA=../kuda/dist/kuda ./scripts/build-kuda.sh
./dist/eusocia-kuda parse examples/pipeline.eus
./dist/eusocia-kuda parse --format json examples/approval.eus
./dist/eusocia-kuda parse --format units examples/pipeline.eus
```

The build uses Go to regenerate the tables from `grammar/eusocia.grammar`.
It checks the parser blob and EBNF against the repository copies. Kuda then
compiles the parser, heredoc handling and command with the tables embedded.
The resulting executable runs on its own and never invokes recipe commands.

The `units` format lists duration, byte-size and money literals as JSON.
For example, `1m30s` in `examples/pipeline.eus` produces this array.

```json
[{"start":24,"end":29,"unit":"ns","value":90000000000}]
```

The byte offsets start at zero and exclude the end position. Read `value`
as a 64-bit integer in `ns`, `bytes` or `micro_usd`. The parser skips quoted
text, comments and heredocs. It reports literals in source order without
evaluating expressions. An invalid quantity produces `EUS1003` on standard
error, exits 1 and leaves standard output empty.

Use `eusocia` for type checking, plans, execution and recovery. The native
command implements `parse` only. It accepts files up to 8 MiB and limits the
tree or literal report to 4 MiB. The Kuda parser also bounds the number of nodes and
stack entries. On invalid syntax it reports the first failure and exits 1.
JSON errors contain an empty tree and a diagnostic. Use the Go command when
you need recovered subtrees and detailed source spans.

## Check the native parser

```sh
EUSOCIA_KUDA_BIN="$PWD/dist/eusocia-kuda" go test -count=1 -run '^TestNativeKudaParse$' ./cmd/eusocia
```

The test compares all three formats on the recipes under `examples`, `maintenance`
and `testdata`. It also checks malformed input, heredocs, Unicode, empty files,
argument errors and the input size limit.

## Work on the shared kernels

The existing compiler uses Kuda for [cycle detection](../../internal/kudadag/dag.kd),
[durations and sizes](../../internal/kudaunits/units.kd) and
[micro-USD conversion](../../internal/kudamoney/money.kd). Edit the Kuda
sources, then regenerate the Go bindings using a matching `kuda` on your path.

```sh
go generate ./internal/kudadag ./internal/kudamoney ./internal/kudaunits ./internal/kudajournal
go test ./internal/kudadag ./internal/kudamoney ./internal/kudaunits ./internal/kudajournal ./internal/compiler ./journal
```

For a read-only check of a durable run, call `store.ReplayShadow(runID)`.
It compares the [Kuda reducer](../../internal/kudajournal/reducer.kd) with
the journal state after each accepted record. The replay ignores `state.json`
and leaves the journal unchanged. `Records(seq)` keeps each occurrence in
file order, including duplicate sequence numbers. This diagnostic is bounded
to 16 MiB, 16,384 complete lines, 2,048 events and 4,096 interned names.
