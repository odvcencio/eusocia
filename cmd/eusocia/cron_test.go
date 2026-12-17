package main

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCronCadence(t *testing.T) {
	for _, p := range [][2]string{{"0s", ""}, {"1.2s", ""}, {"", ""}, {"1h", "hourly"}, {"", "hourly\nUnit=other.service"}} {
		if _, err := cadence(p[0], p[1]); err == nil {
			t.Errorf("accepted %#v", p)
		}
	}
	got, err := cadence("15m", "")
	if err != nil || got != "OnActiveSec=900s\nOnUnitInactiveSec=900s" {
		t.Fatalf("%q: %v", got, err)
	}
}

func TestCronUnitEscaping(t *testing.T) {
	s, err := cronService("/bin/eusocia", "/tmp/a b", "/tmp/a b/100%-$X.eus", nil)
	if err != nil || !strings.Contains(s, `-- "/tmp/a b/100%%-$$X.eus"`) {
		t.Fatalf("%q, %v", s, err)
	}
	if _, err := cronService("ok", "bad\n[Unit]", "ok", nil); err == nil {
		t.Fatal("accepted multiline path")
	}
}

func TestCronLifecycle(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd user timers are Linux only")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("PATH", dir)
	t.Setenv("OPENAI_API_KEY", "do-not-export")
	if err := os.WriteFile("systemctl", []byte("#!/bin/sh\necho \"$*\" >> calls\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("job.eus", []byte("exec \"job\" {\n argv = [\"true\"]\n}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	install := []string{"cron", "install", "--name", "sample", "--every", "20m", "--now", "job.eus"}
	for _, args := range [][]string{install, install, {"cron", "pause", "sample"}, {"cron", "resume", "sample"}, {"cron", "status", "sample"}} {
		if code := run(args, io.Discard, os.Stderr); code != 0 {
			t.Fatalf("failed %q", args)
		}
	}
	service := filepath.Join(dir, "systemd", "user", "eusocia-sample.service")
	b, err := os.ReadFile(service)
	if err != nil || strings.Contains(string(b), "do-not-export") {
		t.Fatalf("service file: %v", err)
	}
	if code := run([]string{"cron", "remove", "sample"}, nil, nil); code != 0 {
		t.Fatal("remove failed")
	}
	if _, err = os.Stat(service); !os.IsNotExist(err) {
		t.Fatal("unit remained")
	}
	if err = os.WriteFile(service, []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	if run(install, nil, nil) == 0 || run([]string{"cron", "remove", "sample"}, nil, nil) == 0 {
		t.Fatal("unmanaged service overwritten")
	}
	calls, _ := os.ReadFile("calls")
	for _, text := range []string{"enable --now eusocia-sample.timer", "start --no-block eusocia-sample.service", "disable --now eusocia-sample.timer"} {
		if !strings.Contains(string(calls), text) {
			t.Errorf("missing %s", text)
		}
	}
}
