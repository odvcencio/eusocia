package compiler

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/internal/ast"
	"github.com/odvcencio/eusocia/internal/parser"
)

// --- helpers ---------------------------------------------------------------

func parseSource(t *testing.T, filename, src string) *ast.File {
	t.Helper()
	res, err := parser.Parse(filename, []byte(src))
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	defer res.Close()
	if eusocia.HasErrors(res.Diagnostics) {
		t.Fatalf("parse %s diagnostics: %v", filename, res.Diagnostics)
	}
	file, diags := ast.DecodeTree(filename, res.Source, res.Tree, res.Language)
	if eusocia.HasErrors(diags) {
		t.Fatalf("decode %s diagnostics: %v", filename, diags)
	}
	return file
}

func compileSource(t *testing.T, src string, opts Options) (*eusocia.IR, []eusocia.Diagnostic) {
	t.Helper()
	file := parseSource(t, "test.eus", src)
	return Compile(file, opts)
}

func parseExample(t *testing.T, name string) *ast.File {
	t.Helper()
	src, err := os.ReadFile("../../testdata/examples/" + name)
	if err != nil {
		t.Fatalf("read example %s: %v", name, err)
	}
	res, err := parser.Parse(name, src)
	if err != nil {
		t.Fatalf("parse example %s: %v", name, err)
	}
	defer res.Close()
	if eusocia.HasErrors(res.Diagnostics) {
		t.Fatalf("parse example %s diagnostics: %v", name, res.Diagnostics)
	}
	file, diags := ast.DecodeTree(name, res.Source, res.Tree, res.Language)
	if eusocia.HasErrors(diags) {
		t.Fatalf("decode example %s diagnostics: %v", name, diags)
	}
	return file
}

func hasCode(diags []eusocia.Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func findDiag(diags []eusocia.Diagnostic, code string) (eusocia.Diagnostic, bool) {
	for _, d := range diags {
		if d.Code == code {
			return d, true
		}
	}
	return eusocia.Diagnostic{}, false
}

func assertNoErrors(t *testing.T, diags []eusocia.Diagnostic) {
	t.Helper()
	if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected errors: %v", diags)
	}
}

func formatDiags(diags []eusocia.Diagnostic) string {
	parts := make([]string, len(diags))
	for i, d := range diags {
		parts[i] = d.Format()
	}
	return strings.Join(parts, "\n")
}

// findRegions returns every region (including root) matching kind.
func findRegions(r *eusocia.Region, kind eusocia.RegionKind) []eusocia.Region {
	var out []eusocia.Region
	if r.Kind == kind {
		out = append(out, *r)
	}
	for i := range r.Children {
		out = append(out, findRegions(&r.Children[i], kind)...)
	}
	return out
}

func findNodes(r *eusocia.Region) []eusocia.Node {
	var out []eusocia.Node
	out = append(out, r.Nodes...)
	for i := range r.Children {
		out = append(out, findNodes(&r.Children[i])...)
	}
	return out
}

func findNode(r *eusocia.Region, dialect, kind string) (eusocia.Node, bool) {
	for _, n := range findNodes(r) {
		if n.Kind.Dialect == dialect && n.Kind.Name == kind {
			return n, true
		}
	}
	return eusocia.Node{}, false
}

func configValue(n eusocia.Node, name string) (eusocia.Expr, bool) {
	for _, a := range n.Config {
		if a.Name == name {
			return a.Value, true
		}
	}
	return eusocia.Expr{}, false
}

// --- BYO adapter dialects for polyglot.eus ---------------------------------

func polyglotDialects() []eusocia.Dialect {
	rust := stdio.ManifestDialect(eusocia.AdapterManifest{
		Version: eusocia.AdapterVersion, Name: "rust-adapter", Dialect: "rust", DialectVersion: "1",
		Kinds: []eusocia.AdapterKindManifest{{
			Name: "cargo", RequiresLabel: true,
			Attributes: map[string]eusocia.AdapterAttrManifest{
				"package": {Type: "string"},
				"profile": {Type: "string"},
				"outputs": {Type: "map<string,artifact>"},
			},
			Outputs: []eusocia.AdapterPortManifest{{Name: "bin", Type: "artifact"}},
		}},
	})
	py := stdio.ManifestDialect(eusocia.AdapterManifest{
		Version: eusocia.AdapterVersion, Name: "py-adapter", Dialect: "py", DialectVersion: "1",
		Kinds: []eusocia.AdapterKindManifest{{
			Name: "uv", RequiresLabel: true,
			Attributes: map[string]eusocia.AdapterAttrManifest{
				"script":  {Type: "string"},
				"python":  {Type: "string"},
				"input":   {Type: "artifact"},
				"outputs": {Type: "map<string,artifact>"},
			},
			Outputs: []eusocia.AdapterPortManifest{{Name: "metrics", Type: "artifact"}},
		}},
	})
	bun := stdio.ManifestDialect(eusocia.AdapterManifest{
		Version: eusocia.AdapterVersion, Name: "bun-adapter", Dialect: "bun", DialectVersion: "1",
		Kinds: []eusocia.AdapterKindManifest{{
			Name: "run", RequiresLabel: true,
			Attributes: map[string]eusocia.AdapterAttrManifest{
				"argv": {Type: "list<string>"},
			},
		}},
	})
	return []eusocia.Dialect{rust, py, bun}
}

// --- examples ---------------------------------------------------------------

func TestCompileExamples(t *testing.T) {
	tests := []struct {
		name string
		opts Options
	}{
		{name: "release.eus"},
		{name: "ci.eus"},
		{name: "repair.eus"},
		{name: "repositories.eus"},
		{name: "polyglot.eus", opts: Options{Dialects: polyglotDialects()}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			file := parseExample(t, tc.name)
			ir, diags := Compile(file, tc.opts)
			assertNoErrors(t, diags)
			if ir == nil {
				t.Fatal("Compile returned nil IR")
			}
			if ir.Version != eusocia.IRVersion {
				t.Errorf("Version = %q, want %q", ir.Version, eusocia.IRVersion)
			}
			if ir.Root.ID == "" {
				t.Error("root region has empty ID")
			}
			// repositories.eus expands to (empty) stage regions only:
			// its stage blocks are regions, not leaf nodes, so it may
			// legitimately contain no leaf nodes.
			if tc.name != "repositories.eus" && len(findNodes(&ir.Root)) == 0 {
				t.Error("expected at least one node in IR")
			}
		})
	}
}

func TestCompileReleaseExampleStructure(t *testing.T) {
	file := parseExample(t, "release.eus")
	ir, diags := Compile(file, Options{})
	assertNoErrors(t, diags)

	if ir.Lifecycle == nil {
		t.Fatal("expected lifecycle config")
	}
	if ir.Lifecycle.Version != "2026.12" || ir.Lifecycle.Status != eusocia.LifecycleActive {
		t.Errorf("lifecycle = %+v", ir.Lifecycle)
	}
	if ir.Lifecycle.SunsetAfter == nil || *ir.Lifecycle.SunsetAfter != 90*24*time.Hour {
		t.Errorf("sunset_after = %v, want 90d", ir.Lifecycle.SunsetAfter)
	}
	if ir.Lifecycle.Retention == nil {
		t.Fatal("expected retention policy")
	}
	ret := ir.Lifecycle.Retention
	if ret.KeepDetailedRuns != 20 || ret.KeepDetailedFor != 30*24*time.Hour || ret.RollupBy != "env" || ret.ArchiveSource != eusocia.ArchiveHash {
		t.Errorf("retention = %+v", ret)
	}

	if ir.Telemetry == nil {
		t.Fatal("expected telemetry config")
	}
	tel := ir.Telemetry
	if !tel.CaptureEnvironment || !tel.CaptureStepTimings || !tel.CaptureCosts {
		t.Errorf("telemetry = %+v", tel)
	}
	if tel.SlowStepWarn == nil || *tel.SlowStepWarn != 30*time.Second {
		t.Errorf("slow_step_warn = %v, want 30s", tel.SlowStepWarn)
	}
	if tel.Tags["team"] != "platform" {
		t.Errorf("telemetry tags = %v", tel.Tags)
	}

	scatters := findRegions(&ir.Root, eusocia.RegionScatter)
	if len(scatters) != 1 {
		t.Fatalf("scatter regions = %d, want 1", len(scatters))
	}
	if scatters[0].MaxBound != 8 {
		t.Errorf("scatter MaxBound = %d, want 8", scatters[0].MaxBound)
	}
	if scatters[0].Collection == nil || scatters[0].Collection.Kind != eusocia.ExprPort || scatters[0].Collection.Ident != "scope" || scatters[0].Collection.Port != "slices" {
		t.Errorf("scatter collection = %+v", scatters[0].Collection)
	}
	if _, ok := findNode(&ir.Root, "core", "approve"); !ok {
		t.Error("expected approve node")
	}
}

