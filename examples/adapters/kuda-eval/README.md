# Pure-Kuda `kuda_eval.eval` adapter example

Minimal BYO out-of-process adapter (`eusocia.adapter/v1`, dialect `kuda_eval`)
written in 100% pure Kuda with zero Python, zero Go, and zero CGO.
`main.kd` speaks NDJSON `prepare`/`invoke`/`event`/`result` on stdin/stdout,
evaluates math expressions with a zero-alloc recursive-descent `f64` parser
(`+ - * / **`, unary `+/-`, parentheses, `abs`/`min`/`max`/`sqrt`, 200-node
budget, `|exp| <= 1000`), and returns `result` plus a `sha256:` evidence digest
(or `domain_failed` when `fail_check = true`).

## Build & Pin

```text
kuda run build.kd -- build
./dist/eusocia adapters pin --dialect kuda_eval --name kuda-eval --command ./dist/kuda-eval --schema examples/adapters/kuda-eval/adapter.json --out eusocia.adapters.lock
./dist/eusocia adapters verify eusocia.adapters.lock
```

## Schema Check & Run

```text
printf 'use kuda_eval\npipeline "math" { kuda_eval.eval "calc" { expr = "(2 + 3) * 7" } }\n' > /tmp/math.eus
./dist/eusocia check --adapter-schema examples/adapters/kuda-eval/adapter.json /tmp/math.eus
./dist/eusocia run --format json /tmp/math.eus
```
