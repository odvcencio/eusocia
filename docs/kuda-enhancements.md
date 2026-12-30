# Kuda (`0.21.0`) Enhancements Surfaced by Eusocia & Kudanetes (`k8d`)

Building Eusocia (`dist/eusocia`), Kudanetes (`dist/kudanetes`), and pure-Kuda `pr-bot` (`dist/prbot`) entirely in pure Kuda `0.21.0` (`deltadb@v0.8.0`, `kudanetes@v0.21.0`, `shimu@v0.8.1`, zero Go, zero CGO) exercised native `kudac`, `std.fs`, `std.net`, `std.proc`, `std.json`, `std.plan9`, `std.factotum`, `std.mesh`, `kuda verify`, and multi-arch static cross-compilation under real orchestrator workloads.

> **Status update (`kuda 0.21.0`)**: Since `0.16.0`, Kuda has graduated `x.web`, `x.scene3d`, `x.mdpp`, `x.font`/`x.textlayout`, and `x.turboquant` into `std.*`, added `std.plan9` (now refusing symbolic links with `P9_ELOOP` in `ExportDirHandleFrame` and filtering `TREADDIR`), `std.factotum`, `std.mesh`, `std.http` (`Do`/`DoToFile`/`SendFileStream`), `std.https` (with RFC 7301 ALPN `OfferAlpn`/`NegotiatedAlpn` and mTLS hardening), `std.uuid`, `std.fs` helpers (`fs.mode`, `std.fs.ReadTrimmed`/`FileSize`/`RemoveIfExists`), `proc.cell_limit`/`proc.cell_spaces`, RFC 9110 `426 Upgrade Required` status text, P-256 stack clearing (`#499`), explicit dereference rules for `&T`/`chan<T>` operators (`#502`), two-stage bootstrap (`kudac/standalone/bootstrap.libs` with automatic `build.kd` fallback), and finite `bool`/`var`-clamping support in `kuda verify` (used for 12/12 non-tautological proofs in Kudanetes). Sub-package capability boundaries (`input/sender/kuda.toml` in `shimu@v0.8.1`) are enforced by `KD4202` across `kuda.lock`. The remaining proposals below continue to track open ergonomics/diagnostics gaps.

The six high-leverage enhancements below are grounded in concrete compiler diagnostics and runtime workarounds from this repository.

---

## KUDA-ENH-001 — Native `kudac` Lowering Parity (`KD2415`)

### Observed Gaps on `kuda 0.16.0 (linux/amd64)`

| Feature | Minimal Repro | Diagnostic / Status | Workaround in Eusocia |
| --- | --- | --- | --- |
| `par for` parallel loops | `par for i in 0usize..4 { out[i] = i as i64 }` | `KD2415 not supported by the native compiler yet: the syntax at 'for'` | Background `/bin/sh` + `poll()` loop in `cluster/parallel.kd` & `engine/execute.kd` |
| `eprint` | `eprint("msg")` | Unlowered in native backend | `eprintln` / `print` |
| `rand.u64` | `let x = rand.u64()` | Unlowered in native backend | `clock.mono_ns() ^ os.pid()` / `crypto.Sha256Oneshot` |
| `fs.create_new` | `fs.create_new(path)` | Unlowered in native backend | Atomic `.tmp` write + `fs.rename` |
| `.is_none()` on `!T` | `if res.is_none()` where `res: !i32` | Only valid for `Option` | Check `res.err != 0` and read `res.val` |

### Proposed Fix
Stage0 (`emit/c23/parfor.go`) already lowers `par for` to pthreads/fibers cleanly. Porting `emitParFor` and `O_CREAT | O_EXCL` (`kd_fs_create_new`) into `kudac/emit_c23.kd` eliminates `KD2415` mismatches between the Go-based compiler and the self-hosted native compiler.

---

## KUDA-ENH-002 — `std.proc` Async Process Lifecycle & Direct `cwd`/`envp`

### Problem
`proc.run(bin, args, stdin, out, &mut n, timeout_ms)` is strictly synchronous and inherits no explicit `cwd` or `envp` slice. As a result:
- Every sandboxed invocation in `engine/execute.kd` and `cluster/kudlet.kd` must exec `/usr/bin/env -i -C <ws> KEY=VAL ... <cmd>` (adding an extra process hop and risking GNU `env` flag-ordering bugs).
- Concurrent `race` / DAG waves in `cluster/parallel.kd` must spawn `/bin/sh -c '... & printf "%d" $! > .job.pid'` and poll `.job.rc` files instead of calling `waitpid(pid, &status, WNOHANG)`.

### Proposed API
```kuda
struct SpawnOpts {
    Bin: str,
    Args: []str,
    Env: []str,      // explicit envp; empty = scrubbed minimal env
    WorkDir: str,    // chdir() in child before execve()
    StdoutPath: str, // optional redirect path
    StderrPath: str,
}

func proc.spawn(opts: &SpawnOpts) -> !i32 uses /proc:exec
func proc.wait_nb(pid: i32, mut exit_code: &mut i32) -> !bool uses /proc:exec
func proc.kill(pid: i32, sig: i32) -> !void uses /proc:exec
```

---

## KUDA-ENH-003 — `std.net` Unix Domain Sockets (`AF_UNIX`) & `net.poll`

