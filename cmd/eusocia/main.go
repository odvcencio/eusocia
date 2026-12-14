// Command eusocia is the standalone Eusocia CLI.
//
// Every subcommand is dispatched through run, which takes explicit
// stdout/stderr writers and returns a process exit code, so all
// commands are unit-testable without spawning a process. Compilation
// commands (parse, check, fmt, explain, emit) are pure: they never
// execute user code or adapters.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/target/local"
)

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if len(args) == 0 {
		printUsage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		printUsage(stdout)
		return exitOK
	case "parse":
		return cmdParse(args[1:], stdout, stderr)
	case "check":
		return cmdCheck(args[1:], stdout, stderr)
	case "fmt":
		return cmdFmt(args[1:], stdout, stderr)
	case "explain":
		return cmdExplain(args[1:], stdout, stderr)
	case "emit":
		return cmdEmit(args[1:], stdout, stderr)
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	case "adapters":
		return cmdAdapters(args[1:], stdout, stderr)
	case "history":
		return cmdHistory(args[1:], stdout, stderr)
	case "sunset":
		return cmdSunset(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "eusocia: unknown command %q\n", args[0])
		printUsage(stderr)
		return exitUsage
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: eusocia <command> [options] [file]

Commands:
  parse [--format sexpr|json] <file.eus>
  check [--allow-sunset] [--target NAME] [--adapter-schema FILE]... [--format text|json] <file.eus>
  fmt [--check|-w] <file.eus>
  explain [--allow-sunset] [--adapter-schema FILE]... [--format text|json] <file.eus>
  emit [--target eusocia-ir-json|github-actions] [--allow-sunset] [--adapter-schema FILE]... [-o FILE] <file.eus>
  run [--dir DIR] [--history-dir DIR] [--lockfile FILE] [--pipeline NAME] [--allow-sunset] [--adapter-schema FILE]... [--format text|json] <file.eus>
  adapters verify <eusocia.adapters.lock>
  history [--dir DIR] [--pipeline NAME] [--env HASH] [--format text|json]
  history compact [--dir DIR] --pipeline NAME [--keep-runs N] [--keep-for DUR]
  sunset [--dir DIR] [--pipeline NAME] --reason TEXT [--replaced-by PATH] [--archive-source hash|compressed|full] [--prune-source] <file.eus>
`)
}

// --- flag parsing ---------------------------------------------------------

// flagSpec describes one accepted flag. The canonical name is the key
// used in parsedFlags; every alias maps to it.
type flagSpec struct {
	name     string
	aliases  []string
	hasValue bool
}

type parsedFlags struct {
	positionals []string
	values      map[string][]string
	bools       map[string]bool
}

func (p parsedFlags) get(name string) string {
	vs := p.values[name]
	if len(vs) == 0 {
		return ""
	}
	return vs[len(vs)-1]
}

func (p parsedFlags) getAll(name string) []string {
	return p.values[name]
}

func (p parsedFlags) boolean(name string) bool {
	return p.bools[name]
}

func (p *parsedFlags) helpRequested() bool {
	return p.bools["help"]
}

// parseFlags parses args against specs. Both "--flag value" and
// "--flag=value" are accepted (the single-dash spellings work too), as
// are the short forms "-o FILE" and "-oFILE". Flags may appear before
// or after positional arguments; "--" terminates flag parsing.
// A help/-h bool flag is always accepted.
func parseFlags(args []string, specs []flagSpec) (parsedFlags, error) {
	pf := parsedFlags{
		values: map[string][]string{},
		bools:  map[string]bool{},
	}
	specs = append(specs, flagSpec{name: "help", aliases: []string{"h"}})

	byAlias := map[string]flagSpec{}
	for _, spec := range specs {
		byAlias[spec.name] = spec
		for _, alias := range spec.aliases {
			byAlias[alias] = spec
		}
	}

	endFlags := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if endFlags {
			pf.positionals = append(pf.positionals, arg)
			continue
		}
		if arg == "--" {
			endFlags = true
			continue
		}
		if len(arg) < 2 || arg[0] != '-' {
			pf.positionals = append(pf.positionals, arg)
			continue
		}

		raw := strings.TrimLeft(arg, "-")
		name, value, hasEq := strings.Cut(raw, "=")
		spec, ok := byAlias[name]
		if !ok && len(name) > 1 {
			// Short value flag glued to its value, e.g. -oFILE.
			if short, shortOK := byAlias[name[:1]]; shortOK && short.hasValue {
				spec, ok, value, hasEq = short, true, name[1:], true
			}
		}
		if !ok {
			return pf, fmt.Errorf("unknown flag --%s", name)
		}
		if spec.hasValue {
			if !hasEq {
				if i+1 >= len(args) {
					return pf, fmt.Errorf("flag --%s requires a value", spec.name)
				}
				i++
				value = args[i]
			}
			pf.values[spec.name] = append(pf.values[spec.name], value)
		} else if hasEq {
			b, err := strconv.ParseBool(value)
			if err != nil {
				return pf, fmt.Errorf("flag --%s: invalid boolean value %q", spec.name, value)
			}
			pf.bools[spec.name] = b
		} else {
			pf.bools[spec.name] = true
		}
	}
	return pf, nil
}

// --- shared helpers -------------------------------------------------------

func usageError(stderr io.Writer, command string, err error) int {
	fmt.Fprintf(stderr, "eusocia %s: %v\n", command, err)
	return exitUsage
}

func failError(stderr io.Writer, command string, err error) int {
	fmt.Fprintf(stderr, "eusocia %s: %v\n", command, err)
	return exitError
}

func printDiagnostics(w io.Writer, diags []eusocia.Diagnostic) {
	for _, d := range diags {
		fmt.Fprintln(w, d.Format())
	}
}

func writeDiagnosticsJSON(w io.Writer, diags []eusocia.Diagnostic) {
	if diags == nil {
		diags = []eusocia.Diagnostic{}
	}
	data, err := json.MarshalIndent(diags, "", "  ")
	if err != nil {
		fmt.Fprintf(w, "[]\n")
		return
	}
	_, _ = w.Write(data)
	fmt.Fprint(w, "\n")
}

func ensureNewline(w io.Writer, data []byte) {
	_, _ = w.Write(data)
	if len(data) == 0 || data[len(data)-1] != '\n' {
		fmt.Fprint(w, "\n")
	}
}

func ensureNewlineString(w io.Writer, s string) {
	fmt.Fprint(w, s)
	if s == "" || !strings.HasSuffix(s, "\n") {
		fmt.Fprint(w, "\n")
	}
}

// singleFile validates that exactly one positional file argument was given.
func singleFile(command string, pf parsedFlags, stderr io.Writer) (string, int, bool) {
	if len(pf.positionals) != 1 {
		fmt.Fprintf(stderr, "eusocia %s: expected exactly one file argument, got %d\n", command, len(pf.positionals))
		return "", exitUsage, false
	}
	return pf.positionals[0], exitOK, true
}

// validateFormat returns "" for a valid format (the given value, or
// def when empty) and an error message otherwise.
func validateFormat(command, format, def string, allowed ...string) (string, error) {
	if format == "" {
		return def, nil
	}
	for _, a := range allowed {
		if format == a {
			return format, nil
		}
	}
	return "", fmt.Errorf("invalid --format %q for %s: want one of %s", format, command, strings.Join(allowed, ", "))
}

// compileOptions builds compile.Options from the common flags.
func compileOptions(pf parsedFlags, targetName string) compile.Options {
	return compile.Options{
		AllowSunset:    pf.boolean("allow-sunset"),
		TargetName:     targetName,
		AdapterSchemas: pf.getAll("adapter-schema"),
	}
}

var commonCompileFlags = []flagSpec{
	{name: "allow-sunset", aliases: []string{"allow_sunset"}},
	{name: "adapter-schema", aliases: []string{"adapter_schema"}, hasValue: true},
	{name: "target", hasValue: true},
	{name: "format", hasValue: true},
}

// --- parse ----------------------------------------------------------------

type parseJSONOutput struct {
	File        string               `json:"file"`
	Format      string               `json:"format"`
	SExpr       string               `json:"sexpr"`
	Source      string               `json:"source"`
	Diagnostics []eusocia.Diagnostic `json:"diagnostics"`
}

func cmdParse(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{{name: "format", hasValue: true}})
	if err != nil {
		return usageError(stderr, "parse", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	format, err := validateFormat("parse", pf.get("format"), "sexpr", "sexpr", "json")
	if err != nil {
		return usageError(stderr, "parse", err)
	}
	file, code, ok := singleFile("parse", pf, stderr)
	if !ok {
		return code
	}

	src, err := os.ReadFile(file)
	if err != nil {
		return failError(stderr, "parse", err)
	}
	sexpr, diags, err := compile.ParseSExpr(file, src)
	if err != nil {
		return failError(stderr, "parse", err)
	}

	if format == "json" {
		if diags == nil {
			diags = []eusocia.Diagnostic{}
		}
		out := parseJSONOutput{
			File:        file,
			Format:      "sexpr",
			SExpr:       sexpr,
			Source:      sexpr,
			Diagnostics: diags,
		}
		data, merr := json.MarshalIndent(out, "", "  ")
		if merr != nil {
			return failError(stderr, "parse", merr)
		}
		ensureNewline(stdout, data)
		if eusocia.HasErrors(diags) {
			return exitError
		}
		return exitOK
	}

	if eusocia.HasErrors(diags) {
		printDiagnostics(stderr, diags)
		return exitError
	}
	ensureNewlineString(stdout, sexpr)
	return exitOK
}

// --- check ----------------------------------------------------------------

func cmdCheck(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, commonCompileFlags)
	if err != nil {
		return usageError(stderr, "check", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	format, err := validateFormat("check", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "check", err)
	}
	file, code, ok := singleFile("check", pf, stderr)
	if !ok {
		return code
	}

	_, diags, err := compile.File(file, compileOptions(pf, pf.get("target")))
	if err != nil {
		return failError(stderr, "check", err)
	}

	if format == "json" {
		writeDiagnosticsJSON(stdout, diags)
	} else {
		printDiagnostics(stdout, diags)
	}
	if eusocia.HasErrors(diags) {
		return exitError
	}
	return exitOK
}

// --- fmt ------------------------------------------------------------------

func cmdFmt(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "check", aliases: []string{"c"}},
		{name: "write", aliases: []string{"w"}},
	})
	if err != nil {
		return usageError(stderr, "fmt", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	file, code, ok := singleFile("fmt", pf, stderr)
	if !ok {
		return code
	}
	check := pf.boolean("check")
	write := pf.boolean("write")
	if check && write {
		return usageError(stderr, "fmt", fmt.Errorf("--check and -w are mutually exclusive"))
	}

	src, err := os.ReadFile(file)
	if err != nil {
		return failError(stderr, "fmt", err)
	}

	if check {
		formattedOK, err := compile.CheckFormat(src)
		if err != nil {
			return failError(stderr, "fmt", err)
		}
		if !formattedOK {
			fmt.Fprintf(stderr, "eusocia fmt: %s is not formatted\n", file)
			return exitError
		}
		return exitOK
	}

	formatted, err := compile.Format(src)
	if err != nil {
		return failError(stderr, "fmt", err)
	}
	if write {
		mode := os.FileMode(0o644)
		if info, serr := os.Stat(file); serr == nil {
			mode = info.Mode().Perm()
		}
		if err := os.WriteFile(file, formatted, mode); err != nil {
			return failError(stderr, "fmt", err)
		}
		return exitOK
	}
	_, _ = stdout.Write(formatted)
	return exitOK
}

// --- explain --------------------------------------------------------------

func cmdExplain(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, commonCompileFlags)
	if err != nil {
		return usageError(stderr, "explain", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	format, err := validateFormat("explain", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "explain", err)
	}
	file, code, ok := singleFile("explain", pf, stderr)
	if !ok {
		return code
	}

	ir, diags, err := compile.File(file, compileOptions(pf, ""))
	if err != nil {
		return failError(stderr, "explain", err)
	}
	if eusocia.HasErrors(diags) {
		printDiagnostics(stderr, diags)
		return exitError
	}
	if ir == nil {
		fmt.Fprintf(stderr, "eusocia explain: %s: compilation produced no IR\n", file)
		printDiagnostics(stderr, diags)
		return exitError
	}

	if format == "json" {
		data, err := compile.ExplainJSON(ir)
		if err != nil {
			return failError(stderr, "explain", err)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	text, err := compile.ExplainText(ir)
	if err != nil {
		return failError(stderr, "explain", err)
	}
	ensureNewlineString(stdout, text)
	return exitOK
}

// --- emit -----------------------------------------------------------------

func cmdEmit(args []string, stdout, stderr io.Writer) int {
	specs := append(append([]flagSpec{}, commonCompileFlags...),
		flagSpec{name: "output", aliases: []string{"o"}, hasValue: true},
	)
	pf, err := parseFlags(args, specs)
	if err != nil {
		return usageError(stderr, "emit", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	file, code, ok := singleFile("emit", pf, stderr)
	if !ok {
		return code
	}
	target := pf.get("target")
	if target == "" {
		target = "eusocia-ir-json"
	}

	ir, diags, err := compile.File(file, compileOptions(pf, target))
	if err != nil {
		return failError(stderr, "emit", err)
	}
	if eusocia.HasErrors(diags) {
		printDiagnostics(stderr, diags)
		return exitError
	}
	if ir == nil {
		fmt.Fprintf(stderr, "eusocia emit: %s: compilation produced no IR\n", file)
		printDiagnostics(stderr, diags)
		return exitError
	}

	var buf bytes.Buffer
	emitDiags, err := compile.EmitTarget(ir, target, &buf)
	if err != nil {
		printDiagnostics(stderr, emitDiags)
		return failError(stderr, "emit", err)
	}
	if eusocia.HasErrors(emitDiags) {
		printDiagnostics(stderr, emitDiags)
		return exitError
	}

	if outPath := pf.get("output"); outPath != "" {
		if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
			return failError(stderr, "emit", err)
		}
		return exitOK
	}
	_, _ = stdout.Write(buf.Bytes())
	return exitOK
}

// --- adapters verify ------------------------------------------------------

func cmdAdapters(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "eusocia adapters: expected subcommand \"verify\"\n")
		printUsage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		printUsage(stdout)
		return exitOK
	case "verify":
		return cmdAdaptersVerify(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "eusocia adapters: unknown subcommand %q\n", args[0])
		printUsage(stderr)
		return exitUsage
	}
}

func adapterDisplayName(entry eusocia.AdapterLockEntry) string {
	for _, s := range []string{entry.Name, entry.Dialect, entry.Command} {
		if v := strings.TrimSpace(s); v != "" {
			return v
		}
	}
	return "unknown"
}

func cmdAdaptersVerify(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, nil)
	if err != nil {
		return usageError(stderr, "adapters verify", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	file, code, ok := singleFile("adapters verify", pf, stderr)
	if !ok {
		return code
	}

	lockfile, err := stdio.LoadLockfile(file)
	if err != nil {
		return failError(stderr, "adapters verify", err)
	}

	failed := false
	for _, entry := range lockfile.Adapters {
		if err := stdio.VerifyEntrySHA256(entry); err != nil {
			failed = true
			fmt.Fprintf(stderr, "eusocia adapters verify: %v\n", err)
			continue
		}
		fmt.Fprintf(stdout, "ok: %s (%s)\n", adapterDisplayName(entry), entry.Command)
	}
	if failed {
		return exitError
	}
	if len(lockfile.Adapters) == 0 {
		fmt.Fprintln(stdout, "ok: no adapters to verify")
	} else {
		fmt.Fprintf(stdout, "all %d adapter(s) verified\n", len(lockfile.Adapters))
	}
	return exitOK
}

// --- history --------------------------------------------------------------

func cmdHistory(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "compact" {
		return cmdHistoryCompact(args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		printUsage(stdout)
		return exitOK
	}
	return cmdHistoryQuery(args, stdout, stderr)
}

type historyJSONOutput struct {
	TotalRuns          int                           `json:"total_runs"`
	SuccessCount       int                           `json:"success_count"`
	DomainFailCount    int                           `json:"domain_fail_count"`
	InfraFailCount     int                           `json:"infra_fail_count"`
	CanceledCount      int                           `json:"canceled_count"`
	TotalCostMicrosUSD int64                         `json:"total_cost_micros_usd"`
	TotalDuration      eusocia.DurationStats         `json:"total_duration"`
	StepRollups        map[string]eusocia.StepRollup `json:"step_rollups"`
	Environments       []eusocia.EnvironmentSnapshot `json:"environments"`
	DetailedRuns       []eusocia.RunDiagnostic       `json:"detailed_runs,omitempty"`
	Rollups            []eusocia.RollupSummary       `json:"rollups,omitempty"`
	Sunsets            []eusocia.SunsetRecord        `json:"sunsets"`
}

func openHistoryStore(dir string) (*history.Store, error) {
	return history.NewStore(dir)
}

func cmdHistoryQuery(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "env", aliases: []string{"env-fingerprint"}, hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "history", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "history", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	format, err := validateFormat("history", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "history", err)
	}

	store, err := openHistoryStore(pf.get("dir"))
	if err != nil {
		return failError(stderr, "history", err)
	}
	pipeline := pf.get("pipeline")
	env := pf.get("env")
	result, err := store.Query(history.QueryFilter{
		PipelineID:     pipeline,
		EnvFingerprint: env,
	})
	if err != nil {
		return failError(stderr, "history", err)
	}

	if format == "json" {
		out := historyJSONOutput{
			TotalRuns:          result.TotalRuns,
			SuccessCount:       result.SuccessCount,
			DomainFailCount:    result.DomainFailCount,
			InfraFailCount:     result.InfraFailCount,
			CanceledCount:      result.CanceledCount,
			TotalCostMicrosUSD: result.TotalCostMicrosUSD,
			TotalDuration:      result.TotalDuration,
			StepRollups:        result.StepRollups,
			Environments:       result.Environments,
			DetailedRuns:       result.DetailedRuns,
			Rollups:            result.Rollups,
			Sunsets:            result.Sunsets,
		}
		if out.StepRollups == nil {
			out.StepRollups = map[string]eusocia.StepRollup{}
		}
		if out.Environments == nil {
			out.Environments = []eusocia.EnvironmentSnapshot{}
		}
		if out.Sunsets == nil {
			out.Sunsets = []eusocia.SunsetRecord{}
		}
		data, merr := json.MarshalIndent(out, "", "  ")
		if merr != nil {
			return failError(stderr, "history", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}

	renderHistoryText(stdout, pipeline, result)
	return exitOK
}

func renderHistoryText(w io.Writer, pipeline string, result history.QueryResult) {
	if pipeline != "" {
		fmt.Fprintf(w, "Pipeline: %s\n", pipeline)
	}
	fmt.Fprintf(w, "Runs: %d\n", result.TotalRuns)
	fmt.Fprintf(w, "Success: %d\n", result.SuccessCount)
	fmt.Fprintf(w, "Passed: %d\n", result.SuccessCount)
	failed := result.DomainFailCount + result.InfraFailCount
	fmt.Fprintf(w, "Failed: %d\n", failed)
	fmt.Fprintf(w, "Domain failures: %d\n", result.DomainFailCount)
	fmt.Fprintf(w, "Infra failures: %d\n", result.InfraFailCount)
	fmt.Fprintf(w, "Canceled: %d\n", result.CanceledCount)
	fmt.Fprintf(w, "Total cost (micros USD): %d\n", result.TotalCostMicrosUSD)
	d := result.TotalDuration
	fmt.Fprintf(w, "Total duration: p50=%dms p95=%dms p99=%dms min=%dms max=%dms mean=%.1fms sum=%dms\n",
		d.P50MS, d.P95MS, d.P99MS, d.MinMS, d.MaxMS, d.MeanMS, d.SumMS)
	fmt.Fprintf(w, "Total duration p50: %dms\n", d.P50MS)
	fmt.Fprintf(w, "Total duration p95: %dms\n", d.P95MS)

	fmt.Fprintln(w, "Environments:")
	if len(result.Environments) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, env := range result.Environments {
		fmt.Fprintf(w, "  - fingerprint=%s target=%s host_class=%s os=%s arch=%s git_commit=%s git_branch=%s\n",
			env.Fingerprint, env.Target, env.HostClass, env.OS, env.Arch, env.GitCommit, env.GitBranch)
	}

	fmt.Fprintln(w, "Step rollups:")
	if len(result.StepRollups) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	kinds := make([]string, 0, len(result.StepRollups))
	for kind := range result.StepRollups {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		sr := result.StepRollups[kind]
		fmt.Fprintf(w, "  %s: count=%d pass=%d fail=%d p50=%dms p95=%dms cost_micros_usd=%d\n",
			kind, sr.Count, sr.PassCount, sr.FailCount, sr.Duration.P50MS, sr.Duration.P95MS, sr.CostMicrosUSD)
	}

	fmt.Fprintln(w, "Sunsets:")
	if len(result.Sunsets) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, rec := range result.Sunsets {
		fmt.Fprintf(w, "  - pipeline=%s digest=%s source_digest=%s sunset_at=%s reason=%q replaced_by=%s archive_mode=%s runs=%d semantic_plan_hash=%s\n",
			rec.PipelineID, rec.SourceDigest, rec.SourceDigest, rec.SunsetAt, rec.Reason,
			rec.ReplacedBy, string(rec.ArchiveMode), rec.TotalRuns, rec.SemanticPlanHash)
	}
}

// parseKeepFor parses a --keep-for duration, accepting time.ParseDuration
// syntax (e.g. "168h") plus a trailing "d" day suffix (e.g. "7d", "1.5d").
func parseKeepFor(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if strings.HasSuffix(s, "d") {
		num := strings.TrimSpace(strings.TrimSuffix(s, "d"))
		days, err := strconv.ParseFloat(num, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: %w", s, err)
		}
		if days < 0 {
			return 0, fmt.Errorf("invalid duration %q: must not be negative", s)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("invalid duration %q: must not be negative", s)
	}
	return d, nil
}

func cmdHistoryCompact(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "keep-runs", hasValue: true},
		{name: "keep-for", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "history compact", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "history compact", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	pipeline := pf.get("pipeline")
	if strings.TrimSpace(pipeline) == "" {
		return usageError(stderr, "history compact", fmt.Errorf("--pipeline is required"))
	}

	policy := eusocia.RetentionPolicy{}
	if raw := pf.get("keep-runs"); raw != "" {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < 0 {
			return usageError(stderr, "history compact", fmt.Errorf("invalid --keep-runs %q", raw))
		}
		policy.KeepDetailedRuns = n
	}
	if raw := pf.get("keep-for"); raw != "" {
		d, err := parseKeepFor(raw)
		if err != nil {
			return usageError(stderr, "history compact", fmt.Errorf("invalid --keep-for %q: %v", raw, err))
		}
		policy.KeepDetailedFor = d
	}

	store, err := openHistoryStore(pf.get("dir"))
	if err != nil {
		return failError(stderr, "history compact", err)
	}
	report, err := store.Compact(pipeline, policy, time.Time{})
	if err != nil {
		return failError(stderr, "history compact", err)
	}

	fmt.Fprintf(stdout, "Pipeline: %s\n", report.PipelineID)
	fmt.Fprintf(stdout, "RunsCompacted: %d\n", report.RunsCompacted)
	fmt.Fprintf(stdout, "RollupsUpdated: %d\n", report.RollupsUpdated)
	fmt.Fprintf(stdout, "BytesReclaimed: %d\n", report.BytesReclaimed)
	fmt.Fprintf(stdout, "BytesBefore: %d\n", report.BytesBefore)
	fmt.Fprintf(stdout, "BytesAfter: %d\n", report.BytesAfter)
	return exitOK
}

// --- sunset ---------------------------------------------------------------

// derivePipelineID compiles file (allowing sunset) and derives the
// pipeline ID from the IR metadata, falling back to the root region
// label and finally to the file basename without its extension.
func derivePipelineID(file string) string {
	ir, _, err := compile.File(file, compile.Options{AllowSunset: true})
	if err == nil && ir != nil {
		if name := strings.TrimSpace(ir.Metadata.Name); name != "" {
			return name
		}
		if name := strings.TrimSpace(ir.Root.Label); name != "" {
			return name
		}
	}
	base := filepath.Base(file)
	return strings.TrimSpace(strings.TrimSuffix(base, filepath.Ext(base)))
}

func parseArchiveMode(raw string) (eusocia.ArchiveSourceMode, error) {
	switch strings.TrimSpace(raw) {
	case "", string(eusocia.ArchiveHash):
		return eusocia.ArchiveHash, nil
	case string(eusocia.ArchiveCompressed):
		return eusocia.ArchiveCompressed, nil
	case string(eusocia.ArchiveFull):
		return eusocia.ArchiveFull, nil
	default:
		return "", fmt.Errorf("invalid --archive-source %q: want hash, compressed, or full", raw)
	}
}

func cmdSunset(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "reason", hasValue: true},
		{name: "replaced-by", hasValue: true},
		{name: "archive-source", hasValue: true},
		{name: "prune-source", aliases: []string{"prune_source"}},
	})
	if err != nil {
		return usageError(stderr, "sunset", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	file, code, ok := singleFile("sunset", pf, stderr)
	if !ok {
		return code
	}
	reason := pf.get("reason")
	if strings.TrimSpace(reason) == "" {
		return usageError(stderr, "sunset", fmt.Errorf("--reason is required"))
	}
	mode, err := parseArchiveMode(pf.get("archive-source"))
	if err != nil {
		return usageError(stderr, "sunset", err)
	}

	pipelineID := strings.TrimSpace(pf.get("pipeline"))
	if pipelineID == "" {
		pipelineID = derivePipelineID(file)
	}
	if pipelineID == "" {
		return usageError(stderr, "sunset", fmt.Errorf("could not derive a pipeline id from %s; pass --pipeline", file))
	}

	store, err := openHistoryStore(pf.get("dir"))
	if err != nil {
		return failError(stderr, "sunset", err)
	}
	report, err := store.Sunset(history.SunsetOptions{
		PipelineID:  pipelineID,
		SourcePath:  file,
		Reason:      reason,
		ReplacedBy:  pf.get("replaced-by"),
		ArchiveMode: mode,
		PruneSource: pf.boolean("prune-source"),
	})
	if err != nil {
		return failError(stderr, "sunset", err)
	}

	rec := report.Record
	fmt.Fprintf(stdout, "Pipeline: %s\n", rec.PipelineID)
	fmt.Fprintf(stdout, "Tombstone digest: %s\n", rec.SourceDigest)
	fmt.Fprintf(stdout, "SourceDigest: %s\n", rec.SourceDigest)
	if rec.SemanticPlanHash != "" {
		fmt.Fprintf(stdout, "SemanticPlanHash: %s\n", rec.SemanticPlanHash)
	}
	fmt.Fprintf(stdout, "RunsFolded: %d\n", report.RunsFolded)
	fmt.Fprintf(stdout, "BytesReclaimed: %d\n", report.BytesReclaimed)
	fmt.Fprintf(stdout, "SourcePruned: %t\n", report.SourcePruned)
	return exitOK
}

// --- run ------------------------------------------------------------------

func cmdRun(args []string, stdout, stderr io.Writer) int {
	specs := append(append([]flagSpec{}, commonCompileFlags...),
		flagSpec{name: "dir", hasValue: true},
		flagSpec{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		flagSpec{name: "lockfile", hasValue: true},
		flagSpec{name: "pipeline", hasValue: true},
	)
	pf, err := parseFlags(args, specs)
	if err != nil {
		return usageError(stderr, "run", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	format, err := validateFormat("run", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "run", err)
	}
	file, code, ok := singleFile("run", pf, stderr)
	if !ok {
		return code
	}

	ir, diags, err := compile.File(file, compileOptions(pf, local.TargetID))
	if err != nil {
		return failError(stderr, "run", err)
	}
	if eusocia.HasErrors(diags) {
		printDiagnostics(stderr, diags)
		return exitError
	}
	if ir == nil {
		fmt.Fprintf(stderr, "eusocia run: %s: compilation produced no IR\n", file)
		printDiagnostics(stderr, diags)
		return exitError
	}

	tgt := local.NewTarget()
	plan, lowerDiags := tgt.Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(lowerDiags) {
		printDiagnostics(stderr, lowerDiags)
		return exitError
	}

	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	exec := local.NewExecutor(local.LocalOptions{
		PipelineID:   pf.get("pipeline"),
		SourcePath:   file,
		LockfilePath: pf.get("lockfile"),
		AllowSunset:  pf.boolean("allow-sunset"),
	})
	receipt, execErr := exec.Execute(context.Background(), plan, eusocia.Runtime{
		WorkDir:    workDir,
		HistoryDir: pf.get("history-dir"),
		Env:        os.Getenv,
	})

	if format == "json" && receipt.RunID != "" {
		data, merr := json.MarshalIndent(receipt, "", "  ")
		if merr != nil {
			return failError(stderr, "run", merr)
		}
		ensureNewline(stdout, data)
		if execErr != nil {
			fmt.Fprintf(stderr, "eusocia run: %v\n", execErr)
			return exitError
		}
		if !receipt.Succeeded {
			return exitError
		}
		return exitOK
	}
	if execErr != nil {
		return failError(stderr, "run", execErr)
	}

	if format == "json" {
		data, merr := json.MarshalIndent(receipt, "", "  ")
		if merr != nil {
			return failError(stderr, "run", merr)
		}
		ensureNewline(stdout, data)
	} else {
		fmt.Fprintf(stdout, "RunID: %s\n", receipt.RunID)
		fmt.Fprintf(stdout, "Target: %s\n", receipt.TargetID)
		fmt.Fprintf(stdout, "Succeeded: %t\n", receipt.Succeeded)
		if receipt.Diagnostic != nil {
			fmt.Fprintf(stdout, "Pipeline: %s\n", receipt.Diagnostic.PipelineID)
			fmt.Fprintf(stdout, "Status: %s\n", receipt.Diagnostic.Status)
			fmt.Fprintf(stdout, "Duration: %dms\n", receipt.Diagnostic.TotalDurationMS)
			for _, st := range receipt.Diagnostic.Steps {
				fmt.Fprintf(stdout, "  step %s (%s): status=%s duration=%dms\n",
					st.NodeID, st.Kind, st.Status, st.DurationMS)
			}
		}
	}
	if !receipt.Succeeded {
		return exitError
	}
	return exitOK
}