func TestCompileCIExampleStructure(t *testing.T) {
	file := parseExample(t, "ci.eus")
	ir, diags := Compile(file, Options{})
	assertNoErrors(t, diags)

	matrices := findRegions(&ir.Root, eusocia.RegionMatrix)
	if len(matrices) != 1 {
		t.Fatalf("matrix regions = %d, want 1", len(matrices))
	}
	if matrices[0].Collection == nil || matrices[0].Collection.Kind != eusocia.ExprRecord {
		t.Errorf("matrix collection = %+v", matrices[0].Collection)
	}
	if matrices[0].MaxBound != 4 {
		t.Errorf("matrix MaxBound = %d, want 4 (2 os x 2 runner)", matrices[0].MaxBound)
	}

	// The cache block attaches to the enclosing swarm region.
	caches := []eusocia.CachePolicy{}
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		if r.Controls.Cache != nil {
			caches = append(caches, *r.Controls.Cache)
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	walk(&ir.Root)
	if len(caches) != 1 || len(caches[0].Paths) != 1 || caches[0].Paths[0] != ".cache/go-build" {
		t.Errorf("cache policies = %+v", caches)
	}

	exec, ok := findNode(&ir.Root, "core", "exec")
	if !ok {
		t.Fatal("expected exec node")
	}
	// findNode returns the first exec (stage tests); check either has argv.
	argv, hasArgv := configValue(exec, "argv")
	if !hasArgv || argv.Kind != eusocia.ExprList {
		t.Errorf("exec argv = %+v (present=%v)", argv, hasArgv)
	}
}

func TestCompileRepairExampleStructure(t *testing.T) {
	file := parseExample(t, "repair.eus")
	ir, diags := Compile(file, Options{})
	assertNoErrors(t, diags)

	races := findRegions(&ir.Root, eusocia.RegionRace)
	if len(races) != 1 {
		t.Fatalf("race regions = %d, want 1", len(races))
	}
	loops := findRegions(&ir.Root, eusocia.RegionLoop)
	if len(loops) != 1 {
		t.Fatalf("loop regions = %d, want 1", len(loops))
	}
	loop := loops[0]
	if loop.MaxBound != 3 {
		t.Errorf("loop MaxBound = %d, want 3", loop.MaxBound)
	}
	if loop.Seed == nil || loop.Seed.Kind != eusocia.ExprPort || loop.Seed.Ident != "baseline" || loop.Seed.Port != "report" {
		t.Errorf("loop seed = %+v", loop.Seed)
	}
	if loop.ExitCond == nil || loop.ExitCond.Kind != eusocia.ExprPort || loop.ExitCond.Ident != "state" || loop.ExitCond.Port != "ok" {
		t.Errorf("loop exit condition = %+v", loop.ExitCond)
	}

	worker, ok := findNode(&ir.Root, "core", "worker")
	if !ok {
		t.Fatal("expected worker node")
	}
	if worker.Controls.Retry == nil {
		t.Fatal("expected retry policy on worker")
	}
	retry := worker.Controls.Retry
	if retry.AdditionalAttempts != 2 || retry.InitialBackoff != 5*time.Second {
		t.Errorf("retry = %+v, want 2 attempts with 5s backoff", retry)
	}
	if retry.Fallback == nil || retry.Fallback.Callee.Name != "model" {
		t.Errorf("retry fallback = %+v, want model(...)", retry.Fallback)
	}
}

func TestCompileRepositoriesExampleStructure(t *testing.T) {
	file := parseExample(t, "repositories.eus")
	ir, diags := Compile(file, Options{})
	assertNoErrors(t, diags)

	if len(ir.Inputs) != 2 {
		t.Fatalf("inputs = %d, want 2 params", len(ir.Inputs))
	}
	if ir.Inputs[0].Name != "owner" || ir.Inputs[0].Type.Kind != eusocia.TypeString {
		t.Errorf("input[0] = %+v", ir.Inputs[0])
	}
	if ir.Inputs[0].Default == nil || ir.Inputs[0].Default.String != "m31labs" {
		t.Errorf("owner default = %+v", ir.Inputs[0].Default)
	}
	if ir.Inputs[1].Name != "repos" || ir.Inputs[1].Default == nil || len(ir.Inputs[1].Default.List) != 2 {
		t.Errorf("repos input = %+v", ir.Inputs[1])
	}

	// The for loop over the static repos list expands once per element.
	stages := findRegions(&ir.Root, eusocia.RegionStage)
	if len(stages) != 2 {
		t.Fatalf("stage regions = %d, want 2 expanded stages (%v)", len(stages), diags)
	}
	if stages[0].ID == stages[1].ID {
		t.Errorf("expanded stage IDs collide: %q", stages[0].ID)
	}
}

func TestCompilePolyglotExampleStructure(t *testing.T) {
	file := parseExample(t, "polyglot.eus")
	ir, diags := Compile(file, Options{Dialects: polyglotDialects()})
	assertNoErrors(t, diags)

	for _, want := range []struct{ dialect, kind string }{
		{"rust", "cargo"}, {"py", "uv"}, {"bun", "run"}, {"core", "verify"}, {"core", "join"},
	} {
		if _, ok := findNode(&ir.Root, want.dialect, want.kind); !ok {
			t.Errorf("expected node %s.%s", want.dialect, want.kind)
		}
	}

	pipeEdges := 0
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		for _, e := range r.Edges {
			if e.Kind == eusocia.EdgePipe {
				pipeEdges++
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	walk(&ir.Root)
	// head->uv, uv->bun, uv->verify, bun->join, verify->join.
	if pipeEdges != 5 {
		t.Errorf("pipe edges = %d, want 5\n%s", pipeEdges, formatDiags(diags))
	}

	// Dialect references include the BYO dialects and core.
	seen := map[string]bool{}
	for _, ref := range ir.Dialects {
		seen[ref.Name] = true
	}
	for _, want := range []string{"rust", "py", "bun", "core"} {
		if !seen[want] {
			t.Errorf("IR dialects missing %q: %v", want, ir.Dialects)
		}
	}
}

func TestSunsetExample(t *testing.T) {
	file := parseExample(t, "sunset_example.eus")
	ir, diags := Compile(file, Options{AllowSunset: false})
	if ir == nil || ir.Lifecycle == nil {
		t.Fatalf("expected lifecycle in IR, diags: %s", formatDiags(diags))
	}
	if ir.Lifecycle.Status != eusocia.LifecycleSunset {
		t.Errorf("status = %q, want sunset", ir.Lifecycle.Status)
	}
	d, ok := findDiag(diags, "EUS1702")
	if !ok {
		t.Fatalf("expected EUS1702, got:\n%s", formatDiags(diags))
	}
	if d.Severity != eusocia.SeverityError {
		t.Errorf("EUS1702 severity = %q, want error", d.Severity)
	}
	if d.Hint != "Pass --allow-sunset to inspect or archive a sunset configuration" {
		t.Errorf("EUS1702 hint = %q", d.Hint)
	}

	_, diags = Compile(file, Options{AllowSunset: true})
	assertNoErrors(t, diags)
	if hasCode(diags, "EUS1702") {
		t.Errorf("unexpected EUS1702 with AllowSunset=true:\n%s", formatDiags(diags))
	}
}

func TestSemanticHashDeterministicAcrossCompiles(t *testing.T) {
	h1, diags1 := func() (string, []eusocia.Diagnostic) {
		ir, diags := Compile(parseExample(t, "release.eus"), Options{})
		assertNoErrors(t, diags)
		h, err := ir.SemanticHash()
		if err != nil {
			t.Fatalf("SemanticHash: %v", err)
		}
		return h, diags
	}()
	_ = diags1
	ir2, diags2 := Compile(parseExample(t, "release.eus"), Options{})
	assertNoErrors(t, diags2)
	h2, err := ir2.SemanticHash()
	if err != nil {
		t.Fatalf("SemanticHash: %v", err)
	}
	if h1 != h2 {
		t.Errorf("semantic hash differs across compiles: %s vs %s", h1, h2)
	}
}

func TestSequentialRegionSemanticHashSensitive(t *testing.T) {
	makeIR := func(kind eusocia.RegionKind) *eusocia.IR {
		return &eusocia.IR{
			Version: eusocia.IRVersion,
			Root: eusocia.Region{
				ID:   "root",
				Kind: kind,
				Nodes: []eusocia.Node{
					{ID: "a", Kind: eusocia.KindRef{Dialect: "core", Name: "run"}},
					{ID: "b", Kind: eusocia.KindRef{Dialect: "core", Name: "run"}},
				},
				Children: []eusocia.Region{
					{ID: "root.x", Kind: eusocia.RegionStage},
					{ID: "root.y", Kind: eusocia.RegionStage},
				},
			},
		}
	}
	hash := func(ir *eusocia.IR) string {
		t.Helper()
		h, err := ir.SemanticHash()
		if err != nil {
			t.Fatalf("SemanticHash: %v", err)
		}
		return h
	}

	seqSwapped := makeIR(eusocia.RegionSeq)
	seqSwapped.Root.Nodes[0], seqSwapped.Root.Nodes[1] = seqSwapped.Root.Nodes[1], seqSwapped.Root.Nodes[0]
	if hash(makeIR(eusocia.RegionSeq)) == hash(seqSwapped) {
		t.Error("RegionSeq node order: swapping nodes did not change SemanticHash")
	}
	seqChildrenSwapped := makeIR(eusocia.RegionSeq)
	seqChildrenSwapped.Root.Children[0], seqChildrenSwapped.Root.Children[1] = seqChildrenSwapped.Root.Children[1], seqChildrenSwapped.Root.Children[0]
	if hash(makeIR(eusocia.RegionSeq)) == hash(seqChildrenSwapped) {
		t.Error("RegionSeq child order: swapping children did not change SemanticHash")
	}

	graphSwapped := makeIR(eusocia.RegionGraph)
	graphSwapped.Root.Nodes[0], graphSwapped.Root.Nodes[1] = graphSwapped.Root.Nodes[1], graphSwapped.Root.Nodes[0]
	graphSwapped.Root.Children[0], graphSwapped.Root.Children[1] = graphSwapped.Root.Children[1], graphSwapped.Root.Children[0]
	if hash(makeIR(eusocia.RegionGraph)) != hash(graphSwapped) {
		t.Error("RegionGraph node/child order: swapping changed SemanticHash, want same")
	}
}

func TestDedupeDiagsRetainsDistinctSpansAndSeverities(t *testing.T) {
	base := eusocia.Diagnostic{
		Code:     "EUS9999",
		Severity: eusocia.SeverityError,
		Message:  "same problem",
		Primary:  eusocia.Span{File: "test.eus", StartLine: 3, StartCol: 2, EndLine: 3, EndCol: 9},
	}
	diffLine := base
	diffLine.Primary.StartLine = 4
	diffLine.Primary.EndLine = 4
	diffCol := base
	diffCol.Primary.StartCol = 5
	diffEnd := base
	diffEnd.Primary.EndLine = 5
	diffEndCol := base
	diffEndCol.Primary.EndCol = 10
	diffSeverity := base
	diffSeverity.Severity = eusocia.SeverityWarning
	diffMessage := base
	diffMessage.Message = "other problem"

	in := []eusocia.Diagnostic{base, base, diffLine, diffCol, diffEnd, diffEndCol, diffSeverity, diffMessage, diffLine}
	got := dedupeDiags(in)
	if len(got) != 7 {
		t.Fatalf("dedupeDiags retained %d diagnostics, want 7:\n%s", len(got), formatDiags(got))
	}
	// First occurrence wins and order is preserved; exact duplicates drop.
	want := []eusocia.Diagnostic{base, diffLine, diffCol, diffEnd, diffEndCol, diffSeverity, diffMessage}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("got[%d] = %s (%+v), want %s (%+v)", i, got[i].Format(), got[i].Primary, want[i].Format(), want[i].Primary)
		}
	}
}

func TestMatrixAxesSortedDeterminism(t *testing.T) {
	// Axes are visited in sorted key order (a_axis before z_axis), so the
	// expansion stops after a_axis (3 > MaxExpand 2) on every run instead
	// of depending on Go map iteration order.
	src := `
pipeline "p" {
  matrix "m" {
    axes = { z_axis = ["x", "y"], a_axis = ["1", "2", "3"] }
  }
}
`
	for i := 0; i < 20; i++ {
		ir, diags := compileSource(t, src, Options{MaxExpand: 2})
		matrices := findRegions(&ir.Root, eusocia.RegionMatrix)
		if len(matrices) != 1 {
			t.Fatalf("iteration %d: matrix regions = %d, want 1:\n%s", i, len(matrices), formatDiags(diags))
		}
		if matrices[0].MaxBound != 3 {
			t.Fatalf("iteration %d: matrix MaxBound = %d, want 3 (a_axis first, early stop at MaxExpand)\n%s", i, matrices[0].MaxBound, formatDiags(diags))
		}
	}
}

// --- dedicated diagnostic tests --------------------------------------------

func TestUnknownDialectEUS1101(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  nosuch.cargo "x" {
    package = "demo"
  }
}
`, Options{})
	if !hasCode(diags, "EUS1101") {
		t.Fatalf("expected EUS1101, got:\n%s", formatDiags(diags))
	}

	// Also via a use declaration naming an unregistered dialect.
	_, diags = compileSource(t, `
use nosuch
pipeline "p" {
  stage "s" {}
}
`, Options{})
	if !hasCode(diags, "EUS1101") {
		t.Fatalf("expected EUS1101 for use decl, got:\n%s", formatDiags(diags))
	}
}

func TestUnknownAttributeSpellingEUS1103(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  worker "w" {
    model = "primary"
    timout = 5s
  }
}
`, Options{})
	d, ok := findDiag(diags, "EUS1103")
	if !ok {
		t.Fatalf("expected EUS1103, got:\n%s", formatDiags(diags))
	}
	if !strings.Contains(d.Message, `Did you mean "timeout"?`) {
		t.Errorf("EUS1103 message %q does not contain spelling suggestion", d.Message)
	}
}

