package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/internal/ast"
	"github.com/odvcencio/eusocia/internal/parser"
	"github.com/odvcencio/gotreesitter"
)

// The native parser is built independently. Run scripts/build-kuda.sh before
// setting EUSOCIA_KUDA_BIN so this compares the current sources in both CLIs.
func TestNativeKudaParse(t *testing.T) {
	bin := os.Getenv("EUSOCIA_KUDA_BIN")
	if bin == "" {
		t.Skip("set EUSOCIA_KUDA_BIN to the built native parser")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	runNative := func(args ...string) (string, string, int) {
		t.Helper()
		var out, errOut bytes.Buffer
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatal(err)
			}
		}
		return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
	}
	var files []string
	for _, sub := range []string{"examples", "maintenance", "testdata"} {
		err := filepath.WalkDir(filepath.Join("..", "..", sub), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() && filepath.Ext(path) == ".eus" {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) == 0 {
		t.Fatal("no Eusocia fixtures")
	}
	t.Logf("comparing %d repository recipes in all three output formats", len(files))
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name+".eus")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	files = append(files,
		write("empty", ""),
		write("comment", "# <<SKIP\n// <<-NOT_A_HEREDOC\n"),
		write("a & b", "exec \"λ\" { argv = [\"echo\", \"<<NO\"] }\n"),
		write("doc", "stage \"d\" {\r\n prompt = <<-DOC // body\r\n 'text' 🚲\r\n\tDOC\r\n}\r\n"),
		write("doc2", "stage \"d\" {\n prompt = <<T\nhello\nT\n}\n"),
	)
	var quantities int
	for _, path := range files {
		wantUnits := recipeQuantities(t, path)
		got, unitErr, unitExit := runNative("parse", "--format=units", path)
		var units []nativeQuantity
		if unitExit != 0 || unitErr != "" || json.Unmarshal([]byte(got), &units) != nil || units == nil || !slices.Equal(units, wantUnits) {
			t.Errorf("%s units exit %d, stderr %.160s, got %.280s, want %v", path, unitExit, unitErr, got, wantUnits)
		}
		quantities += len(units)
		for _, form := range []string{"sexpr", "json"} {
			args := []string{"parse", "--format=" + form, path}
			want, refErr, status := runCmd(t, args...)
			out, stderr, code := runNative(args...)
			if status != 0 || code != 0 || stderr != "" || out != want {
				t.Errorf("parse %s %s: reference status %d stderr %.120s stdout %.130s, native status %d stderr %.120s stdout %.130s", form, path, status, refErr, want, code, stderr, out)
			}
		}
	}
	t.Logf("compared %d quantities against compiler decoders", quantities)
	src := "# 1Gi and $3.25\r\nlet v = [\"μ 1ms\", 1m30s, 1.5μs, 1µs, 4Mi, 12MB, $9223372036854.775807]\n" +
		"stage \"z\" {\n prompt = <<-RAW\n\t99h $0.30\n\tRAW\n retry 3 backoff 0.000000000999999999999s\n}\n"
	path := write("units", src)
	got, unitErr, unitExit := runNative("parse", "--format", "units", path)
	var exact []nativeQuantity
	want := []int64{90000000000, 1500, 1000, 4194304, 12000000, 9223372036854775807, 0}
	if unitExit != 0 || unitErr != "" || json.Unmarshal([]byte(got), &exact) != nil || !slices.Equal(exact, recipeQuantities(t, path)) || len(exact) != len(want) {
		t.Fatalf("exact units exit %d stderr %s, got %s", unitExit, unitErr, got)
	}
	for i, q := range exact {
		if q.Value != want[i] {
			t.Errorf("unit %d: %d, want %d", i, q.Value, want[i])
		}
	}
	for _, badUnit := range []string{"$0.0000001", "$9223372036854.775808", "9223372036854775808ns", "999999999999999Ti", "5mx"} {
		bad := write("bad-unit", "let first = 1s\nlet cost = "+badUnit+"\n")
		out, stderr, status := runNative("parse", "--format=units", bad)
		if status != 1 || out != "" || !strings.Contains(stderr, "EUS1003") || !strings.Contains(stderr, "byte 26 ") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", badUnit, status, out, stderr)
		}
	}
	for _, bad := range []struct{ name, src, code string }{
		{"syntax", "exec \"bad\" { argv = [\n", "EUS1001"},
		{"bad_token", "@", "EUS1001"},
		{"suffix", "let x = 1 $", "EUS1001"},
		{"unterminated_string", "exec \"unfinished", "EUS1001"},
		{"embedded_nul", "exec \"ok\" {}\x00garbage", "EUS1001"},
		{"unclosed", "stage \"bad\" { prompt = <<-END\n body\n", "EUS1004"},
	} {
		path := write(bad.name, bad.src)
		out, stderr, code := runNative("parse", path)
		if code != 1 || out != "" || !strings.Contains(stderr, bad.code) {
			t.Errorf("%s: status %d stdout %q stderr %q", path, code, out, stderr)
		}
		out, stderr, code = runNative("parse", "--format", "json", path)
		var report parseJSONOutput
		if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &report) != nil || report.File != path || len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != bad.code || report.SExpr != "" {
			t.Errorf("malformed JSON response for %s: status %d stdout %q stderr %q", path, code, out, stderr)
		}
	}
	for _, args := range [][]string{{"run", files[0]}, {"parse"}, {"parse", "--format", "unknown", files[0]}, {"parse", files[0], files[1]}} {
		if out, _, code := runNative(args...); code != 2 || out != "" {
			t.Errorf("%v: status %d stdout %q", args, code, out)
		}
	}
	for _, file := range []string{filepath.Join(dir, "absent.eus"), write("oversize", strings.Repeat(" ", (8<<20)+1))} {
		if out, _, code := runNative("parse", file); code != 1 || out != "" {
			t.Errorf("%s: status %d stdout %q", file, code, out)
		}
	}
}

// Compare native source ranges against the separate Go parser. The exact
// literal decoders are also used by the compiler when it builds the AST.
type nativeQuantity struct {
	Start, End uint32
	Unit       string
	Value      int64
}

func recipeQuantities(t *testing.T, path string) []nativeQuantity {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := parser.Parse(path, src)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	out := []nativeQuantity{}
	var walk func(*gotreesitter.Node)
	walk = func(node *gotreesitter.Node) {
		if node.ChildCount() != 0 {
			for i := 0; i < node.ChildCount(); i++ {
				walk(node.Child(i))
			}
			return
		}
		q := nativeQuantity{Start: node.StartByte(), End: node.EndByte()}
		raw := node.Text(src)
		switch node.Type(r.Language) {
		case "duration":
			v, e := ast.DecodeDuration(raw)
			q.Value, q.Unit, err = int64(v), "ns", e
		case "byte_size":
			q.Unit = "bytes"
			q.Value, err = ast.DecodeByteSize(raw)
		case "money":
			q.Unit = "micro_usd"
			q.Value, err = ast.DecodeMoneyUSD(raw)
		default:
			return
		}
		if err != nil {
			t.Fatalf("%s %q: %v", path, raw, err)
		}
		out = append(out, q)
	}
	walk(r.Tree.RootNode())
	return out
}
