//go:build linux

package main

import (
	"context"
	"errors"
	"log"
	"os"

	"path/filepath"
)

func processLinks(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	dir := filepath.Join(wakeDir, "links")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || filepath.Ext(name) != ".json" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		path := filepath.Join(dir, name)
		if err := deliverLink(ctx, path); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}

			log.Printf("maintenance: delivering link %s failed: %v", path, err)
			failedPath := path + ".failed"
			if renameErr := os.Rename(path, failedPath); renameErr != nil {
				log.Printf("maintenance: marking failed link %s as %s failed: %v", path, failedPath, renameErr)
			}
		}
	}

	return nil
}