func TestSecretMessageEUS1204(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  approve "ship" {
    message = secret("APPROVAL_TOKEN")
  }
}
`, Options{})
	if !hasCode(diags, "EUS1204") {
		t.Fatalf("expected EUS1204, got:\n%s", formatDiags(diags))
	}

	// Secret flowing into telemetry tags is also EUS1204.
	_, diags = compileSource(t, `
telemetry {
  tags = { token = secret("TAG_TOKEN") }
}
pipeline "p" {
  stage "s" {}
}
`, Options{})
	if !hasCode(diags, "EUS1204") {
		t.Fatalf("expected EUS1204 for telemetry tag, got:\n%s", formatDiags(diags))
	}
}

func TestDependencyCycleEUS1302(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  stage "a" {
    after b
  }
  stage "b" {
    after a
  }
}
`, Options{})
	d, ok := findDiag(diags, "EUS1302")
	if !ok {
		t.Fatalf("expected EUS1302, got:\n%s", formatDiags(diags))
	}
	if !strings.Contains(d.Message, "->") {
		t.Errorf("cycle witness %q does not contain a path", d.Message)
	}
}

func TestRecursiveTemplateEUS1401(t *testing.T) {
	_, diags := compileSource(t, `
template spin(x: string) {
  stage "s" {
    exec "e" {
      argv = ["echo", x]
    }
  }
  spin(x)
}

pipeline "p" {
  spin("hi")
}
`, Options{})
	if !hasCode(diags, "EUS1401") {
		t.Fatalf("expected EUS1401 for recursive template, got:\n%s", formatDiags(diags))
	}
}

