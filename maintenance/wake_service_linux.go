//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	ossignal "os/signal"
	"sync"
	"syscall"
	"time"
)

type wakeResult struct {
	deadline time.Time
	err      error
}

func watchService() error {
	for _, dir := range []string{wakeDir, wakeDir + "/links", ".eusocia/runs"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}

	unlock, err := wakeLock(wakeDir + "/service.lock")
	if err != nil {
		return err
	}
	defer unlock()

	ctx, stop := ossignal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	changes, watchErrors, err := watchChanges(ctx)
	if err != nil {
		return err
	}

	linkRequests := make(chan struct{}, 1)
	linkRequests <- struct{}{}
	reconcileRequests := make(chan struct{}, 1)
	results := make(chan wakeResult, 1)
	failures := make(chan error, 1)

	// Resume signals independently, even when a maintenance pass waits for build capacity.
	var workers sync.WaitGroup
	workers.Add(3)
	go func() { defer workers.Done(); watchGitHub(ctx) }()
	go func() {
		defer workers.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-linkRequests:
				if err := processLinks(ctx); err != nil {
					if ctx.Err() == nil {
						select {
						case failures <- err:
						case <-ctx.Done():
						}
					}
					return
				}
			}
		}
	}()
	go func() {
		defer workers.Done()
		for {
			deadline, err := reconcileWake(ctx, time.Now())
			select {
			case results <- wakeResult{deadline, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-reconcileRequests:
			}
		}
	}()
	defer func() {
		stop()
		workers.Wait()
	}()

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var timerC <-chan time.Time
	var deadline, firstEvent, debounceAt time.Time
	active, pending := true, false
	armTimer := func() {
		timer.Stop()
		timerC = nil
		at := debounceAt
		if !deadline.IsZero() && (at.IsZero() || deadline.Before(at)) {
			at = deadline
		}
		if !at.IsZero() {
			timer.Reset(time.Until(at))
			timerC = timer.C
		}
	}
	startReconcile := func() {
		if pending && !active {
			pending, active = false, true
			reconcileRequests <- struct{}{}
		}
	}

	for {
		armTimer()
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-changes:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return errors.New("filesystem watcher closed")
			}
			select {
			case linkRequests <- struct{}{}:
			default:
			}
			now := time.Now()
			if firstEvent.IsZero() {
				firstEvent = now
			}
			debounceAt = now.Add(3 * time.Second)
			if capAt := firstEvent.Add(30 * time.Second); debounceAt.After(capAt) {
				debounceAt = capAt
			}
		case watchErr, ok := <-watchErrors:
			if ctx.Err() != nil {
				return nil
			}
			if !ok {
				return errors.New("watch error channel closed")
			}
			return watchErr
		case err := <-failures:
			return err
		case result := <-results:
			active = false
			if result.err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return result.err
			}
			deadline = result.deadline
			startReconcile()
		case <-timerC:
			now := time.Now()
			if !debounceAt.IsZero() && !now.Before(debounceAt) {
				firstEvent, debounceAt = time.Time{}, time.Time{}
				pending = true
			}
			if !deadline.IsZero() && !now.Before(deadline) {
				deadline = time.Time{}
				pending = true
			}
			startReconcile()
		}
	}
}

func wakeCommand(args []string) error {
	switch {
	case len(args) > 0 && args[0] == "hook":
		if len(args) != 3 {
			return errors.New("usage: maintain hook SOURCE ID")
		}
		return submitHook(args[1], args[2], os.Stdin)
	case len(args) == 1 && args[0] == "watch":
		return watchService()
	case len(args) == 1 && args[0] == "wake":
		return requestWake()
	case len(args) == 6 && args[0] == "subscribe" && args[1] == "--node":
		return registerLink(args[3], args[4], args[5], args[2])
	case len(args) == 4 && args[0] == "subscribe":
		return registerLink(args[1], args[2], args[3])
	default:
		return errors.New("usage: maintain watch | wake | subscribe [--node NODE] SOURCE TARGET SIGNAL")
	}
}
