# Python `py.eval` adapter example

Minimal BYO out-of-process adapter (`eusocia.adapter/v1`, dialect `py`)
safely evaluating basic math. `adapter.py` is pure Python 3 stdlib,
speaks NDJSON `prepare`/`invoke`/`event`/`result`, walks the AST
(+ - * / **, `abs`/`min`/`max`/`sqrt` only), and returns a `result`
string plus `sha256:` evidence, or `domain_failed` if `fail_check`.

## Schema check

```sh
printf 'use py\npipeline "math" { py.eval "calc" { expr = "(2 + 3) * 7" } }\n' > /tmp/math.eus
go run ./cmd/eusocia check --adapter-schema examples/adapters/python-eval/adapter.schema.json /tmp/math.eus
go test -race ./examples/adapters
```

## Lockfile SHA-256 verification

Pin the script digest in `eusocia.adapters.lock` (`name: "python-eval"`,
`dialect: "py"`, `command` = path to `adapter.py`, `sha256` = digest):

```json
{"version":"eusocia.adapter/v1","adapters":[{"name":"python-eval","dialect":"py","command":"examples/adapters/python-eval/adapter.py","sha256":"<sha256sum output>"}]}
```

```sh
chmod +x examples/adapters/python-eval/adapter.py
sha256sum examples/adapters/python-eval/adapter.py
go run ./cmd/eusocia adapters verify eusocia.adapters.lock
```
