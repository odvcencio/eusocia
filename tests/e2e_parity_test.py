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

        # 8. DeltaDB cluster self-check & status (8 tables)
        run_cmd([b, "cluster", "self-check"], check=True)
        cs = json.loads(run_cmd([b, "cluster", "status"], check=True).stdout)
        assert cs["ready"] is True and cs["tables"] == 8, cs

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
        assert "\x1b]7501;state=ok;" in osc_out, repr(osc_out)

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
            assert any(t["name"] == "list_environments" for t in manifest["tools"]), manifest
            js_asset = wait_http(f"http://127.0.0.1:{ui_port}/static/app.js")
            assert "modelContext" in js_asset, "expected real static app.js"
            sse_data = wait_http(f"http://127.0.0.1:{ui_port}/events")
            assert "event: snapshot" in sse_data, sse_data

            def mcp_call(tool, arguments=None):
                req = urllib.request.Request(
                    f"http://127.0.0.1:{ui_port}/mcp",
                    data=json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": tool, "arguments": arguments or {}}}).encode(),
                    headers={"Content-Type": "application/json"},
                )
                return json.loads(urllib.request.urlopen(req, timeout=3.0).read().decode())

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

    print("ALL E2E & PARITY TESTS PASSED")


if __name__ == "__main__":
    main()
