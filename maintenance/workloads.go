package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
)

type workloadPair struct {
	first  string
	second string
}

func workloadGoals(grammar []byte) ([]goal, error) {
	files, err := filepath.Glob(filepath.Join("examples", "*.eus"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)

	allFeatures := make(map[string]bool)
	cooccurrences := make(map[workloadPair]bool)

	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		ir, ds, err := compile.Source(path, src, compile.Options{})
		if err != nil || eusocia.HasErrors(ds) {
			continue
		}
		features := workloadFeatures(ir)
		names := sortedFeatureNames(features)
		for _, name := range names {
			allFeatures[name] = true
		}
		for i := 0; i < len(names); i++ {
			for j := i + 1; j < len(names); j++ {
				cooccurrences[workloadPair{first: names[i], second: names[j]}] = true
			}
		}
	}

	names := sortedFeatureNames(allFeatures)
	var missing []workloadPair
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			pair := workloadPair{first: names[i], second: names[j]}
			if !cooccurrences[pair] {
				missing = append(missing, pair)
			}
		}
	}
	sort.Slice(missing, func(i, j int) bool {
		if missing[i].first != missing[j].first {
			return missing[i].first < missing[j].first
		}
		return missing[i].second < missing[j].second
	})

	sourceHash := digest(grammar)
	goals := make([]goal, 0, len(missing))
	for _, pair := range missing {
		pkg := "workload/" + pair.first + "+" + pair.second
		body := workloadPrompt(pair.first, pair.second)
		if _, err := os.Stat(filepath.Join("testdata", "workloads", digest([]byte(pkg))[:16]+".json")); !os.IsNotExist(err) {
			continue
		}
		goals = append(goals, goal{
			Design: &design{
				Evidence: digest([]byte(pkg)),
				Marker:   pair.first,
				Operator: pair.second,
				Body:     body,
			},
			File:       grammarFile,
			Package:    pkg,
			End:        len(grammar),
			SourceHash: sourceHash,
			Signal: signal{
				Kind:        "explore",
				Target:      "eusocia/" + pkg,
				Occurrences: 1,
			},
		})
	}
	return goals, nil
}

func coversPair(src string, a string, b string) bool {
	ir, ds, err := compile.Source("workload.eus", []byte(src), compile.Options{})
	if err != nil || eusocia.HasErrors(ds) {
		return false
	}
	features := workloadFeatures(ir)
	return features[a] && features[b]
}

func workloadFeatures(ir *eusocia.IR) map[string]bool {
	features := make(map[string]bool)
	if ir == nil {
		return features
	}
	if len(ir.Inputs) > 0 {
		features["params"] = true
	}

	var visitExpr func(eusocia.Expr)
	visitExpr = func(expr eusocia.Expr) {
		switch expr.Callee {
		case "manifest", "group_by", "batches", "glob", "file_pairs":
			addWorkloadFeature(features, "builtin_", expr.Callee)
		}
		for _, arg := range expr.Args {
			visitExpr(arg)
		}
		for _, arg := range expr.NamedArgs {
			visitExpr(arg)
		}
		if expr.Left != nil {
			visitExpr(*expr.Left)
		}
		if expr.Right != nil {
			visitExpr(*expr.Right)
		}
		for _, item := range expr.List {
			visitExpr(item)
		}
		for _, item := range expr.Record {
			visitExpr(item)
		}
	}

	var visitControls func(eusocia.Controls)
	visitControls = func(controls eusocia.Controls) {
		if controls.Timeout != nil {
			features["control_timeout"] = true
		}
		if controls.Retry != nil {
			features["retries"] = true
		}
		if controls.Cache != nil {
			features["control_cache"] = true
			for _, expr := range controls.Cache.Key {
				visitExpr(expr)
			}
		}
		if controls.Budget != nil {
			features["control_budget"] = true
		}
		if controls.Concurrency != nil {
			features["control_concurrency"] = true
		}
		if controls.Condition != nil {
			features["control_condition"] = true
			visitExpr(*controls.Condition)
		}
	}

	var visitAttributes func([]eusocia.Attribute)
	visitAttributes = func(attributes []eusocia.Attribute) {
		for _, attribute := range attributes {
			visitExpr(attribute.Value)
		}
	}

	var visitOutputs func([]eusocia.Output)
	visitOutputs = func(outputs []eusocia.Output) {
		for _, output := range outputs {
			if output.Value != nil {
				visitExpr(*output.Value)
			}
		}
	}

	var visitRegion func(eusocia.Region)
	visitRegion = func(region eusocia.Region) {
		if string(region.Kind) != "" && string(region.Kind) != "graph" {
			addWorkloadFeature(features, "region_", string(region.Kind))
		}
		visitControls(region.Controls)
		visitAttributes(region.Config)
		visitOutputs(region.Exports)
		if region.Collection != nil {
			visitExpr(*region.Collection)
		}
		if region.Seed != nil {
			visitExpr(*region.Seed)
		}
		if region.Yield != nil {
			visitExpr(*region.Yield)
		}
		if region.ExitCond != nil {
			visitExpr(*region.ExitCond)
		}
		for _, edge := range region.Edges {
			if edge.Guard != nil {
				visitExpr(*edge.Guard)
			}
		}
		for _, node := range region.Nodes {
			addWorkloadFeature(features, "node_", node.Kind.Name)
			visitControls(node.Controls)
			visitAttributes(node.Config)
			for _, input := range node.Inputs {
				visitExpr(input.Value)
			}
			visitOutputs(node.Outputs)
		}
		for _, child := range region.Children {
			visitRegion(child)
		}
	}

	visitRegion(ir.Root)
	return features
}

