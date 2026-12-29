package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/internal/explain"
)

func TestExplainFixturePreview(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	write := func(file, data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	adapter := filepath.Join(dir, "send")
	write(adapter, "#!/bin/sh\ntouch adapter-started\nexit 1\n")
	pin, err := stdio.SHA256File(adapter)
	if err != nil {
		t.Fatal(err)
	}
	write("adapter.schema.json", `{"version":"eusocia.adapter/v1","name":"fake","dialect":"fk",
        "kinds":[{"name":"post","effects":["external.write","network"],"outputs":[{"name":"ticket","type":"string"}]}]}`)
	write("eusocia.adapters.lock", fmt.Sprintf(`{"version":"eusocia.adapter/v1","adapters":[{"name":"fake","dialect":"fk","command":%q,"sha256":%q,"schema":"adapter.schema.json"}]}`, adapter, pin))
	write("demo.eus", `use fk
pipeline "demo" {
    shell "build" { command = "touch shell-started" cache = true }
    fk.post "send" { after build }
}`)
	const build = `{"node_id":"root.demo.build","effects":["execute"],"status":"ok","outputs":["stdout"]}`
	const send = `{"node_id":"root.demo.send","effects":["network","external.write"],"status":"domain_failed","outputs":["ticket"]}`
	preview := func(metadata, format string) (string, string, int) {
		write("fixtures.json", metadata)
		return runCmd(t, "explain", "--fixtures", "fixtures.json", "--format", format, "demo.eus")
	}
	out, stderr, code := preview("["+send+","+build+"]", "json")
	if code != exitOK {
		t.Fatalf("preview: %d %s", code, stderr)
	}
	var report explain.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	p := report.FixturePreview
	if p == nil || p.Missing != 0 || len(p.Steps) != 2 || p.Steps[0].NodeID != "root.demo.build" || p.Steps[1].Status != "domain_failed" || strings.Join(p.Steps[1].Outputs, ",") != "ticket" {
		t.Fatalf("wrong fixture preview: %s", out)
	}
	out, stderr, code = preview("["+build+"]", "text")
	if code != exitError || !strings.Contains(out, "1 missing") || !strings.Contains(out, "root.demo.send  effects=[external.write network]  fixture=missing") {
		t.Fatalf("missing fixture: %d %s %s", code, out, stderr)
	}
	for name, input := range map[string]string{
		"duplicate status": strings.Replace(build, `"status":"ok"`, `"status":"infra_error","status":"ok"`, 1),
		"wrong ID":         strings.Replace(build, "root.demo.build", "build", 1),
		"unknown field":    strings.Replace(build, "outputs", "outpt", 1),
		"status typo":      strings.Replace(build, "ok", "okk", 1),
		"unknown output":   strings.Replace(build, "stdout", "stdoutt", 1),
		"stale effects":    strings.Replace(build, "execute", "pure", 1),
		"duplicate node":   build + "," + build,
		"trailing data":    build + "],[",
		"oversize":         strings.Repeat(" ", 1<<20),
	} {
		t.Run(name, func(t *testing.T) {
			out, stderr, code := preview("["+input+"]", "json")
			if code != exitError || stderr == "" || out != "" {
				t.Fatalf("invalid metadata accepted: code=%d out=%q stderr=%q", code, out, stderr)
			}
		})
	}
	for _, name := range []string{"adapter-started", "shell-started", ".eusocia"} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Errorf("preview touched %s", name)
		}
	}
}
