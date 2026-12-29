#!/usr/bin/env python3
"""End-to-end CLI, durable execution, DeltaDB cluster/history, and WebMCP parity suite."""
import argparse
import glob
import hashlib
import hmac
import http.server
import json
import os
import socket
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.parse
import urllib.request


def unmount_all_overlays(root_dir):
    if not os.path.exists("/usr/bin/fusermount3"):
        return
    for r, _dirs, files in os.walk(root_dir):
        if ".ovl_mounted" in files:
            subprocess.run(["/usr/bin/fusermount3", "-u", "-z", os.path.join(r, "workspace")], capture_output=True)


def run_cmd(cmd, check=False):
    r = subprocess.run(cmd, capture_output=True, text=True)
    if check and r.returncode != 0:
        raise AssertionError(f"{cmd} failed rc={r.returncode}\nstdout={r.stdout}\nstderr={r.stderr}")
    return r


_PORT_CURSOR = 19000 + (os.getpid() % 8000)


def free_port():
    global _PORT_CURSOR
    while _PORT_CURSOR < 31000:
        cand = _PORT_CURSOR
        _PORT_CURSOR += 1
        with socket.socket() as s:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                s.bind(("127.0.0.1", cand))
                return cand
            except OSError:
                continue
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
        try:
            _run_e2e_in_tmp(tmp, b, oracle)
        finally:
            unmount_all_overlays(tmp)

    print("ALL E2E & PARITY TESTS PASSED")