func TestRecursiveFnEUS1401(t *testing.T) {
	_, diags := compileSource(t, `
fn forever(x: string) -> string = forever(x)

pipeline "p" {
  shell "s" {
    command = `+"`echo hi`"+`
    notes = forever("x")
  }
}
`, Options{})
	if !hasCode(diags, "EUS1401") {
		t.Fatalf("expected EUS1401 for recursive fn, got:\n%s", formatDiags(diags))
	}
}

func TestLoopMaxEUS1404(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  loop "l"(max = 0) {
    stage "s" {}
  } until done
}
`, Options{})
	if !hasCode(diags, "EUS1404") {
		t.Fatalf("expected EUS1404, got:\n%s", formatDiags(diags))
	}

	// Missing max entirely is also EUS1404.
	_, diags = compileSource(t, `
pipeline "p" {
  loop "l" {
    stage "s" {}
  } until done
}
`, Options{})
	if !hasCode(diags, "EUS1404") {
		t.Fatalf("expected EUS1404 for missing max, got:\n%s", formatDiags(diags))
	}
}

func TestScatterMaxEUS1405(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  scatter "s" {
    stage "a" {}
  }
}
`, Options{})
	if !hasCode(diags, "EUS1405") {
		t.Fatalf("expected EUS1405 for missing scatter max, got:\n%s", formatDiags(diags))
	}
}

func TestSecretCacheKeyEUS1504(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  cache {
    key = secret("CACHE_TOKEN")
    paths = [".cache"]
  }
  stage "s" {}
}
`, Options{})
	if !hasCode(diags, "EUS1504") {
		t.Fatalf("expected EUS1504, got:\n%s", formatDiags(diags))
	}

	// Secret reaching a cache key through a let binding is also caught.
	_, diags = compileSource(t, `
let token = secret("CACHE_TOKEN")
pipeline "p" {
  cache {
    key = token
    paths = [".cache"]
  }
  stage "s" {}
}
`, Options{})
	if !hasCode(diags, "EUS1504") {
		t.Fatalf("expected EUS1504 via let, got:\n%s", formatDiags(diags))
	}
}

func TestDeprecatedLifecycleEUS1701(t *testing.T) {
	_, diags := compileSource(t, `
lifecycle {
  version = "2026.01"
  status = "deprecated"
  replaced_by = "release.eus"
  sunset_after = 30d
}
pipeline "p" {
  stage "s" {}
}
`, Options{})
	d, ok := findDiag(diags, "EUS1701")
	if !ok {
		t.Fatalf("expected EUS1701, got:\n%s", formatDiags(diags))
	}
	if d.Severity != eusocia.SeverityWarning {
		t.Errorf("EUS1701 severity = %q, want warning", d.Severity)
	}
	if !strings.Contains(d.Message, "replaced_by") || !strings.Contains(d.Message, "sunset") {
		t.Errorf("EUS1701 message %q should mention replaced_by and the sunset window", d.Message)
	}
	assertNoErrors(t, diags)
}

func TestSunsetLifecycleEUS1702(t *testing.T) {
	src := `
lifecycle {
  version = "2025.01"
  status = "sunset"
  replaced_by = "ci.eus"
}
pipeline "p" {
  stage "s" {}
}
`
	_, diags := compileSource(t, src, Options{AllowSunset: false})
	d, ok := findDiag(diags, "EUS1702")
	if !ok {
		t.Fatalf("expected EUS1702, got:\n%s", formatDiags(diags))
	}
	if d.Severity != eusocia.SeverityError {
		t.Errorf("EUS1702 severity = %q, want error", d.Severity)
	}
	if !strings.Contains(d.Hint, "allow-sunset") {
		t.Errorf("EUS1702 hint = %q", d.Hint)
	}

	_, diags = compileSource(t, src, Options{AllowSunset: true})
	assertNoErrors(t, diags)
	if hasCode(diags, "EUS1702") {
		t.Errorf("unexpected EUS1702 with AllowSunset=true:\n%s", formatDiags(diags))
	}
}

func TestInvalidLifecycleEUS1703(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{
			name: "bogus status",
			src: `
lifecycle {
  status = "retired"
}
pipeline "p" { stage "s" {} }
`,
		},
		{
			name: "negative keep_detailed_runs",
			src: `
lifecycle {
  status = "active"
  retention {
    keep_detailed_runs = -1
  }
}
pipeline "p" { stage "s" {} }
`,
		},
		{
			name: "bogus archive_source",
			src: `
lifecycle {
  status = "active"
  retention {
    archive_source = "zip"
  }
}
pipeline "p" { stage "s" {} }
`,
		},
		{
			name: "negative sunset_after via IR",
			src:  ``, // handled separately below
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.src == "" {
				negative := -time.Hour
				ir := &eusocia.IR{
					Version:   eusocia.IRVersion,
					Root:      eusocia.Region{ID: "root", Kind: eusocia.RegionGraph},
					Lifecycle: &eusocia.LifecycleConfig{Status: eusocia.LifecycleActive, SunsetAfter: &negative},
				}
				diags := Validate(ir, Options{})
				if !hasCode(diags, "EUS1703") {
					t.Fatalf("expected EUS1703, got:\n%s", formatDiags(diags))
				}
				return
			}
			_, diags := compileSource(t, tc.src, Options{})
			if !hasCode(diags, "EUS1703") {
				t.Fatalf("expected EUS1703, got:\n%s", formatDiags(diags))
			}
		})
	}
}

// fakeTarget is a test eusocia.Target with configurable capabilities.
type fakeTarget struct {
	id   string
	caps eusocia.Capabilities
}

func (f fakeTarget) ID() string                         { return f.id }
func (f fakeTarget) Capabilities() eusocia.Capabilities { return f.caps }
func (f fakeTarget) Validate(*eusocia.IR, eusocia.CheckOptions) []eusocia.Diagnostic {
	return nil
}
func (f fakeTarget) Lower(*eusocia.IR, eusocia.LowerOptions) (eusocia.Plan, []eusocia.Diagnostic) {
	return nil, nil
}

func TestTargetCapabilityEUS4201(t *testing.T) {
	src := `
