package stdio_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	stdio "github.com/odvcencio/eusocia/adapter/stdio"
)

const (
	helperEnv     = "EUSOCIA_STDIO_TEST_HELPER"
	helperModeEnv = "EUSOCIA_STDIO_TEST_HELPER_MODE"
)

// TestMain turns this test binary into a helper adapter subprocess when
// the helper env flag is set (see helperEntry). The Runner re-executes
// os.Args[0] with that flag, so the live tests exercise real pipes and a
// real process boundary.
func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(runHelperProcess())
	}
	os.Exit(m.Run())
}

// TestHelperProcess is a stub reached only if the binary is run without
// the helper env flag being intercepted by TestMain.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		t.Skip("helper process stub")
	}
}

func runHelperProcess() int {
	mode := os.Getenv(helperModeEnv)
	switch mode {
	case "malformed", "eof":
		return runRawHelper(mode)
	}
	if err := stdio.ServeStdio(context.Background(), os.Stdin, os.Stdout, helperHandler{mode: mode}); err != nil {
		fmt.Fprintln(os.Stderr, "helper serve:", err)
		return 1
	}
	return 0
}

type helperHandler struct{ mode string }

func (h helperHandler) Prepare(context.Context, eusocia.AdapterPrepareRequest) (eusocia.AdapterPrepareResponse, error) {
	switch h.mode {
	case "prepare_fail":
		return eusocia.AdapterPrepareResponse{Ready: false, Error: "not ready: missing runtime"}, nil
	default:
		return eusocia.AdapterPrepareResponse{Ready: true, RuntimeVersion: "test-runtime/1"}, nil
	}
}

func (h helperHandler) Invoke(ctx context.Context, req eusocia.AdapterInvokeRequest, emit func(eusocia.AdapterEvent)) (eusocia.AdapterResult, error) {
	switch h.mode {
	case "ok":
		emit(eusocia.AdapterEvent{Type: "log", Level: "info", Message: "starting work", Progress: 0.5, CostMicrosUSD: 10})
		return eusocia.AdapterResult{
			Status: eusocia.AdapterStatusOK,
			Outputs: map[string]eusocia.Value{
				"result": {Kind: eusocia.ValueString, String: "done"},
				"count":  {Kind: eusocia.ValueInt, Int: 3},
			},
			EvidenceDigests: map[string]string{"log": "sha256:feed"},
			CostMicrosUSD:   12345,
		}, nil
	case "domain_failed":
		emit(eusocia.AdapterEvent{Type: "log", Level: "warning", Message: "assertion about to fail", Progress: 1})
		return eusocia.AdapterResult{
			Status:        eusocia.AdapterStatusDomainFailed,
			Error:         "assertion failed",
			CostMicrosUSD: 1000,
		}, nil
	case "infra_error":
		emit(eusocia.AdapterEvent{Type: "log", Level: "error", Message: "backend unreachable"})
		return eusocia.AdapterResult{
			Status:        eusocia.AdapterStatusInfraError,
			Error:         "backend unavailable",
			CostMicrosUSD: 5,
		}, fmt.Errorf("backend unavailable")
	case "block":
		select {
		case <-ctx.Done():
			return eusocia.AdapterResult{Status: eusocia.AdapterStatusInfraError, Error: ctx.Err().Error()}, ctx.Err()
		case <-time.After(30 * time.Second):
			return eusocia.AdapterResult{Status: eusocia.AdapterStatusInfraError, Error: "helper block timed out"}, nil
		}
	default:
		return eusocia.AdapterResult{
			Status: eusocia.AdapterStatusInfraError,
			Error:  fmt.Sprintf("unknown helper mode %q", h.mode),
		}, nil
	}
}

// runRawHelper speaks just enough protocol by hand to produce malformed
// NDJSON or a bare EOF where a result belongs.
func runRawHelper(mode string) int {
	reader := bufio.NewReader(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var env eusocia.MessageEnvelope
			if jerr := json.Unmarshal(bytes.TrimSpace(line), &env); jerr != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			switch env.Type {
			case eusocia.AdapterMessagePrepare:
				payload, _ := json.Marshal(eusocia.AdapterPrepareResponse{Ready: true, RuntimeVersion: "raw-runtime/1"})
				_ = enc.Encode(eusocia.MessageEnvelope{Type: eusocia.AdapterMessagePrepare, Payload: payload})
			case eusocia.AdapterMessageInvoke:
				if mode == "malformed" {
					fmt.Fprintln(os.Stdout, "this is not json{{{")
					_, _ = io.Copy(io.Discard, os.Stdin)
				}
				return 0 // eof mode: exit without a terminal result
			}
		}
		if err != nil {
			return 0
		}
	}
}

// --- manifest ---