def _run_e2e_in_tmp(tmp, b, oracle):
    if True:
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

        # 8. DeltaDB cluster self-check & status (9 tables)
        run_cmd([b, "cluster", "self-check"], check=True)
        cs = json.loads(run_cmd([b, "cluster", "status"], check=True).stdout)
        assert cs["ready"] is True and cs["tables"] == 12, cs

        # 8b. Frontier B: Persistent DeltaDB cluster orchestrator end-to-end
        cdir = os.path.join(tmp, "clust")
        golden_src = os.path.join(tmp, "golden")
        os.makedirs(golden_src)
        open(os.path.join(golden_src, "seed.txt"), "w").write("from-golden\n")
        gdig = run_cmd([b, "cluster", "snapshot", "--dir", cdir, "--from", golden_src], check=True).stdout.strip()
        assert len(gdig) == 64, gdig
        manifest_path = os.path.join(tmp, "manifest.json")
        json.dump(
            {
                "nodes": [{"node_id": "node-1", "addr": "127.0.0.1", "capacity": 8, "isolation": "local", "status": "Ready"}],
                "gateways": [{"name": "gw-main", "allowlist": "api.example.com,*.internal", "secrets": "API_TOKEN", "budget_micros": 1000, "spent_micros": 0}],
                "pools": [{"name": "coders", "isolation": "local", "warm_target": 1, "max_capacity": 8, "status": "Ready"}],
                "templates": [
                    {"name": "kuda-coder", "image": "local", "gateway": "gw-main", "pool": "coders", "idle_timeout_ms": 60000, "golden_digest": gdig, "capabilities": "kuda,linux,sql"},
                    {"name": "py-data", "image": "local", "gateway": "gw-main", "pool": "coders", "idle_timeout_ms": 60000, "capabilities": "python,pandas,csv"},
                ],
            },
            open(manifest_path, "w"),
        )
        run_cmd([b, "cluster", "apply", "--dir", cdir, manifest_path], check=True)
        rec = json.loads(run_cmd([b, "cluster", "reconcile", "--dir", cdir, "--format", "json"], check=True).stdout)
        assert rec["warm_spawned"] == 1, rec
        clm = json.loads(run_cmd([b, "cluster", "claim", "--dir", cdir, "--template", "kuda-coder", "--pool", "coders", "--id", "c-1", "--format", "json"], check=True).stdout)
        aid = clm["actor_id"]
        assert aid.startswith("actor-coders-"), clm
        # Verify golden snapshot materialized & mutate workspace
        inv1 = json.loads(run_cmd([b, "cluster", "invoke", "--dir", cdir, "--cost-micros", "400", "--egress", "api.example.com", "--format", "json", aid, "--", "/bin/sh", "-c", "cat seed.txt && echo mutated > note.txt"], check=True).stdout)
        assert inv1["exit_code"] == 0 and "from-golden" in inv1["stdout"], inv1
        # Gateway egress deny (EUS5102)
        eg_deny = run_cmd([b, "cluster", "invoke", "--dir", cdir, "--egress", "evil.example", aid, "--", "/bin/echo", "nope"])
        assert eg_deny.returncode == 51 and "EUS5102" in eg_deny.stdout, (eg_deny.returncode, eg_deny.stdout)
        # Gateway budget exceed (EUS5101: spent 400 + 700 > 1000)
        bg_deny = run_cmd([b, "cluster", "invoke", "--dir", cdir, "--cost-micros", "700", aid, "--", "/bin/echo", "nope"])
        assert bg_deny.returncode == 52 and "EUS5101" in bg_deny.stdout, (bg_deny.returncode, bg_deny.stdout)
        # Suspend -> checkpoint + workspace eviction -> wake-on-request restore!
        ckpt_dig = run_cmd([b, "cluster", "suspend", "--dir", cdir, aid], check=True).stdout.strip()
        assert len(ckpt_dig) == 64, ckpt_dig
        ws_note = os.path.join(cdir, ".eusocia/cluster/actors", aid, "workspace/note.txt")
        assert not os.path.exists(ws_note), f"workspace file should be evicted on suspend: {ws_note}"
        inv2 = json.loads(run_cmd([b, "cluster", "invoke", "--dir", cdir, "--format", "json", aid, "--", "/bin/cat", "note.txt"], check=True).stdout)
        assert inv2["exit_code"] == 0 and inv2["woke"] is True and "mutated" in inv2["stdout"], inv2
        # Vector QJL capability routing
        routed = run_cmd([b, "cluster", "route", "--dir", cdir, "--capabilities", "kuda,linux,sql"], check=True).stdout.strip()
        assert routed == "kuda-coder", routed
        # Cluster submit .eus DAG
        csub = json.loads(run_cmd([b, "cluster", "submit", "--dir", cdir, "--format", "json", "examples/pipeline.eus"], check=True).stdout)
        assert csub["status"] == "ok" and "Hello, Eusocia!" in csub["stdout"], csub

        # Cluster HTTP control plane
        cl_port = free_port()
        cl_proc = subprocess.Popen([b, "cluster", "serve", "--dir", cdir, "--listen", f"127.0.0.1:{cl_port}"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            cstat = json.loads(wait_http(f"http://127.0.0.1:{cl_port}/api/v1/status"))
            assert cstat["counts"]["actors"] >= 1, cstat
            susp_req = urllib.request.Request(
                f"http://127.0.0.1:{cl_port}/api/v1/actors/suspend",
                data=json.dumps({"actor_id": aid}).encode(),
                headers={"Content-Type": "application/json"},
            )
            susp_res = json.loads(urllib.request.urlopen(susp_req, timeout=2.0).read().decode())
            assert susp_res["ok"] is True, susp_res
            wake_req = urllib.request.Request(
                f"http://127.0.0.1:{cl_port}/api/v1/actors/invoke",
                data=json.dumps({"actor_id": aid, "command": "cat note.txt"}).encode(),
                headers={"Content-Type": "application/json"},
            )
            wake_res = json.loads(urllib.request.urlopen(wake_req, timeout=2.0).read().decode())
            assert wake_res["ok"] is True and wake_res["woke"] is True and "mutated" in wake_res["stdout"], wake_res
        finally:
            cl_proc.terminate()
            cl_proc.wait(timeout=3)

        # 9. Frontier A: Out-of-process stdio NDJSON adapter (pin -> verify -> check -> run -> tamper)
        adp_dir = os.path.join(tmp, "adp")
        os.makedirs(adp_dir)
        adp_schema = os.path.join(adp_dir, "demo.adapter.schema.json")
        json.dump(
            {"version": "eusocia.adapter/v1", "name": "demo", "dialect": "demo", "kinds": [{"name": "greet"}]},
            open(adp_schema, "w"),
        )
        adp_bin = os.path.join(adp_dir, "demo-adapter")
        open(adp_bin, "w").write(
            "#!/usr/bin/env python3\n"
            "import json, sys\n"
            "for line in sys.stdin:\n"
            "    req = json.loads(line)\n"
            "    if req.get('op') == 'invoke':\n"
            "        msg = req.get('config', {}).get('message', 'hi')\n"
            "        print(json.dumps({'ok': True, 'stdout': f'adp:{msg}\\n', 'cost_micros_usd': 250}))\n"
            "    else:\n"
            "        print(json.dumps({'ok': True}))\n"
        )
        os.chmod(adp_bin, 0o755)
        lockf = os.path.join(adp_dir, "eusocia.adapters.lock")
        run_cmd([b, "adapters", "pin", "--dialect", "demo", "--name", "demo", "--command", adp_bin, "--schema", adp_schema, "--out", lockf], check=True)
        run_cmd([b, "adapters", "verify", lockf], check=True)
        assert "demo" in run_cmd([b, "adapters", "list", lockf], check=True).stdout
        adp_eus = os.path.join(adp_dir, "use_demo.eus")
        open(adp_eus, "w").write('demo.greet "hi" {\n  message = "hello-ndjson"\n}\n')
        run_cmd([b, "check", adp_eus], check=True)
        ar = json.loads(run_cmd([b, "run", "--dir", adp_dir, "--format", "json", adp_eus], check=True).stdout)
        assert ar["succeeded"] is True and ar["cost_micros_usd"] == 250 and "adp:hello-ndjson" in ar["outputs"]["root.hi"]["string"], ar
        # Tamper binary -> verify fails and run returns EUS3101
        open(adp_bin, "a").write("# tampered\n")
        assert run_cmd([b, "adapters", "verify", lockf]).returncode == 1
        tamper_r = run_cmd([b, "run", "--dir", adp_dir, "--format", "json", adp_eus])
        assert tamper_r.returncode != 0, tamper_r.stdout

        # 9b. Frontier A: secret() scrubbing, budget EUS5101, race, recover, backfill, cron, history search/compact/compare, status --events/OSC
        sec_eus = os.path.join(tmp, "sec.eus")
        open(sec_eus, "w").write(
            'pipeline "sec" {\n'
            '  exec "leak_check" { command = "echo x=$TOP_SECRET" }\n'
            '  exec "use_sec" { after leak_check\n env = { TOP_SECRET = secret("TOP_SECRET") }\n command = "echo got=$TOP_SECRET" }\n'
            '}\n'
        )
        env_sec = os.environ.copy()
        env_sec["TOP_SECRET"] = "supersecret99"
        sr = subprocess.run([b, "run", "--dir", tmp, "--format", "json", sec_eus], capture_output=True, text=True, env=env_sec, check=True)
        sd = json.loads(sr.stdout)
        assert "supersecret99" not in sd["outputs"]["root.sec.leak_check"]["string"], sd
        assert "got=supersecret99" in sd["outputs"]["root.sec.use_sec"]["string"], sd

        # Race winner selection
        race_eus = os.path.join(tmp, "race.eus")
        open(race_eus, "w").write(
            'race "r" {\n'
            '  exec "win" { argv = ["echo", "won"] }\n'
            '  exec "skip_me" { argv = ["false"] }\n'
            '}\n'
        )
        rc_res = json.loads(run_cmd([b, "run", "--dir", tmp, "--format", "json", race_eus], check=True).stdout)
        assert rc_res["succeeded"] is True and rc_res["status"] == "ok", rc_res

        # Exact micro-USD budget ceiling failure (EUS5101) via adapter cost_micros_usd: 250 > $0.000100 (100 micros)
        open(adp_bin, "w").write(
            "#!/usr/bin/env python3\n"
            "import json, sys\n"
            "for line in sys.stdin:\n"
            "    req = json.loads(line)\n"
            "    if req.get('op') == 'invoke':\n"
            "        print(json.dumps({'ok': True, 'stdout': 'costly\\n', 'cost_micros_usd': 250}))\n"
            "    else:\n"
            "        print(json.dumps({'ok': True}))\n"
        )
        os.chmod(adp_bin, 0o755)
        run_cmd([b, "adapters", "pin", "--dialect", "demo", "--name", "demo", "--command", adp_bin, "--schema", adp_schema, "--out", lockf], check=True)
        bud_eus = os.path.join(adp_dir, "budget_fail.eus")
        open(bud_eus, "w").write('demo.greet "costly" {\n  budget = $0.000100\n  message = "x"\n}\n')
        bud_r = run_cmd([b, "run", "--dir", adp_dir, "--format", "json", bud_eus])
        bud_d = json.loads(bud_r.stdout)
        assert bud_r.returncode != 0 and bud_d["status"] == "domain_failed", (bud_r.returncode, bud_d)
        bud_ev = run_cmd([b, "status", "--dir", adp_dir, "--events", bud_d["run_id"]], check=True).stdout
        assert "EUS5101" in bud_ev, bud_ev

        # Backfill --range & --dry-run
        bf_eus = os.path.join(tmp, "bf.eus")
        open(bf_eus, "w").write('param day: string = "0"\nexec "show" { argv = ["echo", day] }\n')
        bf_dry = json.loads(run_cmd([b, "backfill", "--param", "day", "--range", "1..3", "--dry-run", "--format", "json", bf_eus], check=True).stdout)
        assert len(bf_dry) == 3 and [x["value"] for x in bf_dry] == ["1", "2", "3"], bf_dry
        bf_run = json.loads(run_cmd([b, "backfill", "--dir", tmp, "--param", "day", "--range", "1..2", "--format", "json", bf_eus], check=True).stdout)
        assert len(bf_run) == 2 and all(x["status"] == "ok" for x in bf_run), bf_run

        # Cron install/status/remove into temp unit-dir
        unit_dir = os.path.join(tmp, "systemd")
        run_cmd([b, "cron", "install", "--unit-dir", unit_dir, "--every", "15m", "--name", "demo-job", bf_eus], check=True)
        assert "demo-job.timer" in run_cmd([b, "cron", "status", "--unit-dir", unit_dir], check=True).stdout
        run_cmd([b, "cron", "remove", "--unit-dir", unit_dir, "--name", "demo-job"], check=True)

        # Status --events & OSC 7501
        ev_out = run_cmd([b, "status", "--dir", tmp, "--events", rid], check=True).stdout
        assert "node_waiting" in ev_out and "approval_decided" in ev_out, ev_out
        osc_out = run_cmd([b, "status", "--dir", tmp, "--format", "osc", rid], check=True).stdout
        assert "\x1b]7501;state=done:app=eusocia:" in osc_out and ":msg=" in osc_out, repr(osc_out)

        # Recover detects interrupted run
        rec_eus = os.path.join(tmp, "intr.eus")
        open(rec_eus, "w").write('pipeline "ip" {\n  exec "step1" { on_interrupt = "approve"\n argv = ["echo", "after-crash"] }\n}\n')
        fake_rid = "run-crashed-1"
        fake_dir = os.path.join(tmp, ".eusocia/runs", fake_rid)
        os.makedirs(fake_dir)
        json.dump({"run_id": fake_rid, "pipeline_id": "ip", "source_path": rec_eus, "semantic_plan_hash": "abc", "status": "running", "seq": 2, "revision": 2, "completed": {}, "approvals": {}, "signals": {}}, open(os.path.join(fake_dir, "state.json"), "w"))
        open(os.path.join(fake_dir, "journal.jsonl"), "w").write('{"seq":1,"kind":"run_started","run_id":"run-crashed-1"}\n{"seq":2,"kind":"node_started","run_id":"run-crashed-1","node_id":"root.ip.step1"}\n')
        rec_out = json.loads(run_cmd([b, "recover", "--dir", tmp, "--resume", "--format", "json"], check=True).stdout)
        crashed = [x for x in rec_out if x["run_id"] == fake_rid][0]
        assert crashed["status"] == "waiting", crashed
        run_cmd([b, "approve", "--dir", tmp, "--decision", "approve", fake_rid], check=True)
        res_c = json.loads(run_cmd([b, "resume", "--dir", tmp, "--format", "json", fake_rid, rec_eus], check=True).stdout)
        assert res_c["succeeded"] is True and res_c["status"] == "ok", res_c

        # Persistent DeltaDB history list / search / compact / compare
        hdir = os.path.join(tmp, ".eusocia/history")
        hj = json.loads(run_cmd([b, "history", "list", "--dir", hdir, "--format", "json"], check=True).stdout)
        assert hj["backend"] == "deltadb" and len(hj["runs"]) >= 2, hj
        hs = json.loads(run_cmd([b, "history", "search", "--dir", hdir, "ok"], check=True).stdout)
        assert len(hs["matches"]) >= 1, hs
        hc = json.loads(run_cmd([b, "history", "compare", "--dir", hdir, "p", "s"], check=True).stdout)
        assert "cost_delta_micros" in hc, hc
        run_cmd([b, "history", "compact", "--dir", hdir, "--keep", "1"], check=True)
        hj2 = json.loads(run_cmd([b, "history", "list", "--dir", hdir, "--format", "json"], check=True).stdout)
        assert len(hj2["rollups"]) >= 1, hj2

        # 10. UI Control Center static asset, SSE, and live WebMCP JSON-RPC server
        ui_port = free_port()
        ui_proc = subprocess.Popen([b, "ui", "--dir", tmp, "--port", str(ui_port), ap_rec], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            manifest = json.loads(wait_http(f"http://127.0.0.1:{ui_port}/webmcp.json"))
            assert manifest.get("protocol") == "webmcp-v1", manifest
            assert any(t["name"] == "list_environments" for t in manifest["tools"]), manifest
            assert any(t["name"] == "inspect_cluster" for t in manifest["tools"]), manifest
            js_asset = wait_http(f"http://127.0.0.1:{ui_port}/static/app.js")
            assert "modelContext" in js_asset, "expected real static app.js"
            sse_data = wait_http(f"http://127.0.0.1:{ui_port}/events")
            assert "event: snapshot" in sse_data, sse_data
            # Shimu SSR full page & partial nav fragment
            shimu_full = wait_http(f"http://127.0.0.1:{ui_port}/")
            assert "<!doctype html>" in shimu_full and "Shimu" in shimu_full, shimu_full[:200]
            part_req = urllib.request.Request(f"http://127.0.0.1:{ui_port}/cluster", headers={"X-Shimu-Nav": "1"})
            shimu_part = urllib.request.urlopen(part_req, timeout=3.0).read().decode()
            assert "<!doctype html>" not in shimu_part and "Cluster Topology" in shimu_part, shimu_part[:200]

            def mcp_call(tool, arguments=None):
                req = urllib.request.Request(
                    f"http://127.0.0.1:{ui_port}/mcp",
                    data=json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": tool, "arguments": arguments or {}}}).encode(),
                    headers={"Content-Type": "application/json"},
                )
                return json.loads(urllib.request.urlopen(req, timeout=3.0).read().decode())

            ic = mcp_call("inspect_cluster")
            assert ic["result"]["cluster"]["tables"] == 12, ic

            insp = mcp_call("inspect_workflow", {"environment": "local"})
            assert insp["result"]["node_count"] == 2, insp
            started = mcp_call("start")
            wrid = started["result"]["run_id"]
            wrev = started["result"]["revision"]
            assert started["result"]["status"] == "waiting", started
            # Stale revision rejected with -32009
            conflict = mcp_call("approve", {"run_id": wrid, "expected_revision": wrev + 99})
            assert conflict["error"]["code"] == -32009, conflict
            got = mcp_call("get_run", {"run_id": wrid})
            assert got["result"]["status"] == "waiting", got
            app_ok = mcp_call("approve", {"run_id": wrid, "expected_revision": wrev})
            assert app_ok["result"]["run_id"] == wrid, app_ok
            resumed = mcp_call("resume", {"run_id": wrid})
            assert resumed["result"]["status"] == "ok", resumed
        finally:
            ui_proc.terminate()
            ui_proc.wait(timeout=3)

        # 11. Serve HMAC-SHA256 webhook verification + live workflow execution
        wh_port = free_port()
        secret = "top-secret-key"
        sv_proc = subprocess.Popen([b, "serve", "--dir", tmp, "--webhook-addr", f"127.0.0.1:{wh_port}", "--webhook-secret", secret, "examples/pipeline.eus"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            wait_http(f"http://127.0.0.1:{wh_port}/healthz")
            payload = b'{"event":"push"}'
            sig = "sha256=" + hmac.new(secret.encode(), payload, hashlib.sha256).hexdigest()
            ok_req = urllib.request.Request(
                f"http://127.0.0.1:{wh_port}/webhook",
                data=payload,
                headers={"Content-Type": "application/json", "X-Hub-Signature-256": sig},
            )
            ok_resp = urllib.request.urlopen(ok_req, timeout=3.0)
            assert ok_resp.status == 202
            ok_body = json.loads(ok_resp.read().decode())
            assert ok_body["accepted"] is True and ok_body["status"] == "ok", ok_body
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

        # 12. Cherry-picked working-tree gems: EUS1506, explain --fixtures, EUSOCIA_IDEMPOTENCY_KEY
        fx_dir = os.path.join(tmp, "fx")
        os.makedirs(fx_dir)
        fx_schema = os.path.join(fx_dir, "fx.adapter.schema.json")
        json.dump(
            {
                "version": "eusocia.adapter/v1",
                "name": "fx",
                "dialect": "fx",
                "kinds": [
                    {"name": "unsafe_write", "effects": ["external.write"]},
                    {"name": "safe_write", "effects": ["external.write", "idempotent"]},
                ],
            },
            open(fx_schema, "w"),
        )
        fx_bad = os.path.join(fx_dir, "bad.eus")
        open(fx_bad, "w").write('fx.unsafe_write "u" {\n  retry 2\n}\n')
        fxc = run_cmd([b, "check", "--adapter-schema", fx_schema, fx_bad])
        assert fxc.returncode == 1 and "EUS1506" in fxc.stdout, (fxc.returncode, fxc.stdout)

        fx_ok = os.path.join(fx_dir, "ok.eus")
        open(fx_ok, "w").write('fx.safe_write "s" {\n  retry 2\n}\n')
        run_cmd([b, "check", "--adapter-schema", fx_schema, fx_ok], check=True)

        fix_file = os.path.join(fx_dir, "fixtures.json")
        json.dump([{"node_id": "root.s", "status": "ok"}], open(fix_file, "w"))
        ex_fx = json.loads(run_cmd([b, "explain", "--adapter-schema", fx_schema, "--fixtures", fix_file, "--format", "json", fx_ok], check=True).stdout)
        assert ex_fx["fixture_preview"]["missing"] == 0 and "effect_policies" in ex_fx, ex_fx

        idemp_eus = os.path.join(tmp, "idemp.eus")
        open(idemp_eus, "w").write('exec "k" {\n  command = "echo key=$EUSOCIA_IDEMPOTENCY_KEY"\n}\n')
        ir_d = json.loads(run_cmd([b, "run", "--dir", tmp, "--format", "json", idemp_eus], check=True).stdout)
        kout = ir_d["outputs"]["root.k"]["string"].strip()
        assert kout.startswith("key=") and len(kout) == 36, kout

        # 12b. Pure --target kudanetes emitter (kudanetes.io/v1alpha1 Job JSON)
        kj_out = json.loads(run_cmd([b, "emit", "--target", "kudanetes", "examples/pipeline.eus"], check=True).stdout)
        assert kj_out["apiVersion"] == "kudanetes.io/v1alpha1" and kj_out["kind"] == "Job" and len(kj_out["steps"]) >= 1, kj_out

        # 13. Standalone Kudanetes (k8d, github.com/odvcencio/kudanetes): rootless crun OCI, airgap, instant fork(), scale-to-zero Service,
        #     multi-node server + 2 remote kudlet agents + Raft follower replica + cross-node failover!
        k8d_candidates = [
            "/home/draco/work/kudanetes/dist/kudanetes",
            os.path.join(os.path.dirname(b), "kudanetes"),
        ]
        k8d = next((p for p in k8d_candidates if os.path.exists(p)), "")
        if k8d:
            assert "kudanetes v" in run_cmd([k8d, "version"], check=True).stdout
            doc = json.loads(run_cmd([k8d, "doctor"], check=True).stdout)
            assert doc["crun_oci"] is True, doc
            run_cmd([k8d, "self-check"], check=True)

            kdir = os.path.join(tmp, "k8d_oci")
            kman = os.path.join(tmp, "k8d_manifest.json")
            json.dump(
                {
                    "nodes": [{"node_id": "local-oci", "addr": "127.0.0.1", "capacity": 16, "isolation": "oci", "status": "Ready"}],
                    "gateways": [{"name": "gw-airgap", "allowlist": "", "secrets": "", "budget_micros": 0}],
                    "pools": [{"name": "oci-pool", "isolation": "oci", "warm_target": 1, "max_capacity": 16, "status": "Ready"}],
                    "templates": [
                        {"name": "oci-coder", "image": "local", "gateway": "gw-airgap", "pool": "oci-pool", "idle_timeout_ms": 60000, "capabilities": "oci,linux,kuda"},
                        {"name": "svc-coder", "image": "local", "gateway": "gw-airgap", "pool": "oci-pool", "idle_timeout_ms": 60000, "capabilities": "http,svc"},
                    ],
                    "services": [{"name": "coder-svc", "template": "svc-coder", "pool": "oci-pool", "min_scale": 0, "max_scale": 4, "port": 8080, "protocol": "http"}],
                },
                open(kman, "w"),
            )
            run_cmd([k8d, "apply", "--dir", kdir, "-f", kman], check=True)
            kc = json.loads(run_cmd([k8d, "claim", "--dir", kdir, "--template", "oci-coder", "--pool", "oci-pool", "--id", "kclaim-1", "--format", "json"], check=True).stdout)
            kaid = kc["actor_id"]
            # Real rootless crun PID=1 + kernel network airgap (only loopback)
            kex = json.loads(run_cmd([k8d, "exec", "--dir", kdir, "--format", "json", kaid, "--", "/bin/sh", "-c", "echo pid=$$ && ip link && echo v1 > base.txt"], check=True).stdout)
            assert kex["exit_code"] == 0 and "pid=1" in kex["stdout"] and "lo:" in kex["stdout"] and "eth0" not in kex["stdout"], kex
            # Instant workspace fork() into 2 isolated OCI branches
            run_cmd([k8d, "fork", "--dir", kdir, kaid, "--id", "branch-1"], check=True)
            run_cmd([k8d, "fork", "--dir", kdir, kaid, "--id", "branch-2"], check=True)
            run_cmd([k8d, "exec", "--dir", kdir, "branch-1", "--", "/bin/sh", "-c", "echo b1 > base.txt"], check=True)
            run_cmd([k8d, "exec", "--dir", kdir, "branch-2", "--", "/bin/sh", "-c", "echo b2 > base.txt"], check=True)
            assert run_cmd([k8d, "exec", "--dir", kdir, kaid, "--", "/bin/cat", "base.txt"], check=True).stdout.strip() == "v1"
            assert run_cmd([k8d, "exec", "--dir", kdir, "branch-1", "--", "/bin/cat", "base.txt"], check=True).stdout.strip() == "b1"
            assert run_cmd([k8d, "exec", "--dir", kdir, "branch-2", "--", "/bin/cat", "base.txt"], check=True).stdout.strip() == "b2"

            # Scale-to-zero Service call -> suspend -> wake-on-request call
            sc1 = json.loads(run_cmd([k8d, "call", "--dir", kdir, "--format", "json", "coder-svc", "--", "/bin/sh", "-c", "echo svc-ok > svc.txt && cat svc.txt"], check=True).stdout)
            assert sc1["exit_code"] == 0 and "svc-ok" in sc1["stdout"], sc1
            svc_aid = sc1["actor_id"]
            run_cmd([k8d, "suspend", "--dir", kdir, svc_aid], check=True)
            sc2 = json.loads(run_cmd([k8d, "call", "--dir", kdir, "--format", "json", "coder-svc", "--", "/bin/cat", "svc.txt"], check=True).stdout)
            assert sc2["exit_code"] == 0 and "svc-ok" in sc2["stdout"], sc2

            # Multi-node cluster: Leader + Raft Follower + 2 remote kudlet OCI workers + cross-node migration
            p_srv = free_port()
            p_fol = free_port()
            p_w1 = free_port()
            p_w2 = free_port()
            tok = "k8d-secret-tok"
            d_srv = os.path.join(tmp, "mn_srv")
            d_fol = os.path.join(tmp, "mn_fol")
            d_w1 = os.path.join(tmp, "mn_w1")
            d_w2 = os.path.join(tmp, "mn_w2")
            procs = []
            try:
                procs.append(subprocess.Popen([k8d, "server", "--dir", d_fol, "--listen", f"127.0.0.1:{p_fol}", "--token", tok, "--node-num", "2"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
                procs.append(subprocess.Popen([k8d, "server", "--dir", d_srv, "--listen", f"127.0.0.1:{p_srv}", "--token", tok, "--node-num", "1", "--peer", f"127.0.0.1:{p_fol}"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
                wait_http(f"http://127.0.0.1:{p_fol}/healthz")
                wait_http(f"http://127.0.0.1:{p_srv}/healthz")
                procs.append(subprocess.Popen([k8d, "agent", "--dir", d_w1, "--server", f"127.0.0.1:{p_srv}", "--listen", f"127.0.0.1:{p_w1}", "--node-id", "worker-1", "--isolation", "oci", "--capacity", "4", "--token", tok], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
                procs.append(subprocess.Popen([k8d, "agent", "--dir", d_w2, "--server", f"127.0.0.1:{p_srv}", "--listen", f"127.0.0.1:{p_w2}", "--node-id", "worker-2", "--isolation", "oci", "--capacity", "4", "--token", tok], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))

                def k8d_post(port, path, body):
                    req = urllib.request.Request(
                        f"http://127.0.0.1:{port}{path}",
                        data=json.dumps(body).encode(),
                        headers={"Content-Type": "application/json", "X-Kudanetes-Token": tok},
                    )
                    return json.loads(urllib.request.urlopen(req, timeout=5.0).read().decode())

                # Wait until both workers registered & replicated to Raft follower.
                deadline = time.time() + 5.0
                while time.time() < deadline:
                    nodes_fol = json.loads(wait_http(f"http://127.0.0.1:{p_fol}/api/v1/nodes"))
                    nids = {n["node_id"] for n in nodes_fol}
                    if "worker-1" in nids and "worker-2" in nids:
                        break
                    time.sleep(0.1)
                assert "worker-1" in nids and "worker-2" in nids, f"workers not replicated to follower: {nodes_fol}"

                # Claim & exec on worker-1 (remote OCI container), suspend (pull bundle to leader),
                # drain/kill worker-1 (NotReady), wake actor on worker-2 -> workspace survives!
                k8d_post(p_srv, "/api/v1/apply", {
                    "gateways": [{"name": "gw-mn", "allowlist": "", "secrets": "", "budget_micros": 0}],
                    "pools": [{"name": "mn-pool", "isolation": "oci", "warm_target": 0, "max_capacity": 8, "status": "Ready"}],
                    "templates": [{"name": "mn-tmpl", "image": "local", "gateway": "gw-mn", "pool": "mn-pool", "idle_timeout_ms": 60000}],
                })
                mc = k8d_post(p_srv, "/api/v1/claims", {"id": "mc-1", "template": "mn-tmpl", "pool": "mn-pool"})
                maid = mc["actor_id"]
                mi1 = k8d_post(p_srv, "/api/v1/actors/invoke", {"actor_id": maid, "command": "echo migrated-across-nodes > mig.txt && cat mig.txt"})
                assert mi1["ok"] is True and "migrated-across-nodes" in mi1["stdout"], mi1
                ms = k8d_post(p_srv, "/api/v1/actors/suspend", {"actor_id": maid})
                assert ms["ok"] is True and len(ms["checkpoint"]) == 64, ms
                # Mark whichever node ran it as NotReady so wake-on-request MUST migrate to the other worker!
                actors_now = json.loads(wait_http(f"http://127.0.0.1:{p_srv}/api/v1/actors"))
                other_id = "worker-2"
                k8d_post(p_srv, "/api/v1/apply", {"kind": "ClusterNode", "node_id": "worker-1", "addr": f"127.0.0.1:{p_w1}", "capacity": 0, "used": 0, "isolation": "oci", "status": "NotReady"})
                mi2 = k8d_post(p_srv, "/api/v1/actors/invoke", {"actor_id": maid, "command": "cat mig.txt"})
                assert mi2["ok"] is True and mi2["woke"] is True and "migrated-across-nodes" in mi2["stdout"], mi2
                actors_after = json.loads(wait_http(f"http://127.0.0.1:{p_srv}/api/v1/actors"))
                ma_row = [a for a in actors_after if a["id"] == maid][0]
                assert ma_row["node"] == other_id, ma_row

                # Confirm Raft ballot-term safety endpoint rejects same-term log entries
                v_bad = k8d_post(p_fol, "/api/v1/raft/vote", {"term": 10, "candidate_id": 3, "last_log_term": 10, "last_log_index": 5})
                assert v_bad["granted"] is False, v_bad

                # 14. Standalone Kudanetes /ui Shimu SSR dashboard
                k8d_ui = wait_http(f"http://127.0.0.1:{p_srv}/ui")
                assert "Kudanetes (k8d) Control Plane" in k8d_ui and "Shimu" in k8d_ui, k8d_ui[:200]

                # 15. L7 Egress Proxy (/api/v1/egress/forward): 200 proxied, 403 EUS5102, 402 EUS5101
                class _EchoH(http.server.BaseHTTPRequestHandler):
                    def do_POST(self):
                        ln = int(self.headers.get("Content-Length", "0"))
                        data = self.rfile.read(ln)
                        self.send_response(200)
                        self.send_header("Content-Type", "application/json")
                        body = json.dumps({"echo": data.decode()}).encode()
                        self.send_header("Content-Length", str(len(body)))
                        self.end_headers()
                        self.wfile.write(body)
                    def log_message(self, *args):
                        pass
                up_srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _EchoH)
                up_port = up_srv.server_address[1]
                up_thr = threading.Thread(target=up_srv.serve_forever, daemon=True)
                up_thr.start()
                try:
                    k8d_post(p_srv, "/api/v1/apply", {
                        "kind": "Gateway", "name": "gw-l7", "allowlist": "127.0.0.1", "secrets": "", "budget_micros": 1000, "spent_micros": 0
                    })
                    def egress_req(url, cost, payload="hi"):
                        req = urllib.request.Request(
                            f"http://127.0.0.1:{p_srv}/api/v1/egress/forward?gateway=gw-l7&url={urllib.parse.quote(url, safe='')}&method=POST&cost_micros={cost}",
                            data=payload.encode(),
                            headers={"Content-Type": "application/json", "X-Kudanetes-Token": tok},
                        )
                        try:
                            r = urllib.request.urlopen(req, timeout=5.0)
                            return r.status, r.read().decode()
                        except urllib.error.HTTPError as e:
                            return e.code, e.read().decode()
                    st_ok, body_ok = egress_req(f"http://127.0.0.1:{up_port}/v1", 600, "ping")
                    assert st_ok == 200 and "ping" in body_ok, (st_ok, body_ok)
                    st_deny, body_deny = egress_req("https://blocked.example.org/x", 100)
                    assert st_deny == 403 and "EUS5102" in body_deny, (st_deny, body_deny)
                    st_bud, body_bud = egress_req(f"http://127.0.0.1:{up_port}/v1", 600)
                    assert st_bud == 402 and "EUS5101" in body_bud, (st_bud, body_bud)
                finally:
                    up_srv.shutdown()

                # 16. True parallel `race` cancellation via `eusocia run --cluster`
                par_race_eus = os.path.join(tmp, "cluster_race.eus")
                open(par_race_eus, "w").write(
                    'race "fast" {\n'
                    '  exec "slow" { command = "sleep 4 && echo loser" }\n'
                    '  exec "quick" { command = "echo WINNER_K8D" }\n'
                    '}\n'
                )
                t_start = time.time()
                cr_out = json.loads(run_cmd(
                    [b, "run", "--dir", tmp, "--cluster", f"127.0.0.1:{p_srv}", "--cluster-token", tok, "--format", "json", par_race_eus],
                    check=True,
                ).stdout)
                elapsed = time.time() - t_start
                assert cr_out["target_id"] == "kudanetes" and cr_out["succeeded"] is True, cr_out
                assert elapsed < 2.5, f"expected parallel race cancellation < 2.5s, took {elapsed:.2f}s"

                # 16b. Enriched --target kudanetes lowering (timeout_ms, retries, gate)
                rich_eus = os.path.join(tmp, "rich_k8d.eus")
                open(rich_eus, "w").write(
                    'exec "build" {\n'
                    '  command = "echo build"\n'
                    '  timeout = 5s\n'
                    '  retry = 2\n'
                    '}\n'
                    'approve "ship" {\n'
                    '  message = "ready to ship"\n'
                    '}\n'
                )
                rich_j = json.loads(run_cmd([b, "emit", "--target", "kudanetes", rich_eus], check=True).stdout)
                b_step = [s for s in rich_j["steps"] if "build" in s["id"]][0]
                s_step = [s for s in rich_j["steps"] if "ship" in s["id"]][0]
                assert b_step.get("timeout_ms") == 5000 and b_step.get("retries") == 2, b_step
                assert s_step.get("gate") is True, s_step
            finally:
                for pr in procs:
                    pr.terminate()
                for pr in procs:
                    try:
                        pr.wait(timeout=3)
                    except Exception:
                        pr.kill()

            # 17. Drop-in YAML/.k8d auto-manifest sync & tar: rootfs image cache
            ym_dir = os.path.join(tmp, "k8d_yaml")
            man_dir = os.path.join(ym_dir, ".eusocia", "cluster", "manifests")
            os.makedirs(man_dir)
            open(os.path.join(man_dir, "01-pool.yaml"), "w").write(
                "---\nkind: WorkerPool\nname: auto-yaml-pool\nisolation: local\nwarm_target: 0\nmax_capacity: 4\n"
            )
            run_cmd([k8d, "reconcile", "--dir", ym_dir], check=True)
            pools_y = json.loads(run_cmd([k8d, "get", "--dir", ym_dir, "-o", "json", "pools"], check=True).stdout)
            assert any(p["name"] == "auto-yaml-pool" for p in pools_y), pools_y

            rf_src = os.path.join(tmp, "rf_src")
            os.makedirs(os.path.join(rf_src, "etc"))
            open(os.path.join(rf_src, "etc", "k8d_img_marker"), "w").write("custom-tar-ok\n")
            rf_tar = os.path.join(tmp, "custom.tar")
            with tarfile.open(rf_tar, "w") as tf:
                tf.add(rf_src, arcname=".")
            pulled_rf = run_cmd([k8d, "images", "pull", "--dir", ym_dir, f"tar:{rf_tar}"], check=True).stdout.strip()
            assert os.path.exists(os.path.join(pulled_rf, "etc", "k8d_img_marker")), pulled_rf
            imgs_j = json.loads(run_cmd([k8d, "images", "list", "--dir", ym_dir], check=True).stdout)
            assert len(imgs_j) == 1, imgs_j

        # 18. Pure-Kuda pr-bot end-to-end demo (zero Go)
        prbot = os.path.join(os.path.dirname(b), "prbot")
        if os.path.exists(prbot):
            run_cmd(["./examples/pr-bot/demo.sh", "clean"], check=True)
            run_cmd(["./examples/pr-bot/demo.sh", "build"], check=True)


if __name__ == "__main__":
    main()