pipeline "p" {
  race "r" {
    worker "a" {
      model = "one"
    }
    worker "b" {
      model = "two"
    }
  }
}
`
	noRace := fakeTarget{id: "limited", caps: eusocia.Capabilities{}}
	_, diags := compileSource(t, src, Options{Target: noRace})
	if !hasCode(diags, "EUS4201") {
		t.Fatalf("expected EUS4201 for race on incapable target, got:\n%s", formatDiags(diags))
	}
	d, _ := findDiag(diags, "EUS4201")
	if !strings.Contains(d.Message, "race") {
		t.Errorf("EUS4201 message = %q, want mention of race", d.Message)
	}

	// The race source also exercises worker typed-artifact outputs, so a
	// fully capable target must enable every capability the validator maps.
	capable := fakeTarget{id: "full", caps: eusocia.Capabilities{
		StaticMatrix: true, BoundedScatter: true, TypedArtifacts: true,
		SecretHandles: true, Retry: true, Backoff: true, Race: true,
		BoundedLoop: true, Approval: true, EntityClaims: true,
		IsolatedWorkspace: true, CostAccounting: true, StructuredArgv: true,
		RunTelemetry: true,
	}}
	_, diags = compileSource(t, src, Options{Target: capable})
	assertNoErrors(t, diags)
	if hasCode(diags, "EUS4201") {
		t.Errorf("unexpected EUS4201 for capable target:\n%s", formatDiags(diags))
	}

	// Validate alone negotiates capabilities too.
	ir, diags := compileSource(t, src, Options{})
	assertNoErrors(t, diags)
	if !hasCode(Validate(ir, Options{Target: noRace}), "EUS4201") {
		t.Error("Validate should report EUS4201 for race without caps.Race")
	}
	if hasCode(Validate(ir, Options{Target: capable}), "EUS4201") {
		t.Error("Validate should not report EUS4201 when caps.Race is set")
	}
}

// --- additional binding / expansion diagnostics ------------------------------

func TestUnknownKindEUS1102(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  frobnicate "x" {
    model = "m"
  }
}
`, Options{})
	if !hasCode(diags, "EUS1102") {
		t.Fatalf("expected EUS1102, got:\n%s", formatDiags(diags))
	}
}

func TestDuplicateAttributeEUS1104(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  worker "w" {
    model = "one"
    model = "two"
  }
}
`, Options{})
	if !hasCode(diags, "EUS1104") {
		t.Fatalf("expected EUS1104, got:\n%s", formatDiags(diags))
	}
}

func TestMissingRequiredAttributeEUS1105(t *testing.T) {
	_, diags := compileSource(t, `
pipeline "p" {
  exec "e" {
    working_dir = "."
  }
}
`, Options{})
	if !hasCode(diags, "EUS1105") {
		t.Fatalf("expected EUS1105, got:\n%s", formatDiags(diags))
	}
}

func TestNonstaticForEUS1402(t *testing.T) {
	_, diags := compileSource(t, `
param items: list

pipeline "p" {
  for item in items {
    stage "s" {}
  }
}
`, Options{})
	if !hasCode(diags, "EUS1402") {
		t.Fatalf("expected EUS1402, got:\n%s", formatDiags(diags))
	}
}

func TestMaxExpandEUS1403(t *testing.T) {
	_, diags := compileSource(t, `
for repo in ["a", "b", "c"] {
  stage "s" {}
}
`, Options{MaxExpand: 2})
	if !hasCode(diags, "EUS1403") {
		t.Fatalf("expected EUS1403, got:\n%s", formatDiags(diags))
	}
}

func TestTemplateAndFnExpansion(t *testing.T) {
	ir, diags := compileSource(t, `
fn greet(name: string) -> string = name

template audit(repo: string) {
  stage "check" {
    exec "audit" {
      argv = ["go", "test", "./..."]
      working_dir = repo
    }
  }
}

pipeline "p" {
  audit("eusocia")
  shell "echo" {
    command = `+"`echo hi`"+`
    notes = greet("hello")
  }
}
`, Options{})
	assertNoErrors(t, diags)

	exec, ok := findNode(&ir.Root, "core", "exec")
	if !ok {
		t.Fatal("expected expanded exec node from template")
	}
	wd, hasWD := configValue(exec, "working_dir")
	if !hasWD || wd.Kind != eusocia.ExprLiteral || wd.Literal == nil || wd.Literal.String != "eusocia" {
		t.Errorf("template working_dir = %+v, want literal eusocia", wd)
	}
	shell, ok := findNode(&ir.Root, "core", "shell")
	if !ok {
		t.Fatal("expected shell node")
	}
	notes, hasNotes := configValue(shell, "notes")
	if !hasNotes || notes.Kind != eusocia.ExprLiteral || notes.Literal == nil || notes.Literal.String != "hello" {
		t.Errorf("fn-expanded notes = %+v, want literal hello", notes)
	}
}

func TestQualifiedAndAliasedDialects(t *testing.T) {
	// Explicit qualification with core, plus an aliased use_decl.
	src := `
use rust as fw

pipeline "p" {
  core.shell "s" {
    command = ` + "`echo hi`" + `
  }
  fw.cargo "c" {
    package = "sim-core"
  }
}
`
	ir, diags := compileSource(t, src, Options{Dialects: polyglotDialects()})
	assertNoErrors(t, diags)
	if _, ok := findNode(&ir.Root, "core", "shell"); !ok {
		t.Error("expected core.shell node")
	}
	if _, ok := findNode(&ir.Root, "rust", "cargo"); !ok {
		t.Error("expected fw.cargo (rust) node via alias")
	}

	// The same source without the rust dialect must report EUS1101.
	_, diags = compileSource(t, src, Options{})
	if !hasCode(diags, "EUS1101") {
		t.Fatalf("expected EUS1101 without rust dialect, got:\n%s", formatDiags(diags))
	}
}

func TestDefaultsScopes(t *testing.T) {
	ir, diags := compileSource(t, `
pipeline "p" {
  defaults "worker" {
    timeout = 30m
    budget = $0.50
  }
  defaults {
    retry 1
  }
  worker "w" {
    model = "m"
  }
}
`, Options{})
	assertNoErrors(t, diags)
	worker, ok := findNode(&ir.Root, "core", "worker")
	if !ok {
		t.Fatal("expected worker node")
	}
	if worker.Controls.Timeout == nil || *worker.Controls.Timeout != 30*time.Minute {
		t.Errorf("worker timeout = %v, want 30m from defaults", worker.Controls.Timeout)
	}
	if worker.Controls.Budget == nil || worker.Controls.Budget.Micros != 500000 {
		t.Errorf("worker budget = %+v, want $0.50 from defaults", worker.Controls.Budget)
	}
	if worker.Controls.Retry == nil || worker.Controls.Retry.AdditionalAttempts != 1 {
		t.Errorf("worker retry = %+v, want 1 from generic defaults", worker.Controls.Retry)
	}
}

func TestCompileNilFileDoesNotPanic(t *testing.T) {
	ir, diags := Compile(nil, Options{})
	if ir == nil {
		t.Fatal("expected non-nil IR for nil file")
	}
	if !eusocia.HasErrors(diags) {
		t.Error("expected errors for nil file")
	}
	if diags := Validate(nil, Options{}); !eusocia.HasErrors(diags) {
		t.Error("expected errors validating nil IR")
	}
}

func buckleyLikeDialect(name string) eusocia.Dialect {
	return stdio.ManifestDialect(eusocia.AdapterManifest{
		Version:        eusocia.AdapterVersion,
		Name:           name + "-adapter",
		Dialect:        name,
		DialectVersion: "1",
		Kinds: []eusocia.AdapterKindManifest{
			{
				Name: "swarm",
				Attributes: map[string]eusocia.AdapterAttrManifest{
					"model":           {Type: "string"},
					"max_concurrency": {Type: "int"},
				},
			},
			{
				Name: "worker",
				Attributes: map[string]eusocia.AdapterAttrManifest{
					"model":        {Type: "string"},
					"initial_task": {Type: "string"},
				},
			},
		},
	})
}

func TestCallerDialectPrecedenceOverCoreAndNestedScoping(t *testing.T) {
	src := `
swarm "wave1" {
  model = "ember"
  max_concurrency = 2

  worker "a" {
    initial_task = "first"
  }
  worker "b" {
    after a
    initial_task = "second"
  }
}

