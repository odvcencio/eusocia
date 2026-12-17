//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/odvcencio/eusocia/journal"
)

func deliverLink(ctx context.Context, path string) error {
	unlock, err := wakeLock(path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	var link runLink
	if err := readJSON(path, &link); err != nil {
		return err
	}
	if !validLinkRunID(link.Source) || !validLinkRunID(link.Target) {
		return fmt.Errorf("maintenance: invalid link run ID")
	}
	if link.Source == link.Target {
		return fmt.Errorf("maintenance: source and target runs must differ")
	}
	if link.Signal == "" || strings.TrimSpace(link.Signal) != link.Signal {
		return fmt.Errorf("maintenance: invalid link signal")
	}
	switch link.Kind {
	case "":
	case "subscribe":
		if link.Signal != journal.SubscriptionKey(link.Source, link.SourceNode) {
			return fmt.Errorf("maintenance: invalid native subscription signal")
		}
	default:
		return fmt.Errorf("maintenance: invalid link kind")
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return err
	}
	recipe, err := linkRecipePath(cwd, link.Recipe)
	if err != nil {
		return err
	}
	recipeBytes, err := os.ReadFile(recipe)
	if err != nil {
		return err
	}
	if link.Hash == "" || digest(recipeBytes) != link.Hash {
		return fmt.Errorf("maintenance: link recipe hash changed")
	}

	store, err := journal.NewStore(".eusocia/runs")
	if err != nil {
		return err
	}
	ready, err := journal.SubscriptionReady(store, link.Source, link.SourceNode)
	if err != nil {
		return err
	}
	if !ready {
		return nil
	}

	// Only open a writable journal after the target has stopped writing.
	var target journal.RunState
	if err := readJSON(filepath.Join(store.Root(), link.Target, "state.json"), &target); err != nil {
		return err
	}
	if target.RunID != link.Target {
		return fmt.Errorf("target identity changed")
	}
	if target.ActivePID != 0 || target.Status == journal.StatusRunning {
		return nil
	}
	if target.Status != journal.StatusWaiting {
		return finishLink(path)
	}
	target, err = store.LoadState(link.Target)
	if err != nil {
		return err
	}
	if target.RunID != link.Target {
		return fmt.Errorf("target identity changed")
	}
	if target.ActivePID != 0 || target.Status == journal.StatusRunning {
		return nil
	}
	if target.Status != journal.StatusWaiting {
		return finishLink(path)
	}
	if target.WaitingNodeID != link.Node {
		return finishLink(path)
	}

	expectedWaitKind := "pause"
	if link.Kind == "subscribe" {
		expectedWaitKind = "subscribe"
	}
	if target.WaitKind != expectedWaitKind || target.WaitSignal != link.Signal {
		return fmt.Errorf("target wait changed")
	}
	if target.SemanticPlanHash != link.Plan || target.BindingHash != link.Binding {
		return fmt.Errorf("target plan or binding changed")
	}

	if link.Kind == "" {
		if existing, ok := target.Signals[link.Signal]; ok {
			if existing.Payload != link.Source {
				return fmt.Errorf("maintenance: target signal %q was recorded for another source", link.Signal)
			}
		} else {
			target, err = store.RecordSignal(link.Target, link.Signal, link.Source)
			if err != nil {
				return err
			}
			if existing, ok := target.Signals[link.Signal]; !ok || existing.Payload != link.Source {
				return fmt.Errorf("maintenance: recorded target signal does not match link")
			}
		}
	}

	args := []string{"resume"}
	if link.Kind == "subscribe" && recipe == filepath.Join(cwd, subscriberRecipe) {
		args = append(args, "--no-cache")
	}
	cmd := exec.CommandContext(ctx, "eusocia", append(args, link.Target, recipe)...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return err
	}
	if link.Kind == "" {
		return finishLink(path)
	}

	// Native subscriptions retire only after the durable target state shows progress.
	target, err = store.LoadState(link.Target)
	if err != nil {
		return err
	}
	if target.Status == journal.StatusWaiting && target.WaitingNodeID == link.Node {
		return fmt.Errorf("native subscription resume made no progress")
	}
	return finishLink(path)
}

func validLinkRunID(id string) bool {
	if strings.HasPrefix(id, "-") || id == "" || id == "." || id == ".." || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func linkRecipePath(cwd, recipe string) (string, error) {
	if !filepath.IsAbs(recipe) {
		return "", fmt.Errorf("maintenance: link recipe path must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(recipe)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(cwd, resolved)
	if err != nil {
		return "", err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("maintenance: link recipe must be inside the repository")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("maintenance: link recipe is not a regular file")
	}
	return resolved, nil
}

func finishLink(path string) error {
	done := path + ".done"
	if err := os.Rename(path, done); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	dir, err := os.Open(filepath.Dir(done))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
