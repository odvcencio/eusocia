package journal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Subscription records a durable link between a source completion and a target waiter.
type Subscription struct {
	Source     string
	SourceNode string
	Target     string
	Signal     string
	Node       string
	Plan       string
	Binding    string
	Recipe     string
	Hash       string
	Kind       string
}

// SubscriptionKey returns the deterministic correlation key for a source run and node.
func SubscriptionKey(source, sourceNode string) string {
	sum := sha256.Sum256([]byte(source + "\x00" + sourceNode))
	return "subscribe-" + hex.EncodeToString(sum[:])
}

// RegisterSubscription publishes a native subscription link for repository-local file runs.
func RegisterSubscription(store *Store, target RunState, source, sourceNode string, expectedDigest string) error {
	if store == nil || target.SourcePath == "" {
		return nil
	}

	repo, ok := subscriptionRepositoryRoot(store.Root())
	if !ok {
		return nil
	}

	if _, err := store.runDir(target.RunID); err != nil {
		return err
	}
	if _, err := store.runDir(source); err != nil {
		return err
	}
	if sourceNode != "" && !safeSubscriptionNode(sourceNode) {
		return fmt.Errorf("journal: invalid subscription source node %q", sourceNode)
	}
	if !safeSubscriptionNode(target.WaitingNodeID) {
		return fmt.Errorf("journal: invalid subscription target node %q", target.WaitingNodeID)
	}

	recipePath, err := filepath.Abs(target.SourcePath)
	if err != nil {
		return fmt.Errorf("journal: resolve subscription recipe: %w", err)
	}
	recipePath, err = filepath.EvalSymlinks(recipePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("journal: resolve subscription recipe %q: %w", target.SourcePath, err)
	}
	if filepath.Ext(recipePath) != ".eus" {
		return fmt.Errorf("journal: subscription recipe must have a .eus extension: %q", recipePath)
	}
	rel, err := filepath.Rel(repo, recipePath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil
	}
	info, err := os.Stat(recipePath)
	if err != nil {
		return fmt.Errorf("journal: stat subscription recipe %q: %w", recipePath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("journal: subscription recipe is not a regular file: %q", recipePath)
	}
	content, err := os.ReadFile(recipePath)
	if err != nil {
		return fmt.Errorf("journal: read subscription recipe %q: %w", recipePath, err)
	}
	recipeHash := sha256.Sum256(content)
	if expectedDigest != "" && hex.EncodeToString(recipeHash[:]) != expectedDigest {
		return fmt.Errorf("journal: subscription recipe changed after compilation")
	}
	if target.RunID == source || target.Status != StatusWaiting || target.WaitKind != "subscribe" || target.WaitSignal != SubscriptionKey(source, sourceNode) {
		return fmt.Errorf("journal: subscription does not match waiting target")
	}

	link := Subscription{
		Source:     source,
		SourceNode: sourceNode,
		Target:     target.RunID,
		Signal:     SubscriptionKey(source, sourceNode),
		Node:       target.WaitingNodeID,
		Plan:       target.SemanticPlanHash,
		Binding:    target.BindingHash,
		Recipe:     recipePath,
		Hash:       hex.EncodeToString(recipeHash[:]),
		Kind:       "subscribe",
	}
	data, err := json.Marshal(link)
	if err != nil {
		return fmt.Errorf("journal: encode subscription link: %w", err)
	}
	data = append(data, '\n')

	linkDir := filepath.Join(repo, ".eusocia", "maintenance", "watch", "links")
	if err := os.MkdirAll(linkDir, 0700); err != nil {
		return fmt.Errorf("journal: create subscription link directory: %w", err)
	}
	if actual, err := filepath.EvalSymlinks(linkDir); err != nil || actual != linkDir {
		return fmt.Errorf("journal: invalid subscription directory")
	}

	nameHash := sha256.Sum256([]byte(target.RunID + "\x00" + target.WaitingNodeID))
	linkPath := filepath.Join(linkDir, hex.EncodeToString(nameHash[:])+".json")
	temp, err := os.CreateTemp(linkDir, ".subscription-*")
	if err != nil {
		return fmt.Errorf("journal: create temporary subscription link: %w", err)
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)

	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("journal: write subscription link: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("journal: sync subscription link: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("journal: close subscription link: %w", err)
	}

	if err := os.Link(tempPath, linkPath); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("journal: publish subscription link: %w", err)
		}
		existing, readErr := os.ReadFile(linkPath)
		if readErr != nil {
			return fmt.Errorf("journal: read existing subscription link: %w", readErr)
		}
		if string(existing) != string(data) {
			return fmt.Errorf("journal: conflicting subscription registration for target %q node %q", target.RunID, target.WaitingNodeID)
		}
		return nil
	}

	dir, err := os.Open(linkDir)
	if err != nil {
		return fmt.Errorf("journal: open subscription link directory for sync: %w", err)
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return fmt.Errorf("journal: sync subscription link directory: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("journal: close subscription link directory: %w", closeErr)
	}
	return nil
}

func subscriptionRepositoryRoot(runsDir string) (string, bool) {
	abs, err := filepath.Abs(runsDir)
	if err != nil {
		return "", false
	}
	realRuns, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(realRuns)
	if err != nil || !info.IsDir() {
		return "", false
	}
	if filepath.Base(realRuns) != "runs" || filepath.Base(filepath.Dir(realRuns)) != ".eusocia" {
		return "", false
	}
	repo := filepath.Dir(filepath.Dir(realRuns))
	realRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return "", false
	}
	expected := filepath.Join(realRepo, ".eusocia", "runs")
	if realRuns != expected {
		return "", false
	}
	return realRepo, true
}

func safeSubscriptionNode(node string) bool {
	if node == "" || strings.TrimSpace(node) != node || strings.ContainsAny(node, `/\*?`) {
		return false
	}
	for _, r := range node {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}