swarm "wave2" {
  worker "a" {
    initial_task = "third"
  }
}
`
	ir, diags := compileSource(t, src, Options{Dialects: []eusocia.Dialect{buckleyLikeDialect("buckley")}})
	assertNoErrors(t, diags)

	nodes := findNodes(&ir.Root)
	var swCount, wCount int
	ids := map[string]bool{}
	for _, n := range nodes {
		ids[n.ID] = true
		if n.Kind.Dialect != "buckley" {
			t.Errorf("node %q dialect = %q, want buckley overriding core", n.ID, n.Kind.Dialect)
		}
		if n.Kind.Name == "swarm" {
			swCount++
		}
		if n.Kind.Name == "worker" {
			wCount++
		}
	}
	if swCount != 2 || wCount != 3 {
		t.Fatalf("got %d swarms, %d workers; want 2, 3 (ids=%v)", swCount, wCount, ids)
	}
	for _, wantID := range []string{"root.wave1", "root.wave1.a", "root.wave1.b", "root.wave2", "root.wave2.a"} {
		if !ids[wantID] {
			t.Errorf("missing expected scoped node ID %q in %v", wantID, ids)
		}
	}
	var foundAfter bool
	for _, e := range ir.Root.Edges {
		if e.Kind == eusocia.EdgeRequiresSuccess && e.From.Node == "root.wave1.a" && e.To.Node == "root.wave1.b" {
			foundAfter = true
		}
	}
	if !foundAfter {
		t.Errorf("expected requires_success edge root.wave1.a -> root.wave1.b, got %+v", ir.Root.Edges)
	}
}

func TestTwoNonCoreDialectsSameKindStillAmbiguousEUS1102(t *testing.T) {
	_, diags := compileSource(t, `
swarm "s" {
  model = "m"
}
`, Options{Dialects: []eusocia.Dialect{buckleyLikeDialect("buckley"), buckleyLikeDialect("other")}})
	if !hasCode(diags, "EUS1102") {
		t.Fatalf("expected EUS1102 when two non-core dialects define swarm, got:\n%s", formatDiags(diags))
	}
}

func TestRegionPreservesConfigAndSemanticHash(t *testing.T) {
	ir1, diags := compileSource(t, `
swarm "s" {
  concurrency = 2
  worker "a" {
    model = "m"
  }
}
`, Options{})
	assertNoErrors(t, diags)
	regs := findRegions(&ir1.Root, eusocia.RegionGraph)
	var swarmReg *eusocia.Region
	for i := range regs {
		if regs[i].Label == "s" {
			swarmReg = &regs[i]
			break
		}
	}
	if swarmReg == nil {
		t.Fatal("expected swarm Region")
	}
	var gotConcurrency bool
	for _, attr := range swarmReg.Config {
		if attr.Name == "concurrency" {
			gotConcurrency = true
		}
	}
	if !gotConcurrency {
		t.Errorf("Region.Config = %+v, want concurrency preserved", swarmReg.Config)
	}

	ir2, diags := compileSource(t, `
swarm "s" {
  concurrency = 4
  worker "a" {
    model = "m"
  }
}
`, Options{})
	assertNoErrors(t, diags)
	h1, err := ir1.SemanticHash()
	if err != nil {
		t.Fatal(err)
	}
	h2, err := ir2.SemanticHash()
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h2 {
		t.Errorf("SemanticHash matched despite different Region.Config concurrency (%s)", h1)
	}
}

func TestDynamicForEachLowersToBoundedScatter(t *testing.T) {
	ir, diags := compileSource(t, `
swarm "fanout" {
  for_each target in canopy.plan(path = "pkg/", mode = "decl") {
    worker "w" {
      initial_task = <<-EOF
        work on target with \n intact
      EOF
    }
  }
}
`, Options{Dialects: []eusocia.Dialect{buckleyLikeDialect("buckley")}})
	assertNoErrors(t, diags)
	scatters := findRegions(&ir.Root, eusocia.RegionScatter)
	if len(scatters) != 1 {
		t.Fatalf("expected 1 scatter region for dynamic for_each, got %d", len(scatters))
	}
	sc := scatters[0]
	if sc.BindVar != "target" {
		t.Errorf("BindVar = %q, want %q", sc.BindVar, "target")
	}
	if sc.MaxBound != defaultMaxExpand {
		t.Errorf("MaxBound = %d, want %d", sc.MaxBound, defaultMaxExpand)
	}
	if sc.Collection == nil || sc.Collection.Kind != eusocia.ExprCall || sc.Collection.Callee != "canopy.plan" {
		t.Fatalf("Collection = %+v, want call to canopy.plan", sc.Collection)
	}
	if got := sc.Collection.NamedArgs["mode"]; got.Literal == nil || got.Literal.String != "decl" {
		t.Errorf("NamedArgs[mode] = %+v, want \"decl\"", got)
	}
	if len(sc.Nodes) != 1 {
		t.Fatalf("expected 1 template worker node in scatter, got %d", len(sc.Nodes))
	}
}

type typedTestDialect struct {
	ref    eusocia.DialectRef
	schema eusocia.Schema
}

func (d typedTestDialect) ID() eusocia.DialectRef { return d.ref }
func (d typedTestDialect) Schema() eusocia.Schema { return d.schema }

func TestStaticAttrTypeAndEnumValidationEUS1201AndEUS1202(t *testing.T) {
	strType := eusocia.Type{Kind: eusocia.TypeString}
	d := typedTestDialect{
		ref: eusocia.DialectRef{Name: "buckley", Version: "1"},
		schema: eusocia.Schema{
			Kinds: map[string]eusocia.KindSpec{
				"worker": {
					Attributes: map[string]eusocia.AttrSpec{
						"max_retries": {Type: eusocia.Type{Kind: eusocia.TypeInt}},
						"resources":   {Type: eusocia.Type{Kind: eusocia.TypeList, Elem: &strType}},
						"strategy":    {Type: strType, Enum: []string{"default", "tournament"}},
					},
				},
			},
		},
	}

	_, badInt := compileSource(t, `
worker "a" {
  max_retries = "three"
}
`, Options{Dialects: []eusocia.Dialect{d}})
	if !hasCode(badInt, "EUS1201") {
		t.Fatalf("expected EUS1201 for string in int attr, got:\n%s", formatDiags(badInt))
	}

	_, badElem := compileSource(t, `
worker "a" {
  resources = [123]
}
`, Options{Dialects: []eusocia.Dialect{d}})
	if !hasCode(badElem, "EUS1201") {
		t.Fatalf("expected EUS1201 for int in list<string> attr, got:\n%s", formatDiags(badElem))
	}

	_, badEnum := compileSource(t, `
worker "a" {
  strategy = "bogus"
}
`, Options{Dialects: []eusocia.Dialect{d}})
	if !hasCode(badEnum, "EUS1202") {
		t.Fatalf("expected EUS1202 for invalid enum value, got:\n%s", formatDiags(badEnum))
	}

	_, okDiags := compileSource(t, `
worker "a" {
  max_retries = 2
  resources = ["pkg/a.go"]
  strategy = "tournament"
}
`, Options{Dialects: []eusocia.Dialect{d}})
	assertNoErrors(t, okDiags)
}

func TestTypedUnitOverrides(t *testing.T) {
	const src = `param limit: duration = 1m30s
