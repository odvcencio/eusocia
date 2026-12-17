package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/target/local"
)

const cronHelp = `eusocia cron install --name NAME (--every 30m | --calendar hourly) [--now] recipe.eus
eusocia cron status|run|pause|resume|remove NAME
Linux user timers run one instance at a time, in the installation directory.
`
const cronMarker = "# Managed by eusocia cron\n"

func cmdCron(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, cronHelp)
		return exitOK
	}
	if runtime.GOOS != "linux" {
		return failError(errOut, "cron", errors.New("requires Linux with systemd user timers"))
	}
	action := args[0]
	pf, err := parseFlags(args[1:], []flagSpec{{name: "name", hasValue: true}, {name: "every", hasValue: true}, {name: "calendar", hasValue: true}, {name: "now"}})
	if err != nil {
		return usageError(errOut, "cron", err)
	}
	if pf.helpRequested() {
		fmt.Fprint(out, cronHelp)
		return exitOK
	}
	if len(pf.positionals) != 1 {
		return usageError(errOut, "cron", errors.New(cronHelp))
	}
	name := pf.positionals[0]
	if action == "install" {
		name = pf.get("name")
	} else if pf.get("name") != "" || pf.get("every") != "" || pf.get("calendar") != "" || pf.boolean("now") {
		return usageError(errOut, "cron", errors.New(cronHelp))
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,53}$`).MatchString(name) {
		return usageError(errOut, "cron", errors.New("expected an alphanumeric job name with optional - or _"))
	}
	root, err := os.UserConfigDir()
	if err != nil {
		return failError(errOut, "cron", err)
	}
	job := cronJob{dir: filepath.Join(root, "systemd", "user"), base: "eusocia-" + name, output: out}
	if action == "install" {
		file, err := filepath.Abs(pf.positionals[0])
		if err != nil {
			return failError(errOut, "cron", err)
		}
		ir, diags, err := compile.File(file, compile.Options{TargetName: local.TargetID})
		if err != nil {
			return failError(errOut, "cron", err)
		}
		if ir == nil || eusocia.HasErrors(diags) {
			printDiagnostics(errOut, diags)
			return exitError
		}
		if err = job.install(file, pf.get("every"), pf.get("calendar"), pf.boolean("now")); err != nil {
			return failError(errOut, "cron", err)
		}
	} else if err = job.control(action); err != nil {
		return failError(errOut, "cron", err)
	}
	return exitOK
}

type cronJob struct {
	dir, base string
	output    io.Writer
}

func (j cronJob) systemctl(args ...string) error {
	cmd := exec.Command("systemctl", append([]string{"--user", "--no-pager"}, args...)...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w %s", args[0], err, strings.TrimSpace(string(b)))
	}
	_, err = j.output.Write(b)
	return err
}

func cadence(every, calendar string) (string, error) {
	if (every == "") == (calendar == "") {
		return "", errors.New("choose exactly one of --every or --calendar")
	}
	if every != "" {
		d, err := time.ParseDuration(every)
		if err != nil || d < time.Second || d%time.Second != 0 {
			return "", errors.New("--every needs a positive whole number of seconds, for example 30m")
		}
		return fmt.Sprintf("OnActiveSec=%ds\nOnUnitInactiveSec=%ds", d/time.Second, d/time.Second), nil
	}
	if strings.ContainsAny(calendar, "\n\r\x00%\\") || strings.HasPrefix(calendar, "-") {
		return "", errors.New("invalid calendar expression")
	}
	if err := exec.Command("systemd-analyze", "calendar", "--", calendar).Run(); err != nil {
		return "", fmt.Errorf("invalid systemd calendar %q: %w", calendar, err)
	}
	return "OnCalendar=" + calendar + "\nPersistent=true", nil
}

// Never copy the shell environment into unit files. Retain explicit executable
// paths and build directories so a timer can find the same local tools.
func cronService(bin, wd, file string, env []string) (string, error) {
	for _, v := range append([]string{bin, wd, file}, env...) {
		if strings.ContainsAny(v, "\r\n\x00\\\"") {
			return "", errors.New("unsupported character in scheduled path")
		}
	}
	esc := func(s string) string { return strings.ReplaceAll(s, "%", "%%") }
	arg := func(s string) string { return `"` + strings.ReplaceAll(esc(s), "$", "$$") + `"` }
	var b strings.Builder
	b.WriteString(cronMarker + "[Unit]\nDescription=Eusocia recipe\n\n[Service]\nType=oneshot\nUMask=0077\n")
	fmt.Fprintf(&b, "WorkingDirectory=%s\n", esc(wd))
	for _, v := range env {
		fmt.Fprintf(&b, "Environment=\"%s\"\n", esc(v))
	}
	fmt.Fprintf(&b, "ExecStart=%s run --no-cache -- %s\n", arg(bin), arg(file))
	return b.String(), nil
}

func (j cronJob) install(file, every, calendar string, now bool) error {
	timing, err := cadence(every, calendar)
	if err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	paths := []string{filepath.Dir(bin)}
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(p) {
			paths = append(paths, p)
		}
	}
	env := []string{"PATH=" + strings.Join(paths, ":")}
	for _, k := range []string{"TMPDIR", "GOTMPDIR", "GOCACHE", "GOMODCACHE"} {
		if v := os.Getenv(k); filepath.IsAbs(v) {
			env = append(env, k+"="+v)
		}
	}
	service, err := cronService(bin, wd, file, env)
	if err != nil {
		return err
	}
	timer := cronMarker + "[Unit]\nDescription=Eusocia schedule\n\n[Timer]\n" + timing + "\nAccuracySec=1s\n\n[Install]\nWantedBy=timers.target\n"
	if err := os.MkdirAll(j.dir, 0700); err != nil {
		return err
	}
	units := []struct{ ext, body string }{{".service", service}, {".timer", timer}}
	for _, unit := range units {
		path := filepath.Join(j.dir, j.base+unit.ext)
		if st, e := os.Lstat(path); e == nil && !st.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular unit %s", path)
		}
		if b, e := os.ReadFile(path); e == nil {
			if string(b) != unit.body {
				return fmt.Errorf("refusing to replace %s, choose a fresh job name", path)
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	for _, unit := range units {
		path := filepath.Join(j.dir, j.base+unit.ext)
		if _, e := os.Lstat(path); e == nil {
			continue
		}
		f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		_, e = f.WriteString(unit.body)
		if closeErr := f.Close(); e == nil {
			e = closeErr
		}
		if e != nil {
			return e
		}
	}
	if err = j.systemctl("daemon-reload"); err != nil {
		return err
	}
	if err = j.control("resume"); err != nil {
		return err
	}
	if now {
		return j.control("run")
	}
	return j.control("status")
}

func (j cronJob) control(action string) error {
	service, timer := j.base+".service", j.base+".timer"
	for _, name := range []string{service, timer} {
		path := filepath.Join(j.dir, name)
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("not a regular unit: %s", path)
		}
		b, err := os.ReadFile(path)
		if err != nil || !bytes.HasPrefix(b, []byte(cronMarker)) {
			return fmt.Errorf("unmanaged unit %s", path)
		}
	}
	switch action {
	case "resume":
		return j.systemctl("enable", "--now", timer)
	case "pause":
		return j.systemctl("disable", "--now", timer)
	case "run":
		return j.systemctl("start", "--no-block", service)
	case "status":
		if err := j.systemctl("show", timer, "-p", "ActiveState,NextElapseUSecRealtime,NextElapseUSecMonotonic,LastTriggerUSec"); err != nil {
			return err
		}
		return j.systemctl("show", service, "-p", "Result,ExecMainStatus,SubState")
	case "remove":
		if err := j.control("pause"); err != nil {
			return err
		}
		for _, name := range []string{timer, service} {
			if err := os.Remove(filepath.Join(j.dir, name)); err != nil {
				return err
			}
		}
		return j.systemctl("daemon-reload")
	default:
		return errors.New(cronHelp)
	}
}
