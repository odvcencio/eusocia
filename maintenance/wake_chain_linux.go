//go:build linux

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"syscall"

	"github.com/odvcencio/eusocia/journal"
)

func advanceWake(ctx context.Context, c *wakeChain, save func() error) (done bool, err error) {
	if c == nil {
		return true, fmt.Errorf("nil wake chain")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	if c.Phase == "" {
		if c.Producer != "" || c.Subscriber != "" {
			return true, fmt.Errorf("inconsistent empty wake chain")
		}
		producerBytes, err := os.ReadFile(producerRecipe)
		if err != nil {
			return true, fmt.Errorf("read producer recipe: %w", err)
		}
		subscriberBytes, err := os.ReadFile(subscriberRecipe)
		if err != nil {
			return true, fmt.Errorf("read subscriber recipe: %w", err)
		}
		c.ProducerHash = digest(producerBytes)
		c.SubscriberHash = digest(subscriberBytes)
		c.SourceNode = passNode

		id, err := startWakeRun(ctx, producerRecipe, "")
		if err != nil {
			return true, fmt.Errorf("start producer: %w", err)
		}
		if !validLinkRunID(id) {
			return true, fmt.Errorf("invalid producer run ID %q", id)
		}
		c.Producer = id
		c.Phase = "producer"
		if err := save(); err != nil {
			return false, fmt.Errorf("save producer run: %w", err)
		}
	}

	if c.SourceNode != passNode || !validLinkRunID(c.Producer) {
		return true, fmt.Errorf("inconsistent wake chain producer binding")
	}
	if err := checkWakeRecipes(c); err != nil {
		return true, err
	}

	if c.Phase == "producer" {
		if c.Subscriber != "" {
			return true, fmt.Errorf("inconsistent wake chain subscriber")
		}
		id, err := startWakeRun(ctx, subscriberRecipe, c.Producer)
		if err != nil {
			return true, fmt.Errorf("start subscriber: %w", err)
		}
		if !validLinkRunID(id) || id == c.Producer {
			return true, fmt.Errorf("invalid subscriber run ID %q", id)
		}
		c.Subscriber = id
		c.Phase = "subscriber"
		if err := save(); err != nil {
			return false, fmt.Errorf("save subscriber run: %w", err)
		}
	}

	if !validLinkRunID(c.Subscriber) || c.Subscriber == c.Producer {
		return true, fmt.Errorf("inconsistent wake chain subscriber binding")
	}

	if c.Phase == "subscriber" {
		if err := verifyArmed(c); err != nil {
			return true, err
		}
		log.Printf("maintenance armed: producer=%s node=%s subscriber=%s", c.Producer, c.SourceNode, c.Subscriber)
		producer, err := wakeState(c.Producer)
		if err != nil {
			return false, fmt.Errorf("read producer state: %w", err)
		}
		if _, signaled := producer.Signals["start_pass"]; !signaled {
			cmd := exec.CommandContext(ctx, "eusocia", "signal", c.Producer, "start_pass")
			if output, err := cmd.CombinedOutput(); err != nil {
				return true, fmt.Errorf("signal producer: %w: %s", err, output)
			}
		}
		c.Phase = "dispatching"
		if err := save(); err != nil {
			return false, fmt.Errorf("save dispatching wake chain: %w", err)
		}

		cmd := exec.CommandContext(ctx, "eusocia", "resume", "--no-cache", c.Producer, producerRecipe)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return ctx.Err() == nil, fmt.Errorf("resume producer: %w", err)
		}
	} else if c.Phase != "dispatching" {
		return true, fmt.Errorf("unknown wake chain phase %q", c.Phase)
	}

	// A persisted dispatch intent can have reached a provider. Never retry it.
	producer, err := wakeState(c.Producer)
	if err != nil {
		return false, err
	}
	if producer.Status != journal.StatusOK || producer.Completed[passNode].Status != journal.StatusOK {
		return true, fmt.Errorf("maintenance: pass %s has no confirmed success (%s), refusing replay", c.Producer, producer.Status)
	}
	subscriber, err := wakeState(c.Subscriber)
	if err != nil {
		return false, err
	}
	switch subscriber.Status {
	case journal.StatusOK:
		return true, nil
	case journal.StatusRunning:
		if subscriber.ActivePID > 0 {
			if err := syscall.Kill(subscriber.ActivePID, 0); err == nil || err == syscall.EPERM {
				return false, nil
			}
		}
		return true, fmt.Errorf("maintenance: subscriber %s was interrupted while running", c.Subscriber)
	case journal.StatusWaiting:
		link := wakeLinkPath(c)
		if _, err := os.Stat(link); err == nil {
			return false, nil
		} else if !os.IsNotExist(err) {
			return true, fmt.Errorf("maintenance: subscriber %s link check failed: %w", c.Subscriber, err)
		}
		latest, err := wakeState(c.Subscriber)
		if err != nil {
			return false, err
		}
		if latest.Status == journal.StatusOK {
			return true, nil
		}
		if _, err := os.Stat(link + ".done"); err == nil {
			return true, fmt.Errorf("maintenance: subscriber %s link completed without success", c.Subscriber)
		} else if !os.IsNotExist(err) {
			return true, fmt.Errorf("maintenance: subscriber %s completed link check failed: %w", c.Subscriber, err)
		}
		return true, fmt.Errorf("maintenance: subscriber %s missing active link", c.Subscriber)
	default:
		return true, fmt.Errorf("maintenance: sync %s ended with %s", c.Subscriber, subscriber.Status)
	}
}
