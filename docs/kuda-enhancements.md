# Kuda (`0.25.0`) Enhancements Surfaced by Eusocia & Kudanetes (`k8d`)

Building Eusocia (`dist/eusocia`), Kudanetes (`dist/kudanetes`), Cells (`cells`), and pure-Kuda `pr-bot` (`dist/prbot`) entirely in pure Kuda `0.25.0` (`deltadb@v0.9.0`, `kudanetes@v0.24.0`, `shimu@v0.11.0`, zero Go, zero CGO) exercises native `kudac`, `std.fs`, `std.net`, `std.proc`, `std.json`, `std.plan9`, `std.factotum`, `std.mesh`, `std.cell`, `deltadb.search`, `kuda verify`, and multi-arch static cross-compilation under real orchestrator and agent-sandbox workloads.

> **Status update (`kuda 0.25.0`)**: Most runtime primitives originally proposed against `0.16.0`–`0.21.0` have now **shipped** in `kuda 0.25.0`:
> - **Async process lifecycle & pipes**: `proc.start`, `proc.start_pipes`, `proc.spawn`, `proc.wait_nb`, `proc.kill`, `proc.fork`, `proc.try_wait` (with explicit `env` and `cwd` arguments — already powering Eusocia's literal parallel wave executor in `engine/literal.kd`, E2E background harnesses, and Kudanetes streaming executors).
> - **Unix domain sockets, event multiplexing & sleep**: `net.listen("unix:/path")`, `net.dial("unix:/path")` (Linux & macOS), `net.poll` (fd polling across sockets and pipes), `clock.sleep_ms`, and `factotum.dial_unix`.
> - **Portable filesystem & directory iteration**: `std.fs.DirIter` (`DirStart`/`DirNext`), `fs.open_new` (`O_CREAT | O_EXCL`), `fs.chmod`, `fs.mode`, `fs.rmdir`, `fs.symlink`, `fs.readlink`, `fs.remove_all`, `std.fs.RemoveAll`/`CopyTree`/`WriteFileAtomic`.
> - **Native compiler & stdlib additions**: `eprint`, `os.random`, `std.cell` (sealed-cell supervisor with Landlock, Linux namespaces, `memfd`, and ML-DSA-65 receipts), `rfork(1)` (`/proc/ns:ctl`), static escape/overlap checking (`KD3002`), static `@budget(stack = ...)` checking (`KD3006`), `par` data-race checking (`KD3007`), and `kuda facts` allocation proofs (`allocs=0` on every `cells` dataplane binary).

The table and sections below track the status of each original proposal and record the concrete remaining gaps on `kuda 0.25.0`.

---

## Summary Status on `kuda 0.25.0`

| Proposal | Status on `kuda 0.25.0` | Shipped Primitives | Remaining Gap(s) |
| --- | --- | --- | --- |
| **KUDA-ENH-001** | **Partially shipped** | `eprint`, `os.random`, `fs.open_new`, `match` on `str`/`[]u8`/ints | Native `KD2415` gaps: general CPU `par for`, `return`/`fail`/`?` in `par`, `match` on structs/tuples/arrays/optionals, `i128`/`u128`, `log.*` |
| **KUDA-ENH-002** | **Shipped** | `proc.start`, `proc.start_pipes`, `proc.spawn`, `proc.wait_nb`, `proc.kill`, `proc.fork`, `proc.try_wait` | Optional struct-based `SpawnOpts` & merged stdout+stderr pipe helper |
| **KUDA-ENH-003** | **Shipped** | `net.listen("unix:/path")`, `net.dial("unix:/path")`, `net.poll`, `clock.sleep_ms`, `factotum.dial_unix` | Auto-unlink / `SO_REUSEADDR`-equivalent helper for stale Unix socket paths |
| **KUDA-ENH-004** | **Shipped** | `std.fs.DirIter`, `fs.chmod`, `fs.mode`, `fs.rmdir`, `fs.symlink`, `fs.readlink`, `fs.remove_all` | `fs.lstat` / symlink-preserving metadata struct (`size`, `mtime`, `uid`, `mode`) in a single syscall |
| **KUDA-ENH-005** | **Partially shipped** | `KD3002` (escaping/overlapping borrow), `KD3006` (`@budget(stack = ...)`) | Opt-in/default lint warning for large unannotated stack frames (`>= 64 KiB`) without explicit `@budget` |
| **KUDA-ENH-006** | **Partially shipped** | `std.cell` (Landlock, namespaces, `memfd`, ML-DSA-65), `rfork(1)` (`/proc/ns:ctl`) | Direct stdlib wrappers for `mount(overlay)`, cgroup v2 limits, and `setrlimit` without custom syscall shims |

---

## KUDA-ENH-001 — Native `kudac` Lowering Parity (`KD2415`) — *Partially Shipped*

### Shipped by `kuda 0.25.0`
- `eprint` — lowered natively in `kudac`.
- `os.random` — native CSPRNG fill (replaces `rand.u64` workaround for IDs, nonces, and keys).
- `fs.open_new` — atomic `O_CREAT | O_EXCL` file creation.
- `match` over integers, `str`, and `[]u8` slices (including `|` alternatives).

### Remaining `KD2415` / Native Gaps Observed on `kuda 0.25.0 (linux/amd64)`

| Feature | Diagnostic | Workaround in Eusocia / Kudanetes |
| --- | --- | --- |
| General CPU `par for` loops | `KD2415` (native MIR lowers `par for` only in narrow single-assignment GPU/kernel forms) | `proc.start_pipes` + `net.poll` worker waves (`engine/literal.kd`) |
| `return`, `fail`, or `?` inside `par` branches | `KD2415` | Write status into branch-local slots / `chan<T>` and check after join |
| `match` on structs, tuples, arrays, or `?T` optionals | `KD2415` | `if` / `??` / field comparisons |
| `i128` / `u128`, `mul_hi`, `money_mul_bps`, checked arithmetic | `KD2415` | Explicit overflow guards on `i64` micro-USD (`units/money.kd`) |
| `log.info` / structured `log.*` builtins | `KD2002` | `println` / `eprintln` / JSON event emitters |
| Printing structs/enums directly (even with `@derive(Debug)`) | `KD2015` | Format individual fields |

---

## KUDA-ENH-002 — `std.proc` Async Process Lifecycle & Direct `cwd`/`envp` — *Shipped*

### Shipped by `kuda 0.25.0`
`proc.start`, `proc.start_pipes`, `proc.spawn`, `proc.wait_nb`, `proc.kill`, `proc.fork`, and `proc.try_wait` are all first-class builtins in `kuda 0.25.0` with explicit `env: []str` and `cwd: str` parameters.
- `engine/literal.kd` uses `proc.start_pipes` + `net.poll` + `proc.wait_nb` directly for concurrent DAG waves without shell wrappers.
- `tests/e2e_suite.kd` uses `proc.start` + `proc.kill` + `proc.wait_nb` + `clock.sleep_ms` for background daemon lifecycle control.

### Remaining Ergonomics Gap
- `proc.start_pipes` currently returns stdin/stdout pipes separately without a built-in option to merge stderr into the stdout pipe or pass a `SpawnOpts` struct; callers that need combined stderr capture still redirect via file paths in `proc.start`.

---

## KUDA-ENH-003 — `std.net` Unix Domain Sockets (`AF_UNIX`) & `net.poll` — *Shipped*

### Shipped by `kuda 0.25.0`
- `net.listen("unix:/path")` and `net.dial("unix:/path")` (1–103 byte paths without embedded NUL) on Linux and macOS.
- `factotum.dial_unix` / `factotum.read` / `factotum.write` strictly scoped to `AF_UNIX` behind `/factotum:ctl`.
- `net.poll(fds, events, ready, timeout_ms) -> !usize` for single-threaded multiplexed servers, SSE streaming, and pipe draining.
- `clock.sleep_ms(ms: u32)` (eliminating the legacy loopback `net.accept_timeout` sleep hack in `engine/execute.kd`).

### Remaining Ergonomics Gap
- `net.listen("unix:/path")` returns `EADDRINUSE` (98) if a stale socket file exists; callers still unlink manually via `fs.unlink` before binding.

---

## KUDA-ENH-004 — Portable `std.fs` Directory Iterator & Metadata Helpers — *Shipped*

### Shipped by `kuda 0.25.0`
- `std.fs.DirIter` (`DirStart` / `DirNext` yielding `?DirEntry`) replaces raw `linux_dirent64` byte parsing across Linux and macOS.
- `fs.rmdir`, `fs.chmod`, `fs.mode`, `fs.symlink`, `fs.readlink`, `fs.remove_all`, `fs.unlink_checked`, `std.fs.RemoveAll`, `std.fs.CopyTree`, and `std.fs.WriteFileAtomic` are all shipped.

### Remaining Ergonomics Gap
- A single portable `fs.lstat(path) -> !Stat` returning `mode`, `size`, `mtime_ns`, and symlink/device bits without following symlinks would simplify CoW diff/patch verification in `cells` and `eusocia ws`.

---

## KUDA-ENH-005 — Escape & Stack-Frame Static Diagnostics — *Partially Shipped*

### Shipped by `kuda 0.25.0`
- **`KD3002`**: Rejects escaping or overlapping borrows (including slices derived from local arrays escaping a function return).
- **`KD3006`**: Enforces explicit `@budget(stack = ...)` / `@budget(threads = ...)` static resource bounds.
- **`KD3007`**: Detects data races across `par` branches.

### Remaining Gap
- Functions without an explicit `@budget(stack = ...)` annotation can still declare large local fixed arrays (`>= 64 KiB`) without a lint warning (`kuda lint`); adding a default large-frame lint diagnostic would catch accidental stack bloat early on deep call paths.

---

## KUDA-ENH-006 — First-Class Linux Sandbox Capability (`/sys/sandbox:ctl`) — *Partially Shipped*

### Shipped by `kuda 0.25.0`
- `std.cell` provides a programmatic sealed-cell supervisor on Linux with Landlock probing/enforcement, Linux namespaces, `memfd` shared memory, length-prefixed IPC framing, and ML-DSA-65 binary seal verification.
- `rfork(1) { ... }` provides namespace isolation gated by `/proc/ns:ctl`.

### Remaining Gap
- Direct stdlib wrappers for `mount("overlay", ...)` CoW mounts, cgroup v2 (`pids.max`, `memory.max`, `cpu.max`), and `setrlimit` remain out-of-stdlib (`cells-cellmount` / `cells-shim` provide these at `allocs=0`).

---

## Verified Cross-Compilation Win Today

Kuda `0.25.0` statically cross-compiles standalone `dist/kudanetes`, `dist/eusocia`, `dist/prbot`, and `dist/kuda-eval` to **both** `linux/amd64` and `linux/arm64` (`ELF 64-bit LSB executable, ARM aarch64, statically linked`) with zero external C cross-compiler toolchain in under 2 seconds. See [build.kd](../build.kd).
