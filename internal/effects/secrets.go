package effects

import (
	"slices"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

// SecretValue also checks collections of typed values from bound parameters.
func SecretValue(v eusocia.Value) bool {
	return v.Kind == eusocia.ValueSecretRef || slices.ContainsFunc(v.List, SecretValue) || SecretBindings(v.Map)
}

func SecretBindings(values map[string]eusocia.Value) bool {
	for _, v := range values {
		if SecretValue(v) {
			return true
		}
	}
	return false
}

// NodeContainsSecret inspects expressions without resolving any secret.
func NodeContainsSecret(n *eusocia.Node) bool {
	for _, a := range n.Config {
		if ContainsSecret(a.Value) {
			return true
		}
	}
	for _, in := range n.Inputs {
		if ContainsSecret(in.Value) {
			return true
		}
	}
	if n.Controls.Cache != nil {
		for _, k := range n.Controls.Cache.Key {
			if ContainsSecret(k) {
				return true
			}
		}
	}
	if n.Controls.Condition != nil && ContainsSecret(*n.Controls.Condition) {
		return true
	}
	return false
}

// ContainsSecret reports whether an IR expression contains a secret
// reference or a secret(...) call anywhere inside it.
func ContainsSecret(e eusocia.Expr) bool {
	if e.Literal != nil && SecretValue(*e.Literal) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(e.Callee), "secret") {
		return true
	}
	if e.Left != nil && ContainsSecret(*e.Left) {
		return true
	}
	if e.Right != nil && ContainsSecret(*e.Right) {
		return true
	}
	for _, a := range e.Args {
		if ContainsSecret(a) {
			return true
		}
	}
	for _, a := range e.NamedArgs {
		if ContainsSecret(a) {
			return true
		}
	}
	for _, el := range e.List {
		if ContainsSecret(el) {
			return true
		}
	}
	for _, val := range e.Record {
		if ContainsSecret(val) {
			return true
		}
	}
	return false
}
