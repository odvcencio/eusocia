//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/odvcencio/eusocia/journal"
)

const (
	producerRecipe   = "maintenance/reeve-pass.eus"
	subscriberRecipe = "maintenance/reeve-sync.eus"
	passNode         = "root.scheduled_maintenance.pass"
)

type wakeChain struct {
	Phase          string
	Producer       string
	Subscriber     string
	SourceNode     string
	ProducerHash   string
	SubscriberHash string
}

func startWakeRun(ctx context.Context, recipe, source string) (string, error) {
	if recipe != producerRecipe && recipe != subscriberRecipe {
		return "", fmt.Errorf("maintenance: untrusted wake recipe %q", recipe)
	}
	if recipe == producerRecipe && source != "" {
		return "", fmt.Errorf("maintenance: producer cannot have a source parameter")
	}
	if recipe == subscriberRecipe && !validLinkRunID(source) {
		return "", fmt.Errorf("maintenance: invalid subscriber source run ID")
	}

	args := []string{"run", "--no-cache", "--format", "json"}
	if recipe == subscriberRecipe {
		args = append(args, "--param", "source="+source)
	}
	args = append(args, recipe)
	cmd := exec.CommandContext(ctx, "eusocia", args...)
	cmd.Stderr = os.Stderr
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("maintenance: run %s: %w", recipe, err)
	}

	var result struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return "", fmt.Errorf("maintenance: decode %s run result: %w", recipe, err)
	}
	if !validLinkRunID(result.RunID) {
		return "", fmt.Errorf("maintenance: invalid run ID returned for %s", recipe)
	}

	return result.RunID, nil
}

func verifyArmed(c *wakeChain) error {
	if c == nil || !validLinkRunID(c.Producer) || !validLinkRunID(c.Subscriber) ||
		c.Producer == c.Subscriber || c.SourceNode != passNode {
		return fmt.Errorf("maintenance: invalid wake chain identity")
	}
	if err := checkWakeRecipes(c); err != nil {
		return err
	}

	producer, err := wakeState(c.Producer)
	if err != nil {
		return err
	}
	if producer.RunID != c.Producer ||
		producer.Status != journal.StatusWaiting ||
		producer.WaitingNodeID != "root.scheduled_maintenance.arm" ||
		producer.WaitKind != "pause" ||
		producer.WaitSignal != "start_pass" {
		return fmt.Errorf("maintenance: producer %q is not paused at the expected arm node", c.Producer)
	}

	subscriber, err := wakeState(c.Subscriber)
	if err != nil {
		return err
	}
	if subscriber.RunID != c.Subscriber ||
		subscriber.Status != journal.StatusWaiting ||
		subscriber.WaitingNodeID != "root.maintenance_sync.verified" ||
		subscriber.WaitKind != "subscribe" ||
		subscriber.WaitSignal != journal.SubscriptionKey(c.Producer, passNode) {
		return fmt.Errorf("maintenance: subscriber %q is not waiting for the expected source node", c.Subscriber)
	}

	subscriberPath, err := filepath.Abs(subscriberRecipe)
	if err != nil {
		return err
	}
	if producer.SourcePath != producerRecipe || subscriber.SourcePath != subscriberRecipe || subscriber.Params["source"].String != c.Producer {
		return fmt.Errorf("maintenance: wake recipe or parameter changed")
	}
	var link journal.Subscription
	if err := readJSON(wakeLinkPath(c), &link); err != nil {
		return fmt.Errorf("maintenance: read published subscription link: %w", err)
	}
	if link.Source != c.Producer ||
		link.SourceNode != passNode ||
		link.Target != c.Subscriber ||
		link.Signal != journal.SubscriptionKey(c.Producer, passNode) ||
		link.Node != subscriber.WaitingNodeID ||
		link.Plan != subscriber.SemanticPlanHash ||
		link.Binding != subscriber.BindingHash ||
		link.Recipe != subscriberPath ||
		link.Hash != c.SubscriberHash ||
		link.Kind != "subscribe" {
		return fmt.Errorf("maintenance: published subscription link does not match the armed journals")
	}
	return nil
}

func checkWakeRecipes(c *wakeChain) error {
	if c == nil || c.ProducerHash == "" || c.SubscriberHash == "" {
		return fmt.Errorf("maintenance: wake recipe hashes are missing")
	}
	producer, err := os.ReadFile(producerRecipe)
	if err != nil {
		return fmt.Errorf("maintenance: read producer recipe: %w", err)
	}
	subscriber, err := os.ReadFile(subscriberRecipe)
	if err != nil {
		return fmt.Errorf("maintenance: read subscriber recipe: %w", err)
	}
	if digest(producer) != c.ProducerHash {
		return fmt.Errorf("maintenance: producer recipe hash changed")
	}
	if digest(subscriber) != c.SubscriberHash {
		return fmt.Errorf("maintenance: subscriber recipe hash changed")
	}
	return nil
}

func wakeState(id string) (journal.RunState, error) {
	var state journal.RunState
	if !validLinkRunID(id) {
		return state, fmt.Errorf("maintenance: invalid wake run ID %q", id)
	}
	path := filepath.Join(".eusocia", "runs", id, "state.json")
	if err := readJSON(path, &state); err != nil {
		return state, fmt.Errorf("maintenance: read wake run %q state: %w", id, err)
	}
	if state.RunID != id {
		return state, fmt.Errorf("maintenance: wake run identity mismatch for %q", id)
	}
	return state, nil
}

func wakeLinkPath(c *wakeChain) string {
	sum := sha256.Sum256([]byte(c.Subscriber + "\x00root.maintenance_sync.verified"))
	return filepath.Join(wakeDir, "links", hex.EncodeToString(sum[:])+".json")
}
