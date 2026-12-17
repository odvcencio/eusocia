package main

import (
	"bytes"
	"context"
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type syncReceipt struct {
	Mod string
	Sum string
}

var releaseTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func newerTag(current string, tags []string) string {
	if !releaseTag.MatchString(current) {
		return ""
	}
	best := current
	for _, tag := range tags {
		if releaseTag.MatchString(tag) && version.Compare("go"+tag[1:], "go"+best[1:]) > 0 {
			best = tag
		}
	}
	if best == current {
		return ""
	}
	return best
}

// Use a temporary module file so a failed download or incompatible bridge
// never leaves a partially upgraded module in the sibling checkout.
func syncBuckley() error {
	const repo = "../buckley"
	const receiptFile = ".eusocia/maintenance/buckley-sync.json"

	if info, err := os.Stat(repo); os.IsNotExist(err) || (err == nil && !info.IsDir()) {
		fmt.Println("Buckley sync skipped (sibling checkout missing)")
		return nil
	} else if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	run := func(dir, name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOMAXPROCS=4")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("%s %s: %w: %s", name, args[0], err, out[max(0, len(out)-1600):])
		}
		return strings.TrimSpace(string(out)), nil
	}
	checkBranches := func() (bool, error) {
		for _, dir := range []string{".", repo} {
			branch, err := run(dir, "git", "branch", "--show-current")
			if err != nil {
				return false, err
			}
			if branch != "main" {
				return false, nil
			}
		}
		return true, nil
	}
	moduleStatus := func() (string, bool, error) {
		status, err := run(repo, "git", "status", "--porcelain", "--", "go.mod", "go.sum")
		if err != nil {
			return "", false, err
		}
		staged, err := run(repo, "git", "diff", "--cached", "--name-only", "--", "go.mod", "go.sum")
		if err != nil {
			return "", false, err
		}
		return status, staged != "", nil
	}

	mod, sum := repo+"/go.mod", repo+"/go.sum"
	orig := map[string][]byte{}
	for _, p := range []string{mod, sum} {
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("expected regular file %s", p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		orig[p] = data
	}
	if !bytes.HasPrefix(orig[mod], []byte("module m31labs.dev/buckley\n")) {
		return fmt.Errorf("unexpected sibling module")
	}

	branchesOK, err := checkBranches()
	if err != nil || !branchesOK {
		fmt.Println("Buckley sync skipped (branch or module edits)")
		return err
	}
	status, staged, err := moduleStatus()
	if err != nil {
		return err
	}
	if staged {
		fmt.Println("Buckley sync skipped (branch or module edits)")
		return nil
	}
	if status != "" {
		var receipt syncReceipt
		if err := readJSON(receiptFile, &receipt); err != nil ||
			receipt.Mod != digest(orig[mod]) || receipt.Sum != digest(orig[sum]) {
			fmt.Println("Buckley sync skipped (branch or module edits)")
			return nil
		}
	}

	pin := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(module) + `[ \t]+(v[^\s]+)[ \t]*$`).FindSubmatch(orig[mod])
	if pin == nil {
		return fmt.Errorf("missing direct Eusocia dependency")
	}
	tags, err := run(".", "git", "tag", "--merged", "HEAD", "--list", "v*")
	if err != nil {
		return err
	}
	next := newerTag(string(pin[1]), strings.Fields(tags))
	if next == "" {
		return nil
	}
	tmp, err := os.MkdirTemp("", "eusocia-buckley-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	stagedMod := filepath.Join(tmp, "check.mod")
	stagedSum := filepath.Join(tmp, "check.sum")
	if err = os.WriteFile(stagedMod, bytes.Replace(orig[mod], pin[0], bytes.Replace(pin[0], pin[1], []byte(next), 1), 1), 0600); err != nil {
		return err
	}
	if err = os.WriteFile(stagedSum, orig[sum], 0600); err != nil {
		return err
	}
	flag := "-modfile=" + stagedMod
	if _, err = run(repo, "go", "mod", "download", flag, module+"@"+next); err != nil {
		return err
	}
	got, err := run(repo, "go", "list", "-mod=readonly", flag, "-m", "-f", "{{.Version}}{{if .Replace}} replaced{{end}}", module)
	if err != nil {
		return err
	}
	if got != next {
		return fmt.Errorf("requested %s, resolved %s", next, got)
	}
	if _, err = run(repo, "go", "test", "-mod=readonly", flag, "-timeout=4m", "-run", "Eusocia|EUS|Swarm.*Eus", "./pkg/tool/builtin", "./cmd/buckley"); err != nil {
		return err
	}
	if _, err = run(repo, "go", "test", "-mod=readonly", flag, "./pkg/eusocia"); err != nil {
		return err
	}

	updates := map[string][]byte{}
	for path, src := range map[string]string{mod: stagedMod, sum: stagedSum} {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		updates[path] = data
	}

	branchesOK, err = checkBranches()
	if err != nil {
		return err
	}
	if !branchesOK {
		return fmt.Errorf("checkout changed during Buckley verification")
	}
	status, staged, err = moduleStatus()
	if err != nil {
		return err
	}
	currentMod, err := os.ReadFile(mod)
	if err != nil {
		return err
	}
	currentSum, err := os.ReadFile(sum)
	if err != nil {
		return err
	}
	if staged || !bytes.Equal(currentMod, orig[mod]) || !bytes.Equal(currentSum, orig[sum]) {
		return fmt.Errorf("checkout changed during Buckley verification")
	}
	if status != "" {
		var receipt syncReceipt
		if err := readJSON(receiptFile, &receipt); err != nil ||
			receipt.Mod != digest(currentMod) || receipt.Sum != digest(currentSum) {
			return fmt.Errorf("checkout changed during Buckley verification")
		}
	}

	if err = os.MkdirAll(filepath.Dir(receiptFile), 0700); err != nil {
		return err
	}
	if err = replaceAll([]string{sum, mod}, orig, updates); err != nil {
		return err
	}
	if err = save(receiptFile, syncReceipt{Mod: digest(updates[mod]), Sum: digest(updates[sum])}); err != nil {
		return err
	}
	fmt.Printf("Buckley verified Eusocia %s -> %s\n", pin[1], next)
	return nil
}
