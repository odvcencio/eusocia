//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/odvcencio/eusocia/journal"
)

type runLink = journal.Subscription

func registerLink(source, target, signal string, nodes ...string) error {
	if !validLinkRunID(source) || !validLinkRunID(target) || source == target {
		return errors.New("source and target must be distinct safe run IDs")
	}
	if strings.TrimSpace(signal) == "" || signal != strings.TrimSpace(signal) {
		return errors.New("signal must be nonblank and have no surrounding whitespace")
	}
	if len(nodes) > 1 {
		return errors.New("at most one source node may be specified")
	}
	sourceNode := ""
	if len(nodes) == 1 {
		sourceNode = nodes[0]
		if sourceNode == "" || sourceNode != strings.TrimSpace(sourceNode) ||
			strings.ContainsAny(sourceNode, "*?[]") ||
			strings.ContainsAny(sourceNode, " \t\r\n") {
			return errors.New("source node must be a nonblank exact node ID without wildcards")
		}
	}

	readRun := func(id string) (journal.RunState, error) {
		var state journal.RunState
		runDir := filepath.Join(".eusocia", "runs", id)
		info, err := os.Lstat(runDir)
		if err != nil {
			return state, fmt.Errorf("inspect run %q: %w", id, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return state, fmt.Errorf("run %q is not a real directory", id)
		}
		statePath := filepath.Join(runDir, "state.json")
		stateInfo, err := os.Lstat(statePath)
		if err != nil {
			return state, fmt.Errorf("inspect state for run %q: %w", id, err)
		}
		if stateInfo.Mode()&os.ModeSymlink != 0 || !stateInfo.Mode().IsRegular() {
			return state, fmt.Errorf("state for run %q is not a regular file", id)
		}
		if err := readJSON(statePath, &state); err != nil {
			return state, fmt.Errorf("read state for run %q: %w", id, err)
		}
		if state.RunID != id {
			return state, fmt.Errorf("state run ID %q does not match requested ID %q", state.RunID, id)
		}
		return state, nil
	}

	if _, err := readRun(source); err != nil {
		return err
	}
	targetState, err := readRun(target)
	if err != nil {
		return err
	}
	if sourceNode != "" {
		store, err := journal.NewStore(filepath.Join(".eusocia", "runs"))
		if err != nil {
			return fmt.Errorf("open journal store: %w", err)
		}
		if _, err := journal.SubscriptionReady(store, source, sourceNode); err != nil {
			return fmt.Errorf("check source node readiness: %w", err)
		}
	}

	if targetState.Status != "waiting" ||
		targetState.WaitKind != "pause" ||
		strings.TrimSpace(targetState.WaitSignal) == "" ||
		targetState.WaitSignal != signal ||
		targetState.WaitingNodeID == "" {
		return errors.New("target run is not waiting at a pause for the requested signal")
	}
	if _, exists := targetState.Signals[targetState.WaitingNodeID]; exists {
		return errors.New("target waiting node already has a signal")
	}
	if _, exists := targetState.Signals[signal]; exists {
		return errors.New("target signal has already been received")
	}

	root, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	recipe := targetState.SourcePath
	if !filepath.IsAbs(recipe) {
		recipe = filepath.Join(root, recipe)
	}
	recipe, err = filepath.Abs(recipe)
	if err != nil {
		return fmt.Errorf("resolve target recipe path: %w", err)
	}
	recipe, err = filepath.EvalSymlinks(recipe)
	if err != nil {
		return fmt.Errorf("resolve target recipe: %w", err)
	}
	rel, err := filepath.Rel(root, recipe)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("target recipe is outside the repository")
	}
	if filepath.Ext(recipe) != ".eus" {
		return errors.New("target recipe must be a .eus file")
	}
	recipeInfo, err := os.Stat(recipe)
	if err != nil {
		return fmt.Errorf("stat target recipe: %w", err)
	}
	if !recipeInfo.Mode().IsRegular() {
		return errors.New("target recipe is not a regular file")
	}
	recipeBytes, err := os.ReadFile(recipe)
	if err != nil {
		return fmt.Errorf("read target recipe: %w", err)
	}

	link := runLink{
		Source:     source,
		SourceNode: sourceNode,
		Target:     target,
		Signal:     signal,
		Node:       targetState.WaitingNodeID,
		Plan:       targetState.SemanticPlanHash,
		Binding:    targetState.BindingHash,
		Recipe:     recipe,
		Hash:       digest(recipeBytes),
	}

	linksDir := filepath.Join(wakeDir, "links")
	if err := os.MkdirAll(linksDir, 0700); err != nil {
		return fmt.Errorf("create link directory: %w", err)
	}
	dirInfo, err := os.Lstat(linksDir)
	if err != nil {
		return fmt.Errorf("inspect link directory: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return errors.New("link directory is not a real directory")
	}
	unlock, err := wakeLock(filepath.Join(wakeDir, "links.lock"))
	if err != nil {
		return fmt.Errorf("lock links: %w", err)
	}
	defer unlock()

	linkPath := filepath.Join(linksDir, digest([]byte(target))+".json")
	if info, err := os.Lstat(linkPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("existing link is not a regular file")
		}
		var existing runLink
		if err := readJSON(linkPath, &existing); err != nil {
			return fmt.Errorf("read existing link: %w", err)
		}
		if existing == link {
			return nil
		}
		return errors.New("conflicting link already exists for target run")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect existing link: %w", err)
	}

	if err := durableWrite(linkPath, link); err != nil {
		return fmt.Errorf("write link: %w", err)
	}
	return nil
}
