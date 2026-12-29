// Package effects interprets the declarations carried by a compiled node.
// The dialect supplies these contracts. The compiler never runs the code.
package effects

import (
	"fmt"
	"slices"

	eusocia "github.com/odvcencio/eusocia"
)

// Policy describes what the declared effects allow. Runtime checks can further
// restrict caching, for example when an adapter has no verified identity.
type Policy struct {
	Cache       bool `json:"cache"`
	Retry       bool `json:"retry"`
	RegionRetry bool `json:"region_retry"`
}

// For combines restrictions. A purity claim cannot cancel another effect.
// Opaque commands and kinds without declarations keep their explicit controls.
// A retry of a region creates a new step idempotency key.
func For(n *eusocia.Node) Policy {
	p := Policy{Cache: true, Retry: true, RegionRetry: true}
	idempotent := slices.Contains(n.Effects, "idempotent")
	for _, e := range n.Effects {
		switch e {
		case "pure", "execute":
		case "idempotent", "clock", "random", "filesystem.read", "network.read", "external.read":
			p.Cache = false
		case "network", "network.write", "filesystem.write", "external.write", "write":
			p.Cache = false
			p.Retry = idempotent
			p.RegionRetry = false
		default:
			// This also covers approval, subscription and pause.
			return Policy{}
		}
	}
	return p
}

// RetryConflict reports a step or enclosing retry that could repeat a side effect.
func (p Policy) RetryConflict(n *eusocia.Node, enclosing bool) string {
	if !p.RegionRetry && enclosing {
		return fmt.Sprintf("an enclosing retry could repeat the effects %q of step %q with a new idempotency key", n.Effects, n.ID)
	}
	if !p.Retry && Retries(n.Controls) {
		return fmt.Sprintf("retry could repeat the effects %q of step %q", n.Effects, n.ID)
	}
	return ""
}

func Retries(c eusocia.Controls) bool {
	return c.Retry != nil && c.Retry.AdditionalAttempts > 0
}
