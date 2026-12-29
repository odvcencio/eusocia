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
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/cache"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/examples"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/internal/explain"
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
	case "version", "--version", "-v":
		if len(args) != 1 {
			return usageError(stderr, "version", fmt.Errorf("expected no arguments"))
		}
		fmt.Fprintln(stdout, "eusocia v"+eusocia.Version)
		return exitOK
	case "guide":
		return cmdGuide(args[1:], stdout, stderr)
	case "init":
		return cmdInit(args[1:], stdout, stderr)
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
	case "backfill":
		return cmdBackfill(args[1:], stdout, stderr)
	case "recover":
		return cmdRecover(args[1:], stdout, stderr)
	case "cron":
		return cmdCron(args[1:], stdout, stderr)
	case "ui":
		return cmdUI(args[1:], stdout, stderr)
	case "serve":
		return cmdServe(args[1:], stdout, stderr)
	case "runs":
		return cmdRuns(args[1:], stdout, stderr)
	case "resume":
		return cmdResume(args[1:], stdout, stderr)
	case "approve":
		return cmdApprove(args[1:], stdout, stderr)
	case "signal":
		return cmdSignal(args[1:], stdout, stderr)
	case "pause":
		return cmdPause(args[1:], stdout, stderr)
	case "stop", "cancel":
		return cmdStop(args[1:], stdout, stderr)
	case "status":
		return cmdStatus(args[1:], stdout, stderr)
	case "adapters":
		return cmdAdapters(args[1:], stdout, stderr)
	case "history":
		return cmdHistory(args[1:], stdout, stderr)
	case "cache":
		return cmdCache(args[1:], stdout, stderr)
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
  version                                   Print the release version
  guide [recovery|adapters]                 Read a bundled guide offline
  init [file.eus]                           Create a starter (default pipeline.eus)
  cron install|status|run|pause|resume|remove  Schedule a local recipe (Linux user timers)
  parse [--format sexpr|json] <file.eus>
  check [--allow-sunset] [--target NAME] [--param K=V]... [--adapter-schema FILE]... [--format text|json] <file.eus>
  fmt [--check|-w] <file.eus>
  ui [--port PORT] [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--lockfile FILE] [--adapter-schema FILE]... [--max-parallel N] [--redact-labels] [file.eus]...  Open the Eusocia control center
  serve [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--lockfile FILE] [--adapter-schema FILE]... [--webhook-addr ADDR] [--webhook-secret SECRET] [--max-concurrent N] [--recover-interval DUR] [--recover-crashed] [--watch PATH=FILE]... [--ui] [--ui-port PORT] [--max-parallel N] [--redact-labels] [file.eus]...  Run webhook, watch, recovery, and UI daemon
  explain [--fixtures FILE] [--allow-sunset] [--param K=V]... [--adapter-schema FILE]... [--target-node NAME]... [--from-node NAME]... [--format text|json] <file.eus>
  emit [--target eusocia-ir-json|github-actions|slurm|ax] [--allow-sunset] [--param K=V]... [--adapter-schema FILE]... [-o FILE] <file.eus>
  run [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--remote-cache URL] [--remote-cache-readonly] [--no-cache] [--refresh-cache] [--lockfile FILE] [--pipeline NAME] [--max-parallel N] [--target-node NAME]... [--from-node NAME]... [--param K=V]... [--allow-sunset] [--adapter-schema FILE]... [--format text|json] <file.eus>
  backfill --partition KEY (--range START..END [--step STEP] | --values A,B) [--concurrency N] [--max-parallel N] [--skip-completed] [--continue-on-error] [--dry-run] [--dir DIR] [--runs-dir DIR] [--cache-dir DIR] [--remote-cache URL] [--format text|json] <file.eus>
  recover [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--remote-cache URL] [--pipeline NAME] [--max-parallel N] [--resume] [--format text|json]
  runs [--dir DIR] [--runs-dir DIR] [--status waiting|running|ok|failed] [--pipeline NAME] [--format text|json]
  status [--dir DIR] [--runs-dir DIR] [--events | --follow] [--format text|json|osc] <run-id>
  resume [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--remote-cache URL] [--remote-cache-readonly] [--no-cache] [--refresh-cache] [--lockfile FILE] [--pipeline NAME] [--max-parallel N] [--param K=V]... [--allow-sunset] [--adapter-schema FILE]... [--format text|json] <run-id> [file.eus]
  approve [--dir DIR] [--runs-dir DIR] [--node ID] [--decision approve|reject] [--reason TEXT] [--by NAME] [--format text|json] <run-id>
  signal [--dir DIR] [--runs-dir DIR] [--payload TEXT] [--format text|json] <run-id> <signal-name>
  pause [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-id>
  stop [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-id>
  cancel [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-id>
  adapters verify <eusocia.adapters.lock>
  adapters list [eusocia.adapters.lock]
  adapters pin --dialect D --command CMD [--name N] [--schema PATH] [--out FILE] [-- arg...]
  adapters doctor [eusocia.adapters.lock]
  history [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] [--format text|json]
  history compact [--dir DIR] [--backend corkscrew|json] --pipeline NAME [--keep-runs N] [--keep-for DUR]
  history search [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] [--kind run|sunset|resolution] [--limit N] [--format text|json] <query>
  history compare [--dir DIR] [--backend corkscrew|json] --pipeline NAME (--from-plan A --to-plan B | --from-env A --to-env B) [--format text|json]
  history at [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] --at RFC3339 [--format text|json]
  history flush [--dir DIR] [--backend corkscrew|json]
  history recall [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--limit N] [--format text|json] <query>
  cache gc [--dir DIR] [--max-age DUR]
  cache serve [--dir DIR] [--listen 127.0.0.1:7890] [--token-env VAR] [--read-only]
  sunset [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] --reason TEXT [--replaced-by PATH] [--archive-source hash|compressed|full] [--prune-source] <file.eus>
`)
}

func cmdInit(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, nil)
	if err != nil {
		return usageError(stderr, "init", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	path := "pipeline.eus"
	if len(pf.positionals) > 1 {
		return usageError(stderr, "init", fmt.Errorf("expected at most one path"))
	}
	if len(pf.positionals) == 1 {
		path = pf.positionals[0]
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return failError(stderr, "init", err)
	}
	_, writeErr := io.WriteString(f, examples.Starter)
	closeErr := f.Close()
	if writeErr != nil {
		return failError(stderr, "init", writeErr)
	}
	if closeErr != nil {
		return failError(stderr, "init", closeErr)
	}
	fmt.Fprintf(stdout, "Created %s\n", path)
	return exitOK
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

var maxParallelSpec = flagSpec{name: "max-parallel", aliases: []string{"max_parallel"}, hasValue: true}

// maxParallelFlag returns how many steps of a run may execute at once, or 0 for
// the engine's default.
func maxParallelFlag(p parsedFlags) (int, error) {
	raw := strings.TrimSpace(p.get(maxParallelSpec.name))
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid --max-parallel %q", raw)
	}
	return n, nil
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
func compileOptions(pf parsedFlags, targetName string) (compile.Options, error) {
	params, err := parseCLIParams(pf.getAll("param"))
	if err != nil {
		return compile.Options{}, err
	}
	return compile.Options{
		AllowSunset:    pf.boolean("allow-sunset"),
		TargetName:     targetName,
		AdapterSchemas: pf.getAll("adapter-schema"),
		Params:         params,
	}, nil
}

func parseCLIParams(raws []string) (map[string]eusocia.Value, error) {
	if len(raws) == 0 {
		return nil, nil
	}
	out := make(map[string]eusocia.Value, len(raws))
	for _, raw := range raws {
		idx := strings.IndexByte(raw, '=')
		if idx <= 0 {
			return nil, fmt.Errorf("invalid --param %q: expected KEY=VALUE", raw)
		}
		key := strings.TrimSpace(raw[:idx])
		if key == "" {
			return nil, fmt.Errorf("invalid --param %q: empty key", raw)
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("duplicate --param %q", key)
		}
		val, err := parseCLIParamValue(raw[idx+1:])
		if err != nil {
			return nil, fmt.Errorf("invalid --param %q: %w", raw, err)
		}
		out[key] = val
	}
	return out, nil
}

func parseCLIParamValue(raw string) (eusocia.Value, error) {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "true":
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: true}, nil
	case "false":
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: false}, nil
	}
	if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && trimmed != "" && trimmed[0] != '+' {
		return eusocia.Value{Kind: eusocia.ValueInt, Int: n}, nil
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return eusocia.Value{}, fmt.Errorf("parse JSON value: %w", err)
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			return eusocia.Value{}, fmt.Errorf("parse JSON value: unexpected trailing input")
		}
		return jsonAnyToEusValue(v)
	}
	return eusocia.Value{Kind: eusocia.ValueString, String: raw}, nil
}

func jsonAnyToEusValue(v any) (eusocia.Value, error) {
	switch tv := v.(type) {
	case bool:
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: tv}, nil
	case json.Number:
		s := tv.String()
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: n}, nil
		}
		return eusocia.Value{Kind: eusocia.ValueDecimal, Decimal: s}, nil
	case string:
		return eusocia.Value{Kind: eusocia.ValueString, String: tv}, nil
	case []any:
		list := make([]eusocia.Value, 0, len(tv))
		for _, elem := range tv {
			ev, err := jsonAnyToEusValue(elem)
			if err != nil {
				return eusocia.Value{}, err
			}
			list = append(list, ev)
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: list}, nil
	case map[string]any:
		m := make(map[string]eusocia.Value, len(tv))
		for k, elem := range tv {
			ev, err := jsonAnyToEusValue(elem)
			if err != nil {
				return eusocia.Value{}, err
			}
			m[k] = ev
		}
		return eusocia.Value{Kind: eusocia.ValueMap, Map: m}, nil
	case nil:
		return eusocia.Value{Kind: eusocia.ValueString, String: ""}, nil
	default:
		return eusocia.Value{}, fmt.Errorf("unsupported JSON parameter type %T", v)
	}
}

var commonCompileFlags = []flagSpec{
	{name: "allow-sunset", aliases: []string{"allow_sunset"}},
	{name: "adapter-schema", aliases: []string{"adapter_schema"}, hasValue: true},
	{name: "param", hasValue: true},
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

	copts, err := compileOptions(pf, pf.get("target"))
	if err != nil {
		return usageError(stderr, "check", err)
	}
	_, copts.AdapterSchemas = discoverAdapters(".", file, "", copts.AdapterSchemas)
	_, diags, err := compile.File(file, copts)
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
	specs := append(append([]flagSpec{}, commonCompileFlags...),
		flagSpec{name: "fixtures", hasValue: true},
		flagSpec{name: "target-node", aliases: []string{"target_node"}, hasValue: true},
		flagSpec{name: "from-node", aliases: []string{"from_node"}, hasValue: true},
	)
	pf, err := parseFlags(args, specs)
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

	copts, err := compileOptions(pf, "")
	if err != nil {
		return usageError(stderr, "explain", err)
	}
	_, copts.AdapterSchemas = discoverAdapters(".", file, "", copts.AdapterSchemas)
	ir, diags, err := compile.File(file, copts)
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
	ir, err = applySubgraphSlice(ir, pf)
	if err != nil {
		return failError(stderr, "explain", err)
	}

	var fixtures io.Reader
	if paths := pf.getAll("fixtures"); len(paths) > 0 {
		if len(paths) != 1 || paths[0] == "" {
			return usageError(stderr, "explain", fmt.Errorf("use --fixtures once with a file path"))
		}
		f, err := os.Open(paths[0])
		if err != nil {
			return failError(stderr, "explain", err)
		}
		defer f.Close()
		fixtures = f
	}
	report, err := explain.ExplainWithFixtures(ir, fixtures)
	if err != nil {
		return failError(stderr, "explain", err)
	}
	if format == "json" {
		data, err := explain.RenderJSON(report)
		if err != nil {
			return failError(stderr, "explain", err)
		}
		ensureNewline(stdout, data)
	} else {
		ensureNewlineString(stdout, explain.RenderText(report))
	}
	if report.FixturePreview != nil && report.FixturePreview.Missing > 0 {
		return exitError
	}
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

	copts, err := compileOptions(pf, target)
	if err != nil {
		return usageError(stderr, "emit", err)
	}
	_, copts.AdapterSchemas = discoverAdapters(".", file, "", copts.AdapterSchemas)
	ir, diags, err := compile.File(file, copts)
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
	case "list":
		return cmdAdaptersList(args[1:], stdout, stderr)
	case "pin":
		return cmdAdaptersPin(args[1:], stdout, stderr)
	case "doctor":
		return cmdAdaptersDoctor(args[1:], stdout, stderr)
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
	if len(args) > 0 {
		switch args[0] {
		case "compact":
			return cmdHistoryCompact(args[1:], stdout, stderr)
		case "search":
			return cmdHistorySearch(args[1:], stdout, stderr)
		case "compare":
			return cmdHistoryCompare(args[1:], stdout, stderr)
		case "at":
			return cmdHistoryAt(args[1:], stdout, stderr)
		case "flush":
			return cmdHistoryFlush(args[1:], stdout, stderr)
		case "recall":
			return cmdHistoryRecall(args[1:], stdout, stderr)
		case "-h", "--help", "help":
			printUsage(stdout)
			return exitOK
		}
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

func openHistoryStore(dir, backend string) (*history.Store, error) {
	return history.NewStoreWithBackend(dir, history.BackendKind(strings.TrimSpace(backend)))
}

func cmdHistoryQuery(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "backend", hasValue: true},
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

	store, err := openHistoryStore(pf.get("dir"), pf.get("backend"))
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

	return writeHistoryQueryResult(stdout, stderr, "history", format, pipeline, result)
}

func writeHistoryQueryResult(stdout, stderr io.Writer, cmd, format, pipeline string, result history.QueryResult) int {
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
			return failError(stderr, cmd, merr)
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
		{name: "backend", hasValue: true},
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

	store, err := openHistoryStore(pf.get("dir"), pf.get("backend"))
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

func cmdHistorySearch(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "backend", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "env", aliases: []string{"env-fingerprint"}, hasValue: true},
		{name: "kind", hasValue: true},
		{name: "limit", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "history search", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	format, err := validateFormat("history search", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "history search", err)
	}
	limit := 10
	if raw := strings.TrimSpace(pf.get("limit")); raw != "" {
		n, perr := strconv.Atoi(raw)
		if perr != nil || n <= 0 {
			return usageError(stderr, "history search", fmt.Errorf("invalid --limit %q", raw))
		}
		limit = n
	}
	store, err := openHistoryStore(pf.get("dir"), pf.get("backend"))
	if err != nil {
		return failError(stderr, "history search", err)
	}
	hits, err := store.Search(history.SearchQuery{
		Query:          strings.Join(pf.positionals, " "),
		PipelineID:     pf.get("pipeline"),
		EnvFingerprint: pf.get("env"),
		Kind:           pf.get("kind"),
		Limit:          limit,
	})
	if err != nil {
		return failError(stderr, "history search", err)
	}
	if format == "json" {
		if hits == nil {
			hits = []history.SearchHit{}
		}
		data, merr := json.MarshalIndent(hits, "", "  ")
		if merr != nil {
			return failError(stderr, "history search", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	if len(hits) == 0 {
		fmt.Fprintln(stdout, "(no hits)")
		return exitOK
	}
	for _, h := range hits {
		fmt.Fprintf(stdout, "%s\tkind=%s\tpipeline=%s\tstatus=%s\tscore=%.3f\t%s\n",
			h.ID, h.Kind, h.PipelineID, h.Status, h.Score, h.Summary)
	}
	return exitOK
}

func cmdHistoryCompare(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "backend", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "from-plan", aliases: []string{"from_plan"}, hasValue: true},
		{name: "to-plan", aliases: []string{"to_plan"}, hasValue: true},
		{name: "from-env", aliases: []string{"from_env"}, hasValue: true},
		{name: "to-env", aliases: []string{"to_env"}, hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "history compare", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "history compare", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	format, err := validateFormat("history compare", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "history compare", err)
	}
	store, err := openHistoryStore(pf.get("dir"), pf.get("backend"))
	if err != nil {
		return failError(stderr, "history compare", err)
	}
	rep, err := store.Compare(history.CompareOptions{
		PipelineID: pf.get("pipeline"),
		FromPlan:   pf.get("from-plan"),
		ToPlan:     pf.get("to-plan"),
		FromEnv:    pf.get("from-env"),
		ToEnv:      pf.get("to-env"),
	})
	if err != nil {
		return failError(stderr, "history compare", err)
	}
	if format == "json" {
		data, merr := json.MarshalIndent(rep, "", "  ")
		if merr != nil {
			return failError(stderr, "history compare", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	fmt.Fprintf(stdout, "Pipeline: %s (%s)\n", rep.PipelineID, rep.Dimension)
	fmt.Fprintf(stdout, "From (%s): runs=%d success=%d (%.1f%%) p50=%dms p95=%dms\n",
		rep.From.Label, rep.From.Runs, rep.From.Success, rep.From.SuccessRate*100, rep.From.P50MS, rep.From.P95MS)
	fmt.Fprintf(stdout, "To (%s): runs=%d success=%d (%.1f%%) p50=%dms p95=%dms\n",
		rep.To.Label, rep.To.Runs, rep.To.Success, rep.To.SuccessRate*100, rep.To.P50MS, rep.To.P95MS)
	fmt.Fprintf(stdout, "Delta: success=%+.1fpp p50=%+.1f%% p95=%+.1f%%\n",
		rep.SuccessDeltaPP, rep.P50DeltaPct, rep.P95DeltaPct)
	for _, sd := range rep.StepDeltas {
		fmt.Fprintf(stdout, "  step %s: from=%dms to=%dms (%.1f%%) pass=%.1f%%->%.1f%%\n",
			sd.StepKey, sd.FromP50MS, sd.ToP50MS, sd.LatencyDeltaPct, sd.FromPassRate*100, sd.ToPassRate*100)
	}
	return exitOK
}

func cmdHistoryAt(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "backend", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "env", aliases: []string{"env-fingerprint"}, hasValue: true},
		{name: "at", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "history at", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "history at", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	format, err := validateFormat("history at", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "history at", err)
	}
	atRaw := strings.TrimSpace(pf.get("at"))
	if atRaw == "" {
		return usageError(stderr, "history at", fmt.Errorf("--at RFC3339 timestamp is required"))
	}
	ts, err := time.Parse(time.RFC3339Nano, atRaw)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, atRaw)
		if err != nil {
			return usageError(stderr, "history at", fmt.Errorf("invalid --at %q: want RFC3339", atRaw))
		}
	}
	store, err := openHistoryStore(pf.get("dir"), pf.get("backend"))
	if err != nil {
		return failError(stderr, "history at", err)
	}
	pipeline := pf.get("pipeline")
	res, err := store.QueryAt(history.QueryFilter{
		PipelineID:     pipeline,
		EnvFingerprint: pf.get("env"),
	}, ts)
	if err != nil {
		return failError(stderr, "history at", err)
	}
	return writeHistoryQueryResult(stdout, stderr, "history at", format, pipeline, res)
}

func cmdHistoryFlush(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "backend", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "history flush", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "history flush", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	store, err := openHistoryStore(pf.get("dir"), pf.get("backend"))
	if err != nil {
		return failError(stderr, "history flush", err)
	}
	n, err := store.Flush()
	if err != nil {
		return failError(stderr, "history flush", err)
	}
	fmt.Fprintf(stdout, "Flushed: %d\n", n)
	return exitOK
}

func cmdHistoryRecall(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "backend", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "limit", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "history recall", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	format, err := validateFormat("history recall", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "history recall", err)
	}
	limit := 5
	if raw := strings.TrimSpace(pf.get("limit")); raw != "" {
		n, perr := strconv.Atoi(raw)
		if perr != nil || n <= 0 {
			return usageError(stderr, "history recall", fmt.Errorf("invalid --limit %q", raw))
		}
		limit = n
	}
	store, err := openHistoryStore(pf.get("dir"), pf.get("backend"))
	if err != nil {
		return failError(stderr, "history recall", err)
	}
	recs, err := store.RecallResolutions(pf.get("pipeline"), strings.Join(pf.positionals, " "), limit)
	if err != nil {
		return failError(stderr, "history recall", err)
	}
	if format == "json" {
		if recs == nil {
			recs = []history.ResolutionRecord{}
		}
		data, merr := json.MarshalIndent(recs, "", "  ")
		if merr != nil {
			return failError(stderr, "history recall", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	if len(recs) == 0 {
		fmt.Fprintln(stdout, "(no matching resolutions)")
		return exitOK
	}
	for _, r := range recs {
		fmt.Fprintf(stdout, "%s\tpipeline=%s\tfix=%s\t%s\n", r.ID, r.PipelineID, r.FixCommit, r.Explanation)
	}
	return exitOK
}

// --- cache ----------------------------------------------------------------

func cmdCache(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "eusocia cache: expected subcommand \"gc\" or \"serve\"\n")
		printUsage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		printUsage(stdout)
		return exitOK
	case "gc":
		return cmdCacheGC(args[1:], stdout, stderr)
	case "serve":
		return cmdCacheServe(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "eusocia cache: unknown subcommand %q\n", args[0])
		printUsage(stderr)
		return exitUsage
	}
}

func cmdCacheServe(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "listen", hasValue: true},
		{name: "token-env", aliases: []string{"token_env"}, hasValue: true},
		{name: "read-only", aliases: []string{"read_only"}},
	})
	if err != nil {
		return usageError(stderr, "cache serve", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "cache serve", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	listen := strings.TrimSpace(pf.get("listen"))
	if listen == "" {
		listen = "127.0.0.1:7890"
	}
	var token string
	if envName := strings.TrimSpace(pf.get("token-env")); envName != "" {
		token = os.Getenv(envName)
		if strings.TrimSpace(token) == "" {
			return failError(stderr, "cache serve", fmt.Errorf("environment variable %s is empty", envName))
		}
	}
	c, err := cache.NewActionCache(pf.get("dir"))
	if err != nil {
		return failError(stderr, "cache serve", err)
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return failError(stderr, "cache serve", err)
	}
	defer ln.Close()

	srv := &http.Server{
		Handler:           cache.NewCASHandler(c, cache.CASServerOptions{Token: token, ReadOnly: pf.boolean("read-only")}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Fprintf(stdout, "CAS listening on http://%s\n", ln.Addr().String())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return failError(stderr, "cache serve", err)
	}
	return exitOK
}

func cmdCacheGC(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "max-age", aliases: []string{"max_age"}, hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "cache gc", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "cache gc", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	maxAge := 7 * 24 * time.Hour
	if raw := strings.TrimSpace(pf.get("max-age")); raw != "" {
		d, perr := parseKeepFor(raw)
		if perr != nil {
			return usageError(stderr, "cache gc", fmt.Errorf("invalid --max-age %q: %v", raw, perr))
		}
		maxAge = d
	}
	c, err := cache.NewActionCache(pf.get("dir"))
	if err != nil {
		return failError(stderr, "cache gc", err)
	}
	rep, err := c.GC(maxAge)
	if err != nil {
		return failError(stderr, "cache gc", err)
	}
	fmt.Fprintf(stdout, "ActionsRemoved: %d\nBlobsRemoved: %d\nBytesReclaimed: %d\n",
		rep.ActionsRemoved, rep.BlobsRemoved, rep.BytesReclaimed)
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
		{name: "backend", hasValue: true},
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

	store, err := openHistoryStore(pf.get("dir"), pf.get("backend"))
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

// The compiler resolves declared overrides into typed IR inputs. Passing
// the original strings to the executor would overwrite those values.
// Only undeclared variables still need a separate binding at run time.
func runtimeBindings(ir *eusocia.IR, params map[string]eusocia.Value) map[string]eusocia.Value {
	extra := maps.Clone(params)
	for _, input := range ir.Inputs {
		delete(extra, input.Name)
	}
	return extra
}

// --- run ------------------------------------------------------------------

func cmdRun(args []string, stdout, stderr io.Writer) int {
	specs := append(append([]flagSpec{}, commonCompileFlags...),
		flagSpec{name: "dir", hasValue: true},
		flagSpec{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		flagSpec{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		flagSpec{name: "backend", hasValue: true},
		flagSpec{name: "cache-dir", aliases: []string{"cache_dir"}, hasValue: true},
		flagSpec{name: "remote-cache", aliases: []string{"remote_cache"}, hasValue: true},
		flagSpec{name: "remote-cache-readonly", aliases: []string{"remote_cache_readonly"}},
		flagSpec{name: "no-cache", aliases: []string{"no_cache"}},
		flagSpec{name: "refresh-cache", aliases: []string{"refresh_cache"}},
		flagSpec{name: "lockfile", hasValue: true},
		flagSpec{name: "pipeline", hasValue: true},
		flagSpec{name: "target-node", aliases: []string{"target_node"}, hasValue: true},
		flagSpec{name: "from-node", aliases: []string{"from_node"}, hasValue: true},
		maxParallelSpec,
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
	maxParallel, err := maxParallelFlag(pf)
	if err != nil {
		return usageError(stderr, "run", err)
	}
	file, code, ok := singleFile("run", pf, stderr)
	if !ok {
		return code
	}

	copts, err := compileOptions(pf, local.TargetID)
	if err != nil {
		return usageError(stderr, "run", err)
	}
	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	lockPath, discoveredSchemas := discoverAdapters(workDir, file, pf.get("lockfile"), copts.AdapterSchemas)
	copts.AdapterSchemas = discoveredSchemas
	ir, diags, err := compile.File(file, copts)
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
	ir, err = applySubgraphSlice(ir, pf)
	if err != nil {
		return failError(stderr, "run", err)
	}

	tgt := local.NewTarget()
	plan, lowerDiags := tgt.Lower(ir, eusocia.LowerOptions{Params: runtimeBindings(ir, copts.Params)})
	if eusocia.HasErrors(lowerDiags) {
		printDiagnostics(stderr, lowerDiags)
		return exitError
	}

	remoteURL, remoteToken, remoteRO := remoteCacheFromFlags(pf)
	var onEvent func(eusocia.AdapterEvent)
	if format == "text" {
		onEvent = func(ev eusocia.AdapterEvent) {
			if strings.TrimSpace(ev.Message) == "" {
				return
			}
			level := ev.Level
			if level == "" {
				level = "info"
			}
			fmt.Fprintf(stderr, "[event:%s] %s\n", level, ev.Message)
		}
	}
	exec := local.NewExecutor(local.LocalOptions{
		PipelineID:          pf.get("pipeline"),
		SourcePath:          file,
		LockfilePath:        lockPath,
		AllowSunset:         pf.boolean("allow-sunset"),
		NoCache:             pf.boolean("no-cache"),
		RefreshCache:        pf.boolean("refresh-cache"),
		CacheDir:            pf.get("cache-dir"),
		RemoteCacheURL:      remoteURL,
		RemoteCacheToken:    remoteToken,
		RemoteCacheReadOnly: remoteRO,
		HistoryBackend:      pf.get("backend"),
		RunsDir:             pf.get("runs-dir"),
		MaxParallel:         maxParallel,
		OnEvent:             onEvent,
	})
	ctx, stop := engineContext()
	defer stop()
	finish := startTerminalStatus(stderr)
	receipt, execErr := exec.Execute(ctx, plan, eusocia.Runtime{
		WorkDir:    workDir,
		HistoryDir: pf.get("history-dir"),
		RunsDir:    pf.get("runs-dir"),
		Env:        os.Getenv,
		Secrets:    local.EnvSecrets,
	})
	finish(receipt, execErr)
	return renderRunReceipt("run", receipt, execErr, format, stdout, stderr)
}

func splitCSVFlags(raws []string) []string {
	var out []string
	for _, r := range raws {
		for _, part := range strings.Split(r, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func applySubgraphSlice(ir *eusocia.IR, pf parsedFlags) (*eusocia.IR, error) {
	targets := splitCSVFlags(pf.getAll("target-node"))
	froms := splitCSVFlags(pf.getAll("from-node"))
	if len(targets) == 0 && len(froms) == 0 {
		return ir, nil
	}
	return eusocia.SelectSubgraph(ir, eusocia.SelectOptions{
		Targets: targets,
		From:    froms,
	})
}

func remoteCacheFromFlags(pf parsedFlags) (urlStr, token string, readOnly bool) {
	urlStr = strings.TrimSpace(pf.get("remote-cache"))
	if urlStr == "" {
		urlStr = strings.TrimSpace(os.Getenv("EUSOCIA_REMOTE_CACHE"))
	}
	token = strings.TrimSpace(os.Getenv("EUSOCIA_CACHE_TOKEN"))
	readOnly = pf.boolean("remote-cache-readonly")
	return urlStr, token, readOnly
}