param cap: Money<USD> = $1
param size: bytes = 1Mi
param label: string = "label"
exec "probe" {
  argv = ["echo", label]
  timeout = limit
  budget = cap
  retry 2 backoff 1.25s
}`
	str := func(s string) eusocia.Value { return eusocia.Value{Kind: eusocia.ValueString, String: s} }
	options := Options{Params: map[string]eusocia.Value{
		"limit": str("2m0.5s"), "cap": str("$0.000001"), "size": str("2Mi"), "label": str("1h"),
	}}
	ir, diags := compileSource(t, src, options)
	assertNoErrors(t, diags)
	n, ok := findNode(&ir.Root, "core", "exec")
	if !ok || n.Controls.Timeout == nil || *n.Controls.Timeout != 120500*time.Millisecond ||
		n.Controls.Budget == nil || n.Controls.Budget.Micros != 1 ||
		n.Controls.Retry == nil || n.Controls.Retry.InitialBackoff != 1250*time.Millisecond {
		t.Fatalf("wrong controls for typed parameters: %+v", n)
	}
	if ir.Inputs[2].Default.Bytes != 2<<20 || !reflect.DeepEqual(*ir.Inputs[3].Default, str("1h")) {
		t.Fatalf("unexpected typed inputs: %+v", ir.Inputs)
	}
	if options.Params["limit"].Kind != eusocia.ValueString {
		t.Fatal("compile changed the caller's parameters")
	}
	for name, invalid := range map[string]string{"limit": "5msX", "cap": "0.0000001", "size": "5Z"} {
		_, ds := compileSource(t, src, Options{Params: map[string]eusocia.Value{name: str(invalid)}})
		if d, ok := findDiag(ds, "EUS1201"); !ok || !strings.Contains(d.Message, name) {
			t.Errorf("expected error for %s, got %v", name, ds)
		}
	}
}

// Settings in a for body apply to the loop itself. Every one must either work
// or be refused: a dropped limit is worse than an error.
func TestForSettingsAreAppliedOrRefused(t *testing.T) {
	const work = `exec "w" { argv = ["true"] }`
	for _, tc := range []struct{ name, loop, limit, diag string }{
		{"manifest", `for_each row in manifest("in.csv") { concurrency = 2 ` + work + ` }`, "2", ""},
		{"literal list", `for_each row in [1, 2, 3] { concurrency = 2 ` + work + ` }`, "2", ""},
		{"plain for", `for row in [1, 2, 3] { concurrency = 2 ` + work + ` }`, "2", ""},
		{"list in a param", `for_each row in rows { concurrency = 2 ` + work + ` }`, "2", ""},
		{"no limit", `for_each row in [1, 2, 3] { ` + work + ` }`, "", ""},
		{"zero", `for_each row in [1, 2, 3] { concurrency = 0 ` + work + ` }`, "", "must be positive"},
		{"only known at run time", `for_each row in manifest("in.csv") { concurrency = row.n ` + work + ` }`, "", "concurrency"},
		{"timeout", `for_each row in manifest("in.csv") { timeout = 5s ` + work + ` }`, "", "timeout"},
		{"timeout on a list", `for_each row in [1, 2] { timeout = 5s ` + work + ` }`, "", "timeout"},
		{"misspelled", `for_each row in [1, 2] { concurency = 2 ` + work + ` }`, "", "concurency"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir, diags := compileSource(t, "param rows: list = [1, 2, 3]\npipeline \"p\" { "+tc.loop+" }", Options{})
			if tc.diag != "" {
				if !strings.Contains(formatDiags(diags), tc.diag) || !eusocia.HasErrors(diags) {
					t.Fatalf("want an error about %q, got:\n%s", tc.diag, formatDiags(diags))
				}
				return
			}
			if eusocia.HasErrors(diags) {
				t.Fatalf("unexpected errors:\n%s", formatDiags(diags))
			}
			limit := ""
			var walk func(r *eusocia.Region)
			walk = func(r *eusocia.Region) {
				if r.Controls.Concurrency != nil {
					limit = fmt.Sprint(*r.Controls.Concurrency)
					if r.Collection == nil {
						t.Errorf("the limit is on %s, which has no items", r.ID)
					}
				}
				for i := range r.Children {
					walk(&r.Children[i])
				}
			}
			walk(&ir.Root)
			if limit != tc.limit {
				t.Fatalf("limit %q, want %q", limit, tc.limit)
			}
		})
	}
}

// The engine needs these before the first step runs. A value that it cannot
// have by then, or a limit on a step with nothing to limit, was once dropped.
func TestControlsThatCannotWorkAreRefused(t *testing.T) {
	for _, tc := range []struct{ name, src, diag string }{
		{"runtime concurrency", `parallel "q" { concurrency = n.stdout exec "a" { argv = ["true"] } }`, "concurrency"},
		{"runtime timeout of a stage", `stage "q" { timeout = n.stdout exec "a" { argv = ["true"] } }`, "timeout"},
		{"runtime budget of a stage", `stage "q" { budget = n.stdout exec "a" { argv = ["true"] } }`, "budget"},
		{"runtime budget of a step", `exec "a" { budget = n.stdout argv = ["true"] }`, "budget"},
		{"concurrency of a race", `race "q" { concurrency = 2 exec "a" { argv = ["true"] } }`, "concurrency"},
		{"budget without a currency", `exec "a" { budget = 5 argv = ["true"] }`, "budget"},
		{"timeout of a loop", `loop "q"(max = 2) { timeout = n.stdout exec "a" { argv = ["true"] } } until n.stdout == "2"`, "timeout"},
		{"timeout of the wrong type", `stage "q" { timeout = 5 exec "a" { argv = ["true"] } }`, "timeout"},
		{"concurrency from defaults", `defaults { concurrency = 2 } exec "a" { argv = ["true"] }`, ""},
		{"concurrency of a step", `exec "a" { concurrency = 2 argv = ["true"] }`, "concurrency"},
		{"static values", `stage "q" { concurrency = 2 timeout = 5s budget = $1.50 exec "a" { timeout = 1s argv = ["true"] } }`, ""},
		{"runtime timeout of a step", `exec "a" { timeout = n.stdout argv = ["true"] }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileSource(t, `pipeline "p" { exec "n" { argv = ["echo", "2"] } `+tc.src+` }`, Options{})
			if got := eusocia.HasErrors(diags); got != (tc.diag != "") || (got && !strings.Contains(formatDiags(diags), tc.diag)) {
				t.Fatalf("want an error about %q, got:\n%s", tc.diag, formatDiags(diags))
			}
		})
	}
}

// A setting may come from a parameter that has no value yet when the file is
// only checked. That is no mistake in the file, but it must not pass unseen.
func TestSettingsFromParametersWithoutAValue(t *testing.T) {
	for _, src := range []string{
		`parallel "q" { concurrency = n exec "a" { argv = ["true"] } }`,
		`for_each x in ["a", "b"] { concurrency = n exec "a" { argv = [x] } }`,
		`parallel "q" { concurrency = lim() exec "a" { argv = ["true"] } }`,
	} {
		src = `param n: int fn lim() -> int = n pipeline "p" { ` + src + ` }`
		_, diags := compileSource(t, src, Options{})
		if eusocia.HasErrors(diags) || !strings.Contains(formatDiags(diags), `parameter "n"`) {
			t.Errorf("without a value: want a warning that names the parameter, got:\n%s", formatDiags(diags))
		}
		_, diags = compileSource(t, src, Options{Params: map[string]eusocia.Value{"n": {Kind: eusocia.ValueInt, Int: 2}}})
		if len(diags) != 0 {
			t.Errorf("with a value: got\n%s", formatDiags(diags))
		}
	}
}