const testManifestJSON = `{
  "version": "eusocia.adapter/v1",
  "name": "python-runtime",
  "dialect": "py",
  "dialect_version": "3.12",
  "description": "BYO Python runtime",
  "kinds": [
    {
      "name": "py.run",
      "description": "run python code",
      "requires_label": true,
      "attributes": {
        "code": {"type": "string", "required": true, "description": "source code"},
        "platform": {"type": "string", "required": false, "deprecated": "use runtime"},
        "enabled": {"type": "bool", "required": false},
        "retries": {"type": "int", "required": false},
        "timeout": {"type": "duration", "required": false},
        "budget": {"type": "money", "required": false},
        "payload": {"type": "bytes", "required": false},
        "workdir": {"type": "path", "required": false},
        "cmd": {"type": "command", "required": false},
        "argv": {"type": "list<string>", "required": true},
        "matrix": {"type": "list<list<int>>", "required": false},
        "scores": {"type": "map<string,int>", "required": false},
        "nickname": {"type": "option<string>", "required": false},
        "outcome": {"type": "result<string,string>", "required": false},
        "output": {"type": "artifact<path>", "required": false},
        "checksum": {"type": "evidence<sha256>", "required": false},
        "token": {"type": "secret<string>", "required": false},
        "config": {"type": "record{name:string,retries:int}", "required": false},
        "custom": {"type": "py.Custom", "required": false}
      },
      "inputs": [
        {"name": "stdin", "type": "string", "required": false},
        {"name": "artifact", "type": "artifact<path>", "required": true}
      ],
      "outputs": [
        {"name": "result", "type": "string", "required": true},
        {"name": "log", "type": "string", "required": false},
        {"name": "bundle", "type": "artifact<path>", "required": true}
      ],
      "effects": ["execute", "read"]
    },
    {
      "name": "py.noop",
      "description": "does nothing",
      "requires_label": false
    }
  ],
  "capabilities": {"retry": true, "structured_argv": true, "cost_accounting": true, "run_telemetry": true}
}`

