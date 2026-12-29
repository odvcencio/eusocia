//go:build !linux && !darwin

package local

import "context"

// stopLeftovers cannot identify leftover processes on this system, so a step
// that outlived a crashed engine may overlap with its replacement.
func stopLeftovers(context.Context, map[string]bool) error { return nil }