// The plan makes a step wait for the step it names in its own item, block or
// template, not for a step of the same name in another one.
func TestNamesResolveFromTheInsideOut(t *testing.T) {
	const two = `exec "two" { after one argv = ["echo", one.stdout] }`
	for _, tc := range []struct {
		name, src string
		want      map[string]string
	}{
		{"items", `pipeline "p" { for_each x in ["a", "b"] { exec "one" { argv = ["true"] } ` + two + ` } }`,
			map[string]string{"root.p.x[0].two": "root.p.x[0].one", "root.p.x[1].two": "root.p.x[1].one"}},
		{"a block in an item", `pipeline "p" { for_each x in ["a", "b"] { exec "one" { argv = ["true"] } parallel "q" { ` + two + ` } } }`,
			map[string]string{"root.p.x[0].q.two": "root.p.x[0].one", "root.p.x[1].q.two": "root.p.x[1].one"}},
		{"a name used before it is defined", `pipeline "p" { for_each x in ["a", "b"] { ` + two + ` exec "one" { argv = ["true"] } } }`,
			map[string]string{"root.p.x[0].two": "root.p.x[0].one", "root.p.x[1].two": "root.p.x[1].one"}},
		{"a block before the step", `pipeline "p" { for_each x in ["a", "b"] { parallel "q" { ` + two + ` } exec "one" { argv = ["true"] } } }`,
			map[string]string{"root.p.x[0].q.two": "root.p.x[0].one", "root.p.x[1].q.two": "root.p.x[1].one"}},
		{"templates", `template t() { exec "one" { argv = ["true"] } ` + two + ` } pipeline "p" { t "f" {} t "g" {} }`,
			map[string]string{"root.p.f.two": "root.p.f.one", "root.p.g.two": "root.p.g.one"}},
		{"after the list", `pipeline "p" { for_each x in ["a", "b"] { exec "one" { argv = ["true"] } } ` + two + ` }`,
			map[string]string{"root.p.two": "root.p.x[1].one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir, diags := compileSource(t, tc.src, Options{})
			if eusocia.HasErrors(diags) {
				t.Fatal(formatDiags(diags))
			}
			got := map[string][]string{}
			var walk func(r eusocia.Region)
			walk = func(r eusocia.Region) {
				for _, e := range r.Edges {
					got[e.To.Node] = append(got[e.To.Node], e.From.Node)
				}
				for _, c := range r.Children {
					walk(c)
				}
			}
			walk(ir.Root)
			for to, from := range tc.want {
				if !slices.Equal(got[to], []string{from, from}) { // after, and the value
					t.Errorf("%s waits for %v, want %s", to, got[to], from)
				}
			}
			if len(got) != len(tc.want) {
				t.Errorf("edges: %v", got)
			}
		})
	}
}

// Without this error the step would run at once, not after the step it means.
func TestAfterAnUnknownStepIsRefused(t *testing.T) {
	for _, src := range []string{
		`pipeline "p" { exec "one" { argv = ["true"] } exec "two" { after oen argv = ["true"] } }`,
		`pipeline "p" { exec "one" { argv = ["true"] } exec "two" { after = ["oen"] argv = ["true"] } }`,
		`pipeline "p" { exec "one" { argv = ["true"] } parallel "q" { after oen exec "two" { argv = ["true"] } } }`,
	} {
		_, diags := compileSource(t, src, Options{})
		if d, ok := findDiag(diags, "EUS1305"); !ok || !strings.Contains(d.Message, `"oen"`) || !strings.Contains(d.Message, `"one"`) {
			t.Errorf("%s: want an error that suggests one, got:\n%s", src, formatDiags(diags))
		}
	}
}

// Where a dependency cannot hold, the compiler says so. The run would ignore it.
func TestImpossibleDependenciesAreRefused(t *testing.T) {
	for _, tc := range []struct{ name, src, diag string }{
		{"a step in a later stage", `stage "a" { exec "x" { after y argv = ["true"] } } stage "b" { exec "y" { argv = ["true"] } }`, `"b"`},
		{"a later stage", `stage "a" { after b exec "x" { argv = ["true"] } } stage "b" { exec "y" { argv = ["true"] } }`, "cycle"},
		{"blocks that wait for each other", `parallel "q" { stage "a" { exec "x" { argv = ["true"] } exec "y" { after z argv = ["true"] } } stage "b" { exec "z" { after x argv = ["true"] } } }`, "cycle"},
		{"its own block", `stage "a" { exec "x" { after a argv = ["true"] } }`, "inside"},
		{"after at the top of a list", `exec "x" { argv = ["true"] } for_each i in ["1"] { after x exec "y" { argv = ["true"] } }`, "after"},
		{"retry at the top of a list", `exec "x" { argv = ["true"] } for_each i in ["1"] { retry 2 exec "y" { argv = ["true"] } }`, "retry"},
		{"after at the top of a list with a limit", `exec "x" { argv = ["true"] } for_each i in ["1"] { concurrency = 1 after x exec "y" { argv = ["true"] } }`, "after"},
		{"retry of a template", `t "one" { retry 2 }`, "retry"},
		{"an unknown setting of a template", `t "one" { budget = $1.00 }`, "budget"},
		{"a name that means another step inside", `exec "one" { argv = ["true"] } let v = one.stdout stage "s" { exec "one" { argv = ["true"] } exec "two" { argv = ["echo", v] } }`, `"one"`},
		{"an argument that means another step inside", `exec "x" { argv = ["true"] } u "use" { a = x.stdout }`, `"x"`},
		{"another part of a race", `race "r" { exec "x" { argv = ["true"] } exec "y" { after x argv = ["true"] } }`, "start together"},
		{"a stage in another part of a race", `race "r" { stage "a" { exec "x" { argv = ["true"] } } stage "b" { exec "y" { after x argv = ["true"] } } }`, "start together"},
		{"an earlier stage", `stage "a" { exec "x" { argv = ["true"] } } stage "b" { exec "y" { after x argv = ["true"] } }`, ""},
		{"a name used twice for one step", `exec "one" { argv = ["true"] } let v = one.stdout stage "s" { exec "two" { argv = ["echo", v, one.stdout] } }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileSource(t, `template t() { exec "e" { argv = ["true"] } } template u(a: string) { exec "x" { argv = ["echo", a] } }
				pipeline "p" { `+tc.src+` }`, Options{})
			if got := eusocia.HasErrors(diags); got != (tc.diag != "") || (got && !strings.Contains(formatDiags(diags), tc.diag)) {
				t.Fatalf("want an error about %q, got:\n%s", tc.diag, formatDiags(diags))
			}
		})
	}
}

// A value that can never be there is worth a warning, and one from the round
// before is not. Neither orders anything, so neither belongs in the plan.
func TestValuesThatDoNotOrderAnything(t *testing.T) {
	const stages = `stage "a" { exec "x" { argv = ["echo", y.stdout] } } stage "b" { exec "y" { argv = ["echo", x.stdout] } }`
	for _, tc := range []struct {
		name, src string
		warns     bool
	}{
		{"a later stage", stages, true},
		{"the round before", `loop "l"(max = 2) { ` + stages + ` } until false`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir, diags := compileSource(t, `pipeline "p" { `+tc.src+` }`, Options{})
			_, warned := findDiag(diags, "EUS1302")
			if eusocia.HasErrors(diags) || warned != tc.warns {
				t.Fatalf("warning: %v, want %v, and no errors, got:\n%s", warned, tc.warns, formatDiags(diags))
			}
			var walk func(r eusocia.Region)
			walk = func(r eusocia.Region) {
				for _, e := range r.Edges {
					if strings.HasSuffix(e.From.Node, ".y") {
						t.Errorf("%s waits for %s", e.To.Node, e.From.Node)
					}
				}
				for _, c := range r.Children {
					walk(c)
				}
			}
			walk(ir.Root)
		})
	}
}

// A list inside another one has no edge from it: it runs in it anyway.
func TestAListInAListHasNoEdge(t *testing.T) {
	ir, _ := compileSource(t, `pipeline "p" { for_each a in group_by(manifest("x.csv"), "k") { for_each b in batches(a.rows, 2) { exec "w" { argv = ["true"] } } } }`, Options{})
	if edges := ir.Root.Children[0].Children[0].Edges; len(edges) > 0 {
		t.Fatalf("edges = %+v, want none", edges)
	}
}