func addWorkloadFeature(features map[string]bool, prefix, name string) {
	name = sanitizeWorkloadFeature(name)
	if name != "" {
		features[prefix+name] = true
	}
}

func sanitizeWorkloadFeature(name string) string {
	var b strings.Builder
	underscore := false
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			underscore = false
			continue
		}
		if !underscore && b.Len() > 0 {
			b.WriteByte('_')
			underscore = true
		}
	}
	return strings.TrimRight(b.String(), "_")
}

func sortedFeatureNames(features map[string]bool) []string {
	names := make([]string, 0, len(features))
	for name, present := range features {
		if present {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

const workloadBrief = `Synthesize one novel, useful compile-only Eusocia workflow that pairs two features observed independently in bundled recipes. Use the exact feature keys supplied below and make their combination meaningful; do not merely list them.

Feature mapping from workloadFeatures: params means an input parameter exists; builtin_manifest maps to manifest(...); builtin_group_by to group_by(...); builtin_batches to batches(...); builtin_glob to glob(...); builtin_file_pairs to file_pairs(...); control_timeout to a timeout control; retries to retry/backoff; control_cache to cache control; control_budget to budget control; control_concurrency to concurrency control. Other builtin_ keys map to the correspondingly named builtin.

Valid syntax examples:
param source: string = "examples/orders.csv"
pipeline "orders" {
  for_each market in group_by(manifest(source, required = ["region", "order_id"]), "region") {
    for_each batch in batches(market.rows, 2) {
      exec "report" {
        argv = ["printf", "%s batch %s: %s orders\n", market.key, batch.index, batch.count]
      }
    }
  }
}
param limit: duration = 1m30s
exec "hello" {
  argv = ["echo", "Hello, Eusocia!"]
  timeout = limit
}

Return strict JSON with exactly two string keys: "why" and "recipe". why must be 20–350 bytes. recipe must be under 3000 bytes and contain syntactically valid Eusocia source. No markdown. In the recipe, exec argv may use only echo or printf; approve is allowed, but every approve must have an explicit after edge to an exec in the same region. If using a manifest, use examples/orders.csv and require region and order_id. An approval gate can be written as approve "review" { message = "Ready?" } and an exec in that same block must have after review. region_scatter means for_each. Keep the workflow compile-only: do not run commands or access, modify, or expose user data. The controller owns tests and user data; workers never execute anything.`

func workloadPrompt(first, second string) string {
	return workloadBrief + "\nPair these independently observed workloadFeatures keys: " + first + " and " + second + "."
}
