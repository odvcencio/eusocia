#!/usr/bin/env python3
"""End-to-end CLI, durable execution, DeltaDB cluster/history, and WebMCP parity suite."""
import argparse
import glob
import hashlib
import hmac
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request


def run_cmd(cmd, check=False):
    r = subprocess.run(cmd, capture_output=True, text=True)
    if check and r.returncode != 0:
        raise AssertionError(f"{cmd} failed rc={r.returncode}\nstdout={r.stdout}\nstderr={r.stderr}")
    return r


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def wait_http(url, timeout=5.0):
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=1.0) as resp:
                return resp.read().decode()
        except Exception:
            time.sleep(0.05)
    raise RuntimeError(f"server did not respond on {url}")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--binary", required=True)
    ap.add_argument("--oracle", default="")
    args = ap.parse_args()
    b = os.path.abspath(args.binary)
    oracle = args.oracle if args.oracle and os.path.exists(args.oracle) else ""

    # 1. Version, guide, init
    vr = run_cmd([b, "version"], check=True)
    assert vr.stdout.startswith("eusocia v"), vr.stdout
    if oracle:
        ov = run_cmd([oracle, "version"], check=True)
        assert vr.stdout == ov.stdout, f"version mismatch: {vr.stdout!r} vs {ov.stdout!r}"
    run_cmd([b, "guide", "recovery"], check=True)
    run_cmd([b, "guide", "adapters"], check=True)

    with tempfile.TemporaryDirectory() as tmp:
        init_path = os.path.join(tmp, "starter.eus")
        run_cmd([b, "init", init_path], check=True)
        assert run_cmd([b, "init", init_path]).returncode != 0
        run_cmd([b, "check", init_path], check=True)

        # 2. Parse, fmt, check, explain, emit across all repo recipes
        files = sorted(
            glob.glob("examples/**/*.eus", recursive=True)
            + glob.glob("maintenance/**/*.eus", recursive=True)
            + glob.glob("testdata/**/*.eus", recursive=True)
        )
        assert len(files) >= 15, f"expected >= 15 recipes, found {len(files)}"
        for f in files:
            ku = run_cmd([b, "parse", "--format=units", f], check=True)
            json.loads(ku.stdout)
            if oracle:
                for fmt in ("sexpr", "json"):
                    ro = run_cmd([oracle, "parse", f"--format={fmt}", f])
                    rk = run_cmd([b, "parse", f"--format={fmt}", f])
                    assert ro.returncode == rk.returncode and ro.stdout == rk.stdout, f"parse {fmt} mismatch {f}"
                rf = run_cmd([oracle, "fmt", f])
                kf = run_cmd([b, "fmt", f])
                assert rf.returncode == kf.returncode and rf.stdout == kf.stdout, f"fmt mismatch {f}"
                co = run_cmd([oracle, "check", f])
                ck = run_cmd([b, "check", f])
                assert co.returncode == ck.returncode, f"check rc mismatch {f}: {co.returncode} vs {ck.returncode}"
                if co.returncode == 0:
                    eo = json.loads(run_cmd([oracle, "explain", "--format=json", f], check=True).stdout)
                    ek = json.loads(run_cmd([b, "explain", "--format=json", f], check=True).stdout)
                    assert eo["node_count"] == ek["node_count"], f"node_count mismatch {f}"
                    for tgt in ("eusocia-ir-json", "github-actions", "slurm", "ax"):
                        mo = run_cmd([oracle, "emit", f"--target={tgt}", f])
                        mk = run_cmd([b, "emit", f"--target={tgt}", f])
                        if mo.returncode == 0:
                            assert mk.returncode == 0, f"emit {tgt} failed on {f}: {mk.stderr}"

        # 3. EUS1203 cycle rejection & EUS4201 honest capability rejection
        cyc = os.path.join(tmp, "cycle.eus")
        open(cyc, "w").write('exec "a" { after b\n argv = ["echo"] }\nexec "b" { after a\n argv = ["echo"] }\n')
        cr = run_cmd([b, "check", cyc])
        assert cr.returncode == 1 and "EUS1203" in cr.stdout, cr.stdout
        app_gha = os.path.join(tmp, "app.eus")
        open(app_gha, "w").write('approve "gate" { message = "ship?" }\n')
        gr = run_cmd([b, "check", "--target", "github-actions", app_gha])
        assert gr.returncode == 1 and "EUS4201" in gr.stdout, gr.stdout

        # 4. Execution: pipeline.eus & partitions.eus
        rp = run_cmd([b, "run", "--dir", tmp, "--format", "json", "examples/pipeline.eus"], check=True)
        pd = json.loads(rp.stdout)
        assert pd["succeeded"] is True and pd["status"] == "ok", pd
        assert "Hello, Eusocia!" in pd["outputs"]["root.hello"]["string"], pd

        rpart = run_cmd(
            [b, "run", "--dir", tmp, "--param", f"source={os.path.abspath('examples/orders.csv')}", "examples/partitions.eus"],
            check=True,
        )
        assert "west batch 0: 2 orders" in rpart.stdout and "east batch 0: 1 orders" in rpart.stdout, rpart.stdout

        # 5. Durable wait -> approve -> resume -> ok
        ap_rec = os.path.join(tmp, "approve_ok.eus")
        open(ap_rec, "w").write('pipeline "p" {\n  exec "step1" { argv = ["echo", "prep"] }\n  approve "gate" { after step1\n message = "ok?" }\n}\n')
        ra = json.loads(run_cmd([b, "run", "--dir", tmp, "--format", "json", ap_rec], check=True).stdout)
        assert ra["status"] == "waiting", ra
        rid = ra["run_id"]
        st = json.loads(run_cmd([b, "status", "--dir", tmp, "--format", "json", rid], check=True).stdout)
        assert st["status"] == "waiting", st
        run_cmd([b, "approve", "--dir", tmp, "--decision", "approve", rid], check=True)
        rr = json.loads(run_cmd([b, "resume", "--dir", tmp, "--format", "json", rid, ap_rec], check=True).stdout)
        assert rr["succeeded"] is True and rr["status"] == "ok", rr

        # 6. Signal wait -> signal -> resume -> ok
        sig_rec = os.path.join(tmp, "sig.eus")
        open(sig_rec, "w").write('pipeline "s" {\n  pause "wait_go" { signal = "go" }\n}\n')
        rs = json.loads(run_cmd([b, "run", "--dir", tmp, "--format", "json", sig_rec], check=True).stdout)
        assert rs["status"] == "waiting", rs
        run_cmd([b, "signal", "--dir", tmp, "--payload", "yes", rs["run_id"], "go"], check=True)
        rs2 = json.loads(run_cmd([b, "resume", "--dir", tmp, "--format", "json", rs["run_id"], sig_rec], check=True).stdout)
        assert rs2["succeeded"] is True and rs2["status"] == "ok", rs2

        # 7. Runs listing, stop/cancel, history, sunset
        runs_out = run_cmd([b, "runs", "--dir", tmp], check=True).stdout
        assert rid in runs_out, runs_out
        run_cmd([b, "stop", "--dir", tmp, rs["run_id"]], check=True)
        run_cmd([b, "history", "--dir", os.path.join(tmp, ".eusocia/history"), "--backend", "deltadb"], check=True)
        run_cmd([b, "sunset", "--dir", os.path.join(tmp, ".eusocia/history"), "--reason", "v2", "examples/pipeline.eus"], check=True)

        # 8. DeltaDB cluster self-check & status
        run_cmd([b, "cluster", "self-check"], check=True)
        cs = json.loads(run_cmd([b, "cluster", "status"], check=True).stdout)
        assert cs["ready"] is True and cs["tables"] == 6, cs

        # 9. Adapters lockfile verify & list
        dummy_bin = os.path.join(tmp, "fake-adapter")
        open(dummy_bin, "wb").write(b"#!/bin/sh\necho ok\n")
        os.chmod(dummy_bin, 0o755)
        dig = hashlib.sha256(open(dummy_bin, "rb").read()).hexdigest()
        lockf = os.path.join(tmp, "eusocia.adapters.lock")
        json.dump({"adapters": [{"dialect": "demo", "name": "demo", "command": dummy_bin, "sha256": dig}]}, open(lockf, "w"))
        run_cmd([b, "adapters", "verify", lockf], check=True)
        assert "demo" in run_cmd([b, "adapters", "list", lockf], check=True).stdout

        # 10. UI WebMCP JSON-RPC server
        ui_port = free_port()
        ui_proc = subprocess.Popen([b, "ui", "--port", str(ui_port), "examples/pipeline.eus"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            manifest = json.loads(wait_http(f"http://127.0.0.1:{ui_port}/webmcp.json"))
            assert any(t["name"] == "list_environments" for t in manifest["tools"]), manifest
            rpc = urllib.request.Request(
                f"http://127.0.0.1:{ui_port}/mcp",
                data=json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "inspect_workflow", "arguments": {"environment": "local"}}}).encode(),
                headers={"Content-Type": "application/json"},
            )
            res = json.loads(urllib.request.urlopen(rpc, timeout=2.0).read().decode())
            assert res["result"]["node_count"] == 1, res
        finally:
            ui_proc.terminate()
            ui_proc.wait(timeout=3)

        # 11. Serve HMAC-SHA256 webhook verification
        wh_port = free_port()
        secret = "top-secret-key"
        sv_proc = subprocess.Popen([b, "serve", "--webhook-addr", f"127.0.0.1:{wh_port}", "--webhook-secret", secret], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            wait_http(f"http://127.0.0.1:{wh_port}/healthz")
            payload = b'{"event":"push"}'
            sig = "sha256=" + hmac.new(secret.encode(), payload, hashlib.sha256).hexdigest()
            ok_req = urllib.request.Request(
                f"http://127.0.0.1:{wh_port}/webhook",
                data=payload,
                headers={"Content-Type": "application/json", "X-Hub-Signature-256": sig},
            )
            assert urllib.request.urlopen(ok_req, timeout=2.0).status == 202
            bad_req = urllib.request.Request(
                f"http://127.0.0.1:{wh_port}/webhook",
                data=payload,
                headers={"Content-Type": "application/json", "X-Hub-Signature-256": "sha256=" + "0" * 64},
            )
            try:
                urllib.request.urlopen(bad_req, timeout=2.0)
                raise AssertionError("expected 401 on bad HMAC signature")
            except urllib.error.HTTPError as e:
                assert e.code == 401, e.code
        finally:
            sv_proc.terminate()
            sv_proc.wait(timeout=3)

    print("ALL E2E & PARITY TESTS PASSED")


if __name__ == "__main__":
    main()
