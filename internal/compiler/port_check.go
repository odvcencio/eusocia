package compiler

import (
	"fmt"
	"sort"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

func checkOutputPorts(ir *eusocia.IR, opts Options) []eusocia.Diagnostic {
	if ir == nil || len(opts.Dialects) == 0 {
		return nil
	}

	declared := make(map[string]map[string]bool)
	for _, d := range opts.Dialects {
		if d == nil {
			continue
		}
		dName := strings.TrimSpace(d.ID().Name)
		schema := d.Schema()
		for kName, spec := range schema.Kinds {
			if len(spec.Outputs) == 0 {
				continue
			}
			set := make(map[string]bool, len(spec.Outputs)+3)
			for _, p := range spec.Outputs {
				if name := strings.TrimSpace(p.Name); name != "" {
					set[name] = true
				}
			}
			if len(set) == 0 {
				continue
			}
			// Runtime aliases added by execAdapter in target/local/execute.go.
			set["ok"] = true
			set["error"] = true
			if set["result"] {
				set["stdout"] = true
			}
			declared[dName+"\x00"+kName] = set
		}
	}
	if len(declared) == 0 {
		return nil
	}

	var allNodes []*eusocia.Node
	aliases := make(map[string]*eusocia.Node)
	ambiguous := make(map[string]bool)
	registerAlias := func(alias string, n *eusocia.Node) {
		if alias == "" || ambiguous[alias] {
			return
		}
		if prev, exists := aliases[alias]; exists && prev != n {
			delete(aliases, alias)
			ambiguous[alias] = true
			return
		}
		aliases[alias] = n
	}

	var collect func(r *eusocia.Region)
	collect = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		for i := range r.Nodes {
			n := &r.Nodes[i]
			allNodes = append(allNodes, n)
			registerAlias(n.ID, n)
			registerAlias(n.Label, n)
			parts := strings.Split(n.ID, ".")
			for j := 1; j < len(parts); j++ {
				registerAlias(strings.Join(parts[j:], "."), n)
			}
		}
		for i := range r.Children {
			collect(&r.Children[i])
		}
	}
	collect(&ir.Root)

	resolveRef := func(ident, port string) (*eusocia.Node, string) {
		if ident == "" || port == "" {
			return nil, ""
		}
		// Exact 2-segment match (e.g. Ident="step", Port="json").
		if n, ok := aliases[ident]; ok {
			p, _, _ := strings.Cut(port, ".")
			return n, p
		}
		// Multi-segment match where compiler split on the last dot
		// (e.g. Ident="step.json", Port="answer" or Ident="root.p.step.json", Port="answer").
		if strings.Contains(ident, ".") {
			parts := strings.Split(ident+"."+port, ".")
			for split := len(parts) - 2; split >= 1; split-- {
				nodeRef := strings.Join(parts[:split], ".")
				if n, ok := aliases[nodeRef]; ok {
					return n, parts[split]
				}
			}
		}
		return nil, ""
	}

	var diags []eusocia.Diagnostic
	for _, consumer := range allNodes {
		span := spanFromOrigin(consumer.Origin)
		var visit func(e eusocia.Expr)
		visit = func(e eusocia.Expr) {
			if e.Kind == eusocia.ExprPort && e.Ident != "" && e.Port != "" {
				upstream, portName := resolveRef(e.Ident, e.Port)
				if upstream != nil && portName != "" {
					key := strings.TrimSpace(upstream.Kind.Dialect) + "\x00" + upstream.Kind.Name
					valid := declared[key]
					if len(valid) > 0 && !valid[portName] {
						list := make([]string, 0, len(valid))
						for name := range valid {
							list = append(list, name)
						}
						sort.Strings(list)
						hint := "Valid output ports: " + strings.Join(list, ", ")
						if closest := closestPortName(portName, list); closest != "" {
							hint = fmt.Sprintf("Did you mean %q? Valid output ports: %s", closest, strings.Join(list, ", "))
						}
						nodeName := upstream.Label
						if nodeName == "" {
							nodeName = upstream.ID
						}
						kindName := upstream.Kind.Name
						if upstream.Kind.Dialect != "" {
							kindName = upstream.Kind.Dialect + "." + kindName
						}
						diags = append(diags, eusocia.Diagnostic{
							Code:     "EUS1205",
							Severity: eusocia.SeverityError,
							Message:  fmt.Sprintf("node %q (kind %s) has no output port %q", nodeName, kindName, portName),
							Hint:     hint,
							Primary:  span,
						})
					}
				}
			}
			if e.Left != nil {
				visit(*e.Left)
			}
			if e.Right != nil {
				visit(*e.Right)
			}
			for _, a := range e.Args {
				visit(a)
			}
			for _, a := range e.NamedArgs {
				visit(a)
			}
			for _, el := range e.List {
				visit(el)
			}
			for _, val := range e.Record {
				visit(val)
			}
		}

		for _, a := range consumer.Config {
			visit(a.Value)
		}
		for _, in := range consumer.Inputs {
			visit(in.Value)
		}
		if consumer.Controls.Condition != nil {
			visit(*consumer.Controls.Condition)
		}
		if consumer.Controls.Cache != nil {
			for _, k := range consumer.Controls.Cache.Key {
				visit(k)
			}
		}
	}
	return diags
}

func closestPortName(target string, candidates []string) string {
	best := ""
	bestDist := 3
	for _, c := range candidates {
		d := portEditDistance(strings.ToLower(target), strings.ToLower(c))
		if d < bestDist {
			bestDist = d
			best = c
		}
	}
	return best
}

func portEditDistance(a, b string) int {
	if a == b {
		return 0
	}
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := cur[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			cur[j] = m
		}
		prev = cur
	}
	return prev[len(rb)]
}