func TestDecodeManifestAndDialect(t *testing.T) {
	m, err := stdio.DecodeManifest(strings.NewReader(testManifestJSON))
	if err != nil {
		t.Fatalf("DecodeManifest: %v", err)
	}
	if m.Version != eusocia.AdapterVersion {
		t.Fatalf("Version = %q, want %q", m.Version, eusocia.AdapterVersion)
	}
	if m.Name != "python-runtime" || m.Dialect != "py" || m.DialectVersion != "3.12" {
		t.Fatalf("manifest identity = %+v", m)
	}
	if !m.Capabilities.Retry || !m.Capabilities.StructuredArgv || !m.Capabilities.CostAccounting {
		t.Fatalf("capabilities = %+v", m.Capabilities)
	}
	if len(m.Kinds) != 2 {
		t.Fatalf("kinds = %d, want 2", len(m.Kinds))
	}

	// LoadManifest from disk agrees with DecodeManifest.
	path := filepath.Join(t.TempDir(), "adapter.schema.json")
	if err := os.WriteFile(path, []byte(testManifestJSON), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	loaded, err := stdio.LoadManifest(path)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if !reflect.DeepEqual(m, loaded) {
		t.Fatalf("LoadManifest mismatch:\n got %+v\nwant %+v", loaded, m)
	}
	if _, err := stdio.LoadManifest(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("LoadManifest missing file: want error, got nil")
	}

	d := stdio.ManifestDialect(m)
	if got, want := d.ID(), (eusocia.DialectRef{Name: "py", Version: "3.12"}); got != want {
		t.Fatalf("ID() = %+v, want %+v", got, want)
	}
	schema := d.Schema()
	spec, ok := schema.Kinds["py.run"]
	if !ok {
		t.Fatalf("schema kinds = %v, missing py.run", schema.Kinds)
	}
	if _, ok := schema.Kinds["py.noop"]; !ok {
		t.Fatalf("schema kinds = %v, missing py.noop", schema.Kinds)
	}
	if spec.Description != "run python code" || !spec.RequiresLabel {
		t.Fatalf("kind spec = %+v", spec)
	}

	for name, wantKind := range map[string]eusocia.TypeKind{
		"code":     eusocia.TypeString,
		"enabled":  eusocia.TypeBool,
		"retries":  eusocia.TypeInt,
		"timeout":  eusocia.TypeDuration,
		"budget":   eusocia.TypeMoney,
		"payload":  eusocia.TypeBytes,
		"workdir":  eusocia.TypePath,
		"cmd":      eusocia.TypeCommand,
		"platform": eusocia.TypeString,
	} {
		attr, ok := spec.Attributes[name]
		if !ok {
			t.Fatalf("missing attribute %q in %v", name, spec.Attributes)
		}
		if attr.Type.Kind != wantKind {
			t.Errorf("attribute %q type kind = %q, want %q (type %+v)", name, attr.Type.Kind, wantKind, attr.Type)
		}
	}
	if !spec.Attributes["code"].Required || spec.Attributes["code"].Description != "source code" {
		t.Errorf("code attribute = %+v", spec.Attributes["code"])
	}
	if got := spec.Attributes["platform"].Deprecated; got != "use runtime" {
		t.Errorf("platform deprecated = %q, want %q", got, "use runtime")
	}

	strT := eusocia.Type{Kind: eusocia.TypeString}
	intT := eusocia.Type{Kind: eusocia.TypeInt}
	pathT := eusocia.Type{Kind: eusocia.TypePath}
	checkType := func(name string, want eusocia.Type) {
		t.Helper()
		got, ok := spec.Attributes[name]
		if !ok {
			t.Fatalf("missing attribute %q", name)
		}
		if !reflect.DeepEqual(got.Type, want) {
			t.Errorf("attribute %q type = %+v, want %+v", name, got.Type, want)
		}
	}
	checkType("argv", eusocia.Type{Kind: eusocia.TypeList, Elem: &strT})
	checkType("matrix", eusocia.Type{Kind: eusocia.TypeList, Elem: &eusocia.Type{Kind: eusocia.TypeList, Elem: &intT}})
	checkType("scores", eusocia.Type{Kind: eusocia.TypeMap, Elem: &intT})
	checkType("nickname", eusocia.Type{Kind: eusocia.TypeOption, Elem: &strT})
	checkType("outcome", eusocia.Type{Kind: eusocia.TypeResult, Elem: &strT, Error: &strT})
	checkType("output", eusocia.Type{Kind: eusocia.TypeArtifact, Elem: &pathT})
	checkType("checksum", eusocia.Type{Kind: eusocia.TypeEvidence, Elem: &eusocia.Type{Kind: eusocia.TypeNominal, Name: "sha256"}})
	checkType("token", eusocia.Type{Kind: eusocia.TypeSecret, Elem: &strT})
	checkType("config", eusocia.Type{Kind: eusocia.TypeRecord, Fields: map[string]eusocia.Type{
		"name": {Kind: eusocia.TypeString}, "retries": {Kind: eusocia.TypeInt},
	}})
	checkType("custom", eusocia.Type{Kind: eusocia.TypeNominal, Name: "py.Custom"})

	wantInputs := []eusocia.PortSpec{
		{Name: "stdin", Type: eusocia.Type{Kind: eusocia.TypeString}, Required: false},
		{Name: "artifact", Type: eusocia.Type{Kind: eusocia.TypeArtifact, Elem: &pathT}, Required: true},
	}
	if !reflect.DeepEqual(spec.Inputs, wantInputs) {
		t.Errorf("inputs = %+v, want %+v", spec.Inputs, wantInputs)
	}
	wantOutputs := []eusocia.PortSpec{
		{Name: "result", Type: eusocia.Type{Kind: eusocia.TypeString}, Required: true},
		{Name: "log", Type: eusocia.Type{Kind: eusocia.TypeString}, Required: false},
		{Name: "bundle", Type: eusocia.Type{Kind: eusocia.TypeArtifact, Elem: &pathT}, Required: true},
	}
	if !reflect.DeepEqual(spec.Outputs, wantOutputs) {
		t.Errorf("outputs = %+v, want %+v", spec.Outputs, wantOutputs)
	}
	if !reflect.DeepEqual(spec.Effects, []eusocia.Effect{"execute", "read"}) {
		t.Errorf("effects = %v, want [execute read]", spec.Effects)
	}

	// Schema() returns copies: mutating a returned schema must not
	// poison later calls.
	schema.Kinds["py.run"] = eusocia.KindSpec{}
	if again := d.Schema(); len(again.Kinds["py.run"].Attributes) == 0 {
		t.Fatal("Schema() returned aliased state")
	}
}

func TestDecodeManifestValidation(t *testing.T) {
	tests := []struct{ name, doc string }{
		{"wrong version", strings.Replace(testManifestJSON, `"eusocia.adapter/v1"`, `"eusocia.adapter/v99"`, 1)},
		{"empty name", strings.Replace(testManifestJSON, `"python-runtime"`, `""`, 1)},
		{"empty dialect", strings.Replace(testManifestJSON, `"dialect": "py"`, `"dialect": ""`, 1)},
		{"malformed json", `{"version":`},
		{"trailing data", testManifestJSON + "\n{}\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := stdio.DecodeManifest(strings.NewReader(tc.doc)); err == nil {
				t.Fatal("DecodeManifest: want error, got nil")
			}
		})
	}
}

