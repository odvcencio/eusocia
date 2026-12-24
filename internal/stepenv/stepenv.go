// Package stepenv builds the environment of the processes that the engine
// starts: steps, and the adapters that run steps for it.
package stepenv

import (
	"os"
	"strings"
)

// SecretPrefix starts the names of variables that hold secrets. A step gets a
// secret only by asking for it, so no process inherits them.
const SecretPrefix = "EUSOCIA_SECRET_"

// Inherited returns the engine's environment without the secrets.
func Inherited() []string {
	env := os.Environ()
	kept := env[:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, SecretPrefix) {
			kept = append(kept, kv)
		}
	}
	return kept
}