### Problem
`kd_net_listen` and `kd_net_dial` in `emit/c23/net_fs_runtime.go` currently parse only IPv4 `a.b.c.d:port` strings (`inet_pton(AF_INET, ...)`). Airgapped OCI containers (`network` namespace with zero loopback/host TCP) communicate with a host L7 egress proxy best via a bind-mounted Unix domain socket (`/run/k8d-egress.sock`) rather than TCP.

Additionally, Eusocia and Kudanetes currently emulate a `15 ms` non-spinning sleep via a cached loopback listener + `net.accept_timeout(fd, 15)`.

### Drop-in C23 Extension Sketch
```c
#include <sys/un.h>

static inline int32_t kd_net_parse_addr(kd_str_t addr, struct sockaddr_storage *ss, socklen_t *slen, int *family) {
    if (addr.len > 5 && memcmp(addr.ptr, "unix:", 5) == 0) {
        struct sockaddr_un *un = (struct sockaddr_un *)ss;
        size_t plen = addr.len - 5;
        if (plen == 0 || plen >= sizeof(un->sun_path)) return 22;
        memset(un, 0, sizeof(*un));
        un->sun_family = AF_UNIX;
        memcpy(un->sun_path, addr.ptr + 5, plen);
        *family = AF_UNIX;
        *slen = (socklen_t)(offsetof(struct sockaddr_un, sun_path) + plen + 1);
        return 0;
    }
    /* fall through to existing kd_net_parse_ipv4_addr */
}
```
Pairing this with `clock.sleep_ms(ms: u32)` and `net.poll(fds: []mut PollFd, timeout_ms: i32) -> !usize` removes the idle timer socket hack and enables single-threaded multiplexed proxies and remote `kudlet` watches.

---

## KUDA-ENH-004 — Portable `std.fs` Directory Iterator & Metadata Helpers

### Problem
`fs.list(dir, buf)` returns raw Linux `linux_dirent64` byte records, forcing every caller (`cluster/kudlet.kd`, `cluster/manifests.kd`, `cluster/rootfs.kd`, `engine/execute.kd`, `ui/server.kd`, `cmd/eusocia/ops.kd`) to hand-decode `reclen` (offset 16), `d_type` (offset 18), and NUL-terminated names (offset 19). That breaks portability on `darwin/arm64` (even though `kuda build --platform=darwin/arm64` exists!).

### Proposed API
```kuda
struct DirEntry {
    Name: []u8,
    IsDir: bool,
    IsFile: bool,
    IsSymlink: bool,
}

func fs.read_dir(path: str, mut scratch: []mut u8, mut out: []mut DirEntry) -> !usize uses /fs:ro
func fs.rmdir(path: str) -> !void uses /fs:rw
func fs.chmod(path: str, mode: u32) -> !void uses /fs:rw
func fs.symlink(target: str, link_path: str) -> !void uses /fs:rw
```

---

## KUDA-ENH-005 — Escape & Stack-Frame Static Diagnostics (`KD3010` / `KD3011`)

### Problem
Because Kuda favors zero-GC stack/arena programming, two silent footguns frequently bite systems authors:
1. Returning `str.from_bytes(local_buf[0..n])` where `local_buf` is a function-local fixed array silently returns a dangling stack slice.
2. Declaring large fixed arrays (`>= 64 KiB`) inside recursive or deeply nested functions risks silent stack overflow under tight container/fiber stacks.

### Proposed Diagnostics
- **`KD3010` (error)**: `slice derived from local array '<name>' escapes function return; pass caller buffer 'mut dst: []mut u8' or promote to package storage`.
- **`KD3011` (warning)**: `stack frame of '<fn>' is <N> KiB (> 64 KiB); consider moving scratch array '<name>' to package .bss`.

---

## KUDA-ENH-006 — First-Class Linux Sandbox Capability (`/sys/sandbox:ctl`)

### Motivation
Kudanetes proves that a **259–350 KB static Kuda binary** can orchestrate rootless `/usr/bin/crun` OCI 1.0.2 containers, `fuse-overlayfs` CoW layers, and cgroup v2 limits with zero `containerd` daemon. Exposing a tiny opt-in Linux-only stdlib module gated behind `uses /sys/sandbox:ctl` would remove external `crun`/`unshare` subprocess overhead entirely for ultra-high-density agent pools:

- `sandbox.unshare(flags: u32) -> !void`
- `sandbox.mount_overlay(lower: str, upper: str, work: str, merged: str) -> !void`
- `sandbox.set_cgroup_limits(cgroup_dir: str, pids: i64, mem_bytes: i64, cpu_quota_us: i64) -> !void`
- `sandbox.set_rlimit(resource: u32, soft: u64, hard: u64) -> !void`

---

## Verified Cross-Compilation Win Today

Even before the remaining enhancements land, Kuda `0.21.0` already statically cross-compiles standalone `dist/kudanetes`, `dist/eusocia`, `dist/prbot`, and `dist/kuda-eval` to **both** `linux/amd64` and `linux/arm64` (`ELF 64-bit LSB executable, ARM aarch64, statically linked`) with zero external C cross-compiler toolchain in under 2 seconds. See [build.kd](../build.kd).