func TestParseType(t *testing.T) {
	scalar := func(k eusocia.TypeKind) eusocia.Type { return eusocia.Type{Kind: k} }
	withElem := func(k eusocia.TypeKind, elem eusocia.Type) eusocia.Type {
		return eusocia.Type{Kind: k, Elem: &elem}
	}

	valid := []struct {
		in   string
		want eusocia.Type
	}{
		{"bool", scalar(eusocia.TypeBool)},
		{"int", scalar(eusocia.TypeInt)},
		{"decimal", scalar(eusocia.TypeDecimal)},
		{"string", scalar(eusocia.TypeString)},
		{"duration", scalar(eusocia.TypeDuration)},
		{"bytes", scalar(eusocia.TypeBytes)},
		{"money", scalar(eusocia.TypeMoney)},
		{"path", scalar(eusocia.TypePath)},
		{"command", scalar(eusocia.TypeCommand)},
		{"list<string>", withElem(eusocia.TypeList, scalar(eusocia.TypeString))},
		{"list<list<int>>", withElem(eusocia.TypeList, withElem(eusocia.TypeList, scalar(eusocia.TypeInt)))},
		{"string[]", withElem(eusocia.TypeList, scalar(eusocia.TypeString))},
		{"[]string", withElem(eusocia.TypeList, scalar(eusocia.TypeString))},
		{"map<string,int>", withElem(eusocia.TypeMap, scalar(eusocia.TypeInt))},
		{"map<int>", withElem(eusocia.TypeMap, scalar(eusocia.TypeInt))},
		{"option<string>", withElem(eusocia.TypeOption, scalar(eusocia.TypeString))},
		{"string?", withElem(eusocia.TypeOption, scalar(eusocia.TypeString))},
		{"result<string,string>", eusocia.Type{Kind: eusocia.TypeResult, Elem: &eusocia.Type{Kind: eusocia.TypeString}, Error: &eusocia.Type{Kind: eusocia.TypeString}}},
		{"result<int>", withElem(eusocia.TypeResult, scalar(eusocia.TypeInt))},
		{"artifact<path>", withElem(eusocia.TypeArtifact, scalar(eusocia.TypePath))},
		{"artifact", scalar(eusocia.TypeArtifact)},
		{"evidence<sha256>", withElem(eusocia.TypeEvidence, eusocia.Type{Kind: eusocia.TypeNominal, Name: "sha256"})},
		{"secret<string>", withElem(eusocia.TypeSecret, scalar(eusocia.TypeString))},
		{"secret", scalar(eusocia.TypeSecret)},
		{"record{name:string,retries:int}", eusocia.Type{Kind: eusocia.TypeRecord, Fields: map[string]eusocia.Type{
			"name": {Kind: eusocia.TypeString}, "retries": {Kind: eusocia.TypeInt},
		}}},
		{"record", scalar(eusocia.TypeRecord)},
		{"py.Custom", eusocia.Type{Kind: eusocia.TypeNominal, Name: "py.Custom"}},
		{"list<artifact<path>>", withElem(eusocia.TypeList, withElem(eusocia.TypeArtifact, scalar(eusocia.TypePath)))},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.in, func(t *testing.T) {
			got, err := stdio.ParseType(tc.in)
			if err != nil {
				t.Fatalf("ParseType(%q): %v", tc.in, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseType(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}

	for _, in := range []string{"", "  ", "list<>", "list<string", "artifact<>", "map<>", "record{}", "list<string,int>", "foo bar", "map<string,int,bool>"} {
		t.Run("invalid/"+in, func(t *testing.T) {
			if got, err := stdio.ParseType(in); err == nil {
				t.Fatalf("ParseType(%q) = %+v, want error", in, got)
			}
		})
	}
}

// --- lockfile ---

func TestLockfileSHA256AndLookup(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "fake-adapter")
	content := []byte("fake adapter binary\n")
	if err := os.WriteFile(binPath, content, 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	sum := sha256.Sum256(content)
	wantHash := hex.EncodeToString(sum[:])

	gotHash, err := stdio.SHA256File(binPath)
	if err != nil {
		t.Fatalf("SHA256File: %v", err)
	}
	if gotHash != wantHash {
		t.Fatalf("SHA256File = %q, want %q", gotHash, wantHash)
	}

	entry := eusocia.AdapterLockEntry{
		Name: "python-runtime", Dialect: "py", Command: binPath,
		Args: []string{"--serve"}, SHA256: strings.ToUpper(wantHash), // upper-case pin normalises
	}
	if err := stdio.VerifyEntrySHA256(entry); err != nil {
		t.Fatalf("VerifyEntrySHA256(pass): %v", err)
	}

	mismatch := entry
	mismatch.SHA256 = strings.Repeat("0", 64)
	err = stdio.VerifyEntrySHA256(mismatch)
	if !errors.Is(err, stdio.ErrSHA256Mismatch) {
		t.Fatalf("VerifyEntrySHA256(mismatch) err = %v, want ErrSHA256Mismatch", err)
	}
	if !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("mismatch error lacks context: %v", err)
	}

	missing := entry
	missing.Command = filepath.Join(dir, "does-not-exist")
	missing.SHA256 = wantHash
	if err := stdio.VerifyEntrySHA256(missing); err == nil {
		t.Fatal("VerifyEntrySHA256(missing file): want error, got nil")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VerifyEntrySHA256(missing) err = %v, want wrapped ErrNotExist", err)
	}

	empty := entry
	empty.SHA256 = ""
	if err := stdio.VerifyEntrySHA256(empty); !errors.Is(err, stdio.ErrEmptySHA256) {
		t.Fatalf("VerifyEntrySHA256(empty) err = %v, want ErrEmptySHA256", err)
	}

	// Persist + reload + lookup.
	entry.SHA256 = wantHash
	lf := eusocia.AdapterLockfile{Version: eusocia.AdapterVersion, Adapters: []eusocia.AdapterLockEntry{entry}}
	data, err := json.Marshal(lf)
	if err != nil {
		t.Fatalf("marshal lockfile: %v", err)
	}
	lfPath := filepath.Join(dir, "eusocia.adapters.lock")
	if err := os.WriteFile(lfPath, data, 0o644); err != nil {
		t.Fatalf("write lockfile: %v", err)
	}
	loaded, err := stdio.LoadLockfile(lfPath)
	if err != nil {
		t.Fatalf("LoadLockfile: %v", err)
	}
	found, ok := stdio.LookupByDialect(loaded, "py")
	if !ok {
		t.Fatal("LookupByDialect(py): not found")
	}
	if !reflect.DeepEqual(found, entry) {
		t.Fatalf("LookupByDialect(py) = %+v, want %+v", found, entry)
	}
	if _, ok := stdio.LookupByDialect(loaded, "go"); ok {
		t.Fatal("LookupByDialect(go): want not found")
	}
	if _, err := stdio.LoadLockfile(filepath.Join(dir, "missing.lock")); err == nil {
		t.Fatal("LoadLockfile(missing): want error, got nil")
	}
	if err := stdio.VerifyEntrySHA256(found); err != nil {
		t.Fatalf("VerifyEntrySHA256(loaded entry): %v", err)
	}
}

// --- runner (live subprocess) ---

func helperEntry(t *testing.T) eusocia.AdapterLockEntry {
	t.Helper()
	bin := os.Args[0]
	hash, err := stdio.SHA256File(bin)
	if err != nil {
		t.Fatalf("hash test binary %q: %v", bin, err)
	}
	return eusocia.AdapterLockEntry{
		Name:    "test-adapter",
		Dialect: "py",
		Command: bin,
		Args:    []string{"-test.run=^TestHelperProcess$"},
		SHA256:  hash, // real SHA-256 of the temp test binary: strict verification passes for real
	}
}

func helperRunner(entry eusocia.AdapterLockEntry, mode string, events *[]eusocia.AdapterEvent) *stdio.Runner {
	return stdio.NewRunner(entry,
		stdio.WithEnv(helperEnv+"=1", helperModeEnv+"="+mode),
		stdio.WithOnEvent(func(ev eusocia.AdapterEvent) {
			*events = append(*events, ev)
		}),
	)
}

func baseRequest() eusocia.AdapterInvokeRequest {
	return eusocia.AdapterInvokeRequest{
		NodeID: "node-1",
		Kind:   "py.run",
		Config: map[string]eusocia.Value{
			"code": {Kind: eusocia.ValueString, String: "print(1)"},
		},
	}
}

func checkDiagnostic(t *testing.T, diag eusocia.StepDiagnostic, wantStatus string) {
	t.Helper()
	if diag.NodeID != "node-1" {
		t.Errorf("diagnostic NodeID = %q, want node-1", diag.NodeID)
	}
	if diag.Kind != "py.run" {
		t.Errorf("diagnostic Kind = %q, want py.run", diag.Kind)
	}
	if diag.Attempt != 1 {
		t.Errorf("diagnostic Attempt = %d, want 1", diag.Attempt)
	}
	if diag.Status != wantStatus {
		t.Errorf("diagnostic Status = %q, want %q", diag.Status, wantStatus)
	}
	if diag.Adapter != "test-adapter" {
		t.Errorf("diagnostic Adapter = %q, want test-adapter", diag.Adapter)
	}
	start, err := time.Parse(time.RFC3339Nano, diag.StartedAt)
	if err != nil {
		t.Fatalf("diagnostic StartedAt %q unparseable: %v", diag.StartedAt, err)
	}
	finish, err := time.Parse(time.RFC3339Nano, diag.FinishedAt)
	if err != nil {
		t.Fatalf("diagnostic FinishedAt %q unparseable: %v", diag.FinishedAt, err)
	}
	if finish.Before(start) && start.Sub(finish) > time.Second {
		t.Errorf("diagnostic FinishedAt %v before StartedAt %v (beyond clock-skew tolerance)", finish, start)
	}
	// DurationMS is computed from Go's monotonic clock while the
	// timestamps are wall clock, so a system clock step can make the
	// two disagree by seconds; only flag gross inconsistency.
	if diff := diag.DurationMS - finish.Sub(start).Milliseconds(); diff > 5000 || diff < -5000 {
		t.Errorf("diagnostic DurationMS = %d inconsistent with timestamps (diff %dms)", diag.DurationMS, diff)
	}
	if diag.DurationMS < 0 {
		t.Errorf("diagnostic DurationMS = %d, want >= 0", diag.DurationMS)
	}
}

func TestRunnerOK(t *testing.T) {
	var events []eusocia.AdapterEvent
	runner := helperRunner(helperEntry(t), "ok", &events)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, diag, err := runner.Run(ctx, baseRequest())
	if err != nil {
		t.Fatalf("Run(ok): %v", err)
	}
	if res.Status != eusocia.AdapterStatusOK {
		t.Fatalf("result status = %q, want ok (result %+v)", res.Status, res)
	}
	if got := res.Outputs["result"]; got.Kind != eusocia.ValueString || got.String != "done" {
		t.Fatalf("output result = %+v, want string done", got)
	}
	if got := res.Outputs["count"]; got.Kind != eusocia.ValueInt || got.Int != 3 {
		t.Fatalf("output count = %+v, want int 3", got)
	}
	if len(events) != 1 || events[0].Message != "starting work" || events[0].Progress != 0.5 {
		t.Fatalf("events = %+v, want one starting-work event at 0.5", events)
	}
	if got := runner.RuntimeVersion(); got != "test-runtime/1" {
		t.Fatalf("RuntimeVersion = %q, want test-runtime/1", got)
	}
	checkDiagnostic(t, diag, eusocia.AdapterStatusOK)
	if diag.CostMicrosUSD != 12345 {
		t.Errorf("diagnostic CostMicrosUSD = %d, want 12345", diag.CostMicrosUSD)
	}
	if !reflect.DeepEqual(diag.EvidenceDigests, []string{"sha256:feed"}) {
		t.Errorf("diagnostic EvidenceDigests = %v, want [sha256:feed]", diag.EvidenceDigests)
	}
}

func TestRunnerDomainFailed(t *testing.T) {
	var events []eusocia.AdapterEvent
	runner := helperRunner(helperEntry(t), "domain_failed", &events)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, diag, err := runner.Run(ctx, baseRequest())
	if err != nil {
		t.Fatalf("Run(domain_failed): want nil error, got %v", err)
	}
	if res.Status != eusocia.AdapterStatusDomainFailed {
		t.Fatalf("result status = %q, want domain_failed", res.Status)
	}
	if res.Error != "assertion failed" {
		t.Fatalf("result Error = %q, want assertion failed", res.Error)
	}
	if len(events) != 1 {
		t.Fatalf("events = %+v, want 1 streamed event", events)
	}
	checkDiagnostic(t, diag, eusocia.AdapterStatusDomainFailed)
	if diag.CostMicrosUSD != 1000 {
		t.Errorf("diagnostic CostMicrosUSD = %d, want 1000", diag.CostMicrosUSD)
	}
}

func TestRunnerInfraError(t *testing.T) {
	var events []eusocia.AdapterEvent
	runner := helperRunner(helperEntry(t), "infra_error", &events)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, diag, err := runner.Run(ctx, baseRequest())
	if err == nil {
		t.Fatal("Run(infra_error): want non-nil error, got nil")
	}
	if !strings.Contains(err.Error(), "backend unavailable") {
		t.Fatalf("Run(infra_error) err = %v, want backend unavailable", err)
	}
	if res.Status != eusocia.AdapterStatusInfraError {
		t.Fatalf("result status = %q, want infra_error", res.Status)
	}
	checkDiagnostic(t, diag, eusocia.AdapterStatusInfraError)
}

func TestRunnerPrepareFailure(t *testing.T) {
	var events []eusocia.AdapterEvent
	runner := helperRunner(helperEntry(t), "prepare_fail", &events)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, diag, err := runner.Run(ctx, baseRequest())
	if err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("Run(prepare_fail) err = %v, want not-ready prepare error", err)
	}
	if res.Status != eusocia.AdapterStatusInfraError {
		t.Fatalf("result status = %q, want infra_error", res.Status)
	}
	checkDiagnostic(t, diag, eusocia.AdapterStatusInfraError)
}

func TestRunnerMalformedNDJSON(t *testing.T) {
	var events []eusocia.AdapterEvent
	runner := helperRunner(helperEntry(t), "malformed", &events)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, diag, err := runner.Run(ctx, baseRequest())
	if err == nil || !strings.Contains(err.Error(), "malformed NDJSON") {
		t.Fatalf("Run(malformed) err = %v, want malformed NDJSON error", err)
	}
	if res.Status != eusocia.AdapterStatusInfraError {
		t.Fatalf("result status = %q, want infra_error", res.Status)
	}
	checkDiagnostic(t, diag, eusocia.AdapterStatusInfraError)
}

func TestRunnerEOFBeforeResult(t *testing.T) {
	var events []eusocia.AdapterEvent
	runner := helperRunner(helperEntry(t), "eof", &events)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, diag, err := runner.Run(ctx, baseRequest())
	if err == nil {
		t.Fatal("Run(eof): want non-nil error, got nil")
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("Run(eof) err = %v, want wrapped io.EOF", err)
	}
	if res.Status != eusocia.AdapterStatusInfraError {
		t.Fatalf("result status = %q, want infra_error", res.Status)
	}
	checkDiagnostic(t, diag, eusocia.AdapterStatusInfraError)
}

func TestRunnerContextDeadline(t *testing.T) {
	var events []eusocia.AdapterEvent
	runner := helperRunner(helperEntry(t), "block", &events)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, diag, err := runner.Run(ctx, baseRequest())
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run(block, deadline) err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("Run(block, deadline) took %v, want prompt cancellation", elapsed)
	}
	if res.Status != eusocia.AdapterStatusInfraError {
		t.Fatalf("result status = %q, want infra_error", res.Status)
	}
	checkDiagnostic(t, diag, eusocia.AdapterStatusInfraError)
}

func TestRunnerSHAVerification(t *testing.T) {
	t.Run("mismatch rejected before spawn", func(t *testing.T) {
		entry := helperEntry(t)
		entry.SHA256 = strings.Repeat("0", 64)
		var events []eusocia.AdapterEvent
		runner := helperRunner(entry, "ok", &events)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, diag, err := runner.Run(ctx, baseRequest())
		if !errors.Is(err, stdio.ErrSHA256Mismatch) {
			t.Fatalf("Run(mismatch) err = %v, want ErrSHA256Mismatch", err)
		}
		if res.Status != eusocia.AdapterStatusInfraError {
			t.Fatalf("result status = %q, want infra_error", res.Status)
		}
		if len(events) != 0 {
			t.Fatalf("events = %+v, want none (process never spawned)", events)
		}
		checkDiagnostic(t, diag, eusocia.AdapterStatusInfraError)
	})

	t.Run("empty sha256 rejected in strict mode", func(t *testing.T) {
		entry := helperEntry(t)
		entry.SHA256 = ""
		var events []eusocia.AdapterEvent
		runner := helperRunner(entry, "ok", &events)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, diag, err := runner.Run(ctx, baseRequest())
		if !errors.Is(err, stdio.ErrEmptySHA256) {
			t.Fatalf("Run(empty sha) err = %v, want ErrEmptySHA256", err)
		}
		checkDiagnostic(t, diag, eusocia.AdapterStatusInfraError)
	})

	t.Run("missing binary rejected", func(t *testing.T) {
		entry := helperEntry(t)
		entry.Command = filepath.Join(t.TempDir(), "no-such-adapter")
		entry.SHA256 = strings.Repeat("a", 64)
		var events []eusocia.AdapterEvent
		runner := helperRunner(entry, "ok", &events)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, diag, err := runner.Run(ctx, baseRequest())
		if err == nil {
			t.Fatal("Run(missing binary): want error, got nil")
		}
		checkDiagnostic(t, diag, eusocia.AdapterStatusInfraError)
	})

	t.Run("explicit bypass allows empty sha256", func(t *testing.T) {
		entry := helperEntry(t)
		entry.SHA256 = ""
		var events []eusocia.AdapterEvent
		runner := stdio.NewRunner(entry,
			stdio.WithEnv(helperEnv+"=1", helperModeEnv+"=ok"),
			stdio.WithOnEvent(func(ev eusocia.AdapterEvent) { events = append(events, ev) }),
			stdio.WithAllowUnverified(),
		)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, diag, err := runner.Run(ctx, baseRequest())
		if err != nil {
			t.Fatalf("Run(bypass): %v", err)
		}
		if res.Status != eusocia.AdapterStatusOK {
			t.Fatalf("result status = %q, want ok", res.Status)
		}
		checkDiagnostic(t, diag, eusocia.AdapterStatusOK)
	})
}

// --- SDK in-process ---

func TestServeStdioInProcess(t *testing.T) {
	handler := stdio.HandlerFuncs{
		PrepareFunc: func(ctx context.Context, req eusocia.AdapterPrepareRequest) (eusocia.AdapterPrepareResponse, error) {
			if req.Version != eusocia.AdapterVersion {
				t.Errorf("prepare version = %q, want %q", req.Version, eusocia.AdapterVersion)
			}
			return eusocia.AdapterPrepareResponse{Ready: true, RuntimeVersion: "inprocess/1"}, nil
		},
		InvokeFunc: func(ctx context.Context, req eusocia.AdapterInvokeRequest, emit func(eusocia.AdapterEvent)) (eusocia.AdapterResult, error) {
			if req.NodeID != "node-9" || req.Kind != "py.run" {
				t.Errorf("invoke req = %+v", req)
			}
			emit(eusocia.AdapterEvent{Type: "log", Level: "info", Message: "first"})
			emit(eusocia.AdapterEvent{Type: "progress", Level: "info", Message: "halfway", Progress: 0.5})
			return eusocia.AdapterResult{
				Status:  eusocia.AdapterStatusOK,
				Outputs: map[string]eusocia.Value{"result": {Kind: eusocia.ValueString, String: "sdk-ok"}},
			}, nil
		},
	}

	prepareLine, _ := json.Marshal(eusocia.MessageEnvelope{
		Type:    eusocia.AdapterMessagePrepare,
		Prepare: &eusocia.AdapterPrepareRequest{Version: eusocia.AdapterVersion},
	})
	invokeLine, _ := json.Marshal(eusocia.MessageEnvelope{
		Type:   eusocia.AdapterMessageInvoke,
		Invoke: &eusocia.AdapterInvokeRequest{NodeID: "node-9", Kind: "py.run"},
	})
	input := string(prepareLine) + "\n" + string(invokeLine) + "\n"

	var out bytes.Buffer
	if err := stdio.ServeStdio(context.Background(), strings.NewReader(input), &out, handler); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("ServeStdio output lines = %d, want 4 (prepare,event,event,result):\n%s", len(lines), out.String())
	}
	var envs []eusocia.MessageEnvelope
	for _, line := range lines {
		var env eusocia.MessageEnvelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatalf("decode output line %q: %v", line, err)
		}
		envs = append(envs, env)
	}
	if envs[0].Type != eusocia.AdapterMessagePrepare {
		t.Fatalf("first message type = %q, want prepare", envs[0].Type)
	}
	var prep eusocia.AdapterPrepareResponse
	if err := json.Unmarshal(envs[0].Payload, &prep); err != nil {
		t.Fatalf("decode prepare payload: %v", err)
	}
	if !prep.Ready || prep.RuntimeVersion != "inprocess/1" {
		t.Fatalf("prepare response = %+v", prep)
	}
	if envs[1].Type != eusocia.AdapterMessageEvent || envs[1].Event == nil || envs[1].Event.Message != "first" {
		t.Fatalf("second message = %+v", envs[1])
	}
	if envs[2].Type != eusocia.AdapterMessageEvent || envs[2].Event == nil || envs[2].Event.Progress != 0.5 {
		t.Fatalf("third message = %+v", envs[2])
	}
	if envs[3].Type != eusocia.AdapterMessageResult || envs[3].Result == nil || envs[3].Result.Status != eusocia.AdapterStatusOK {
		t.Fatalf("fourth message = %+v", envs[3])
	}
	if got := envs[3].Result.Outputs["result"]; got.String != "sdk-ok" {
		t.Fatalf("result output = %+v, want sdk-ok", got)
	}

	// Unsupported ABI version is rejected before the handler runs.
	badLine, _ := json.Marshal(eusocia.MessageEnvelope{
		Type:    eusocia.AdapterMessagePrepare,
		Prepare: &eusocia.AdapterPrepareRequest{Version: "eusocia.adapter/v99"},
	})
	var out2 bytes.Buffer
	if err := stdio.ServeStdio(context.Background(), strings.NewReader(string(badLine)+"\n"), &out2, handler); err != nil {
		t.Fatalf("ServeStdio(bad version): %v", err)
	}
	var badEnv eusocia.MessageEnvelope
	if err := json.Unmarshal(bytes.TrimSpace(out2.Bytes()), &badEnv); err != nil {
		t.Fatalf("decode bad-version response: %v", err)
	}
	var badResp eusocia.AdapterPrepareResponse
	if err := json.Unmarshal(badEnv.Payload, &badResp); err != nil {
		t.Fatalf("decode bad-version payload: %v", err)
	}
	if badResp.Ready || !strings.Contains(badResp.Error, "unsupported adapter version") {
		t.Fatalf("bad-version prepare response = %+v", badResp)
	}

	if err := stdio.ServeStdio(context.Background(), strings.NewReader(""), &bytes.Buffer{}, nil); err == nil {
		t.Fatal("ServeStdio(nil handler): want error, got nil")
	}
}

func TestManifestValidationAndUnknownFieldRejection(t *testing.T) {
	if _, err := stdio.DecodeManifest(strings.NewReader(`{"version":"eusocia.adapter/v1","name":"a","unknown":1}`)); err == nil {
		t.Fatal("expected unknown manifest field to be rejected")
	}
	if _, err := stdio.DecodeLockfile(strings.NewReader(`{"version":"eusocia.lock/v1","extra":1}`)); err == nil {
		t.Fatal("expected unknown lockfile field to be rejected")
	}
	dup := eusocia.AdapterManifest{
		Version:        eusocia.AdapterVersion,
		Name:           "dup",
		Dialect:        "custom",
		DialectVersion: "v1",
		Kinds: []eusocia.AdapterKindManifest{
			{Name: "task"},
			{Name: "task"},
		},
	}
	if err := stdio.ValidateManifest(dup); err == nil {
		t.Fatal("expected duplicate kind in manifest to fail validation")
	}
}
