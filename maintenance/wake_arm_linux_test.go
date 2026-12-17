//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
)

func TestVerifyArmedAcceptsProperLink(t *testing.T) {
	f := newVerifyArmedFixture(t, true)
	if err := verifyArmed(f.chain); err != nil {
		t.Fatalf("verifyArmed() error = %v, want nil", err)
	}
}

func TestVerifyArmedRejectsBindingMismatch(t *testing.T) {
	f := newVerifyArmedFixture(t, true)

	linkPath := wakeLinkPath(f.chain)
	var link journal.Subscription
	data, err := os.ReadFile(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &link); err != nil {
		t.Fatal(err)
	}
	link.Binding = strings.Repeat("b", 64)
	data, err = json.Marshal(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(linkPath, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}

	if err := verifyArmed(f.chain); err == nil {
		t.Fatal("verifyArmed() error = nil, want binding mismatch error")
	}
}

func TestVerifyArmedRejectsChangedRecipe(t *testing.T) {
	f := newVerifyArmedFixture(t, true)

	if err := os.WriteFile(subscriberRecipe, []byte("changed recipe\n"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := verifyArmed(f.chain); err == nil {
		t.Fatal("verifyArmed() error = nil, want changed recipe error")
	}
}

func TestVerifyArmedRejectsMissingRegistration(t *testing.T) {
	f := newVerifyArmedFixture(t, false)

	if err := verifyArmed(f.chain); err == nil {
		t.Fatal("verifyArmed() error = nil, want missing registration error")
	}
}

type verifyArmedFixture struct {
	chain *wakeChain
}

func newVerifyArmedFixture(t *testing.T, register bool) verifyArmedFixture {
	t.Helper()

	root := t.TempDir()
	t.Chdir(root)

	if err := os.MkdirAll(filepath.Dir(producerRecipe), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(subscriberRecipe), 0700); err != nil {
		t.Fatal(err)
	}
	producerContents := []byte("pipeline \"scheduled_maintenance\" {}\n")
	subscriberContents := []byte("pipeline \"maintenance_sync\" {}\n")
	if err := os.WriteFile(producerRecipe, producerContents, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subscriberRecipe, subscriberContents, 0600); err != nil {
		t.Fatal(err)
	}

	store, err := journal.NewStore(filepath.Join(root, ".eusocia", "runs"))
	if err != nil {
		t.Fatal(err)
	}

	const (
		producerID   = "run-20261216T225825Z-37effcab"
		subscriberID = "run-20261216T225826Z-47effcab"
		waitingNode  = "root.maintenance_sync.verified"
	)
	paramsJSON := []byte(fmt.Sprintf(
		`{"source":{"kind":"string","string":%q}}`,
		producerID,
	))
	var params map[string]eusocia.Value
	if err := json.Unmarshal(paramsJSON, &params); err != nil {
		t.Fatal(err)
	}

	producer, err := store.CreateRun(journal.RunMeta{
		RunID:            producerID,
		PipelineID:       "scheduled_maintenance",
		SourcePath:       producerRecipe,
		SemanticPlanHash: strings.Repeat("c", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	subscriber, err := store.CreateRun(journal.RunMeta{
		RunID:            subscriberID,
		PipelineID:       "maintenance_sync",
		SourcePath:       subscriberRecipe,
		SemanticPlanHash: strings.Repeat("d", 64),
		BindingHash:      strings.Repeat("a", 64),
		Params:           params,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := producer.RecordNodeWaiting("root.scheduled_maintenance.arm", "pause", "", "start_pass", ""); err != nil {
		t.Fatal(err)
	}
	signal := journal.SubscriptionKey(producer.RunID(), passNode)
	if err := subscriber.RecordNodeWaiting(waitingNode, "subscribe", "", signal, ""); err != nil {
		t.Fatal(err)
	}

	chain := &wakeChain{
		Phase:          "dispatching",
		Producer:       producer.RunID(),
		Subscriber:     subscriber.RunID(),
		SourceNode:     passNode,
		ProducerHash:   digest(producerContents),
		SubscriberHash: digest(subscriberContents),
	}
	if register {
		if err := journal.RegisterSubscription(
			store,
			subscriber.State(),
			producer.RunID(),
			passNode,
			chain.SubscriberHash,
		); err != nil {
			t.Fatal(err)
		}
	}

	return verifyArmedFixture{chain: chain}
}

func TestAdvanceWakeDoesNotRetryUncertainDispatch(t *testing.T) {
	f := newVerifyArmedFixture(t, true)
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "commands")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + logPath + "\n"
	if err := os.WriteFile(filepath.Join(bin, "eusocia"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	done, err := advanceWake(context.Background(), f.chain, func() error { return nil })
	if !done || err == nil {
		t.Fatalf("advanceWake() = (%v, %v), want done and error", done, err)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("eusocia command ran after uncertain dispatch; stat error = %v", err)
	}
}

func TestMaintenancePipelineExclusionsAndExternal(t *testing.T) {
	for _, pipeline := range []string{"improve", "tick", "reeve-pass", "reeve-sync", "maintenance/reeve-pass.eus"} {
		if !isMaintenancePipeline(pipeline) {
			t.Errorf("isMaintenancePipeline(%q) = false, want true", pipeline)
		}
	}
	for _, pipeline := range []string{"external", "maintenance_sync", "scheduled_maintenance"} {
		if isMaintenancePipeline(pipeline) {
			t.Errorf("isMaintenancePipeline(%q) = true, want false", pipeline)
		}
	}
}
