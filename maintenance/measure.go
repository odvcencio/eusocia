package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Measure eligible helpers without a hand-written benchmark. Hash all
// results, including non-ASCII and malformed byte strings. Keep the inputs
// outside the worker brief to avoid optimizing just the examples.
type measurement struct {
	Digest      string
	Allocations int
}

func (g goal) measurable() bool {
	if !(strings.HasPrefix(g.File, "internal/") || strings.HasPrefix(g.File, "target/local/") || strings.HasPrefix(g.File, "execution/")) {
		return false
	}
	return !g.HasError && (len(g.Args) == 1 || len(g.Args) == 2) && g.Args[0] == "string" && (len(g.Args) == 1 || g.Args[1] == "string")
}

const benchSource = `package %s
import ("testing";"fmt";"crypto/sha256";"strings")

func TestEusociaCostSample(t *testing.T) {
 cases:=[]string{"","a","build","a b/c","default.namespace","A\tB","run\nend","🐝","café","\xff","\\\"","🚀🐝",strings.Repeat("a",65)}
 hash:=sha256.New()
 var sink %s
 allocations:=0
 for i,a:=range cases{
  for j:=0;j<%d;j++{
   b:=cases[(i+j)%%len(cases)]
   _=b
   allocations+=int(testing.AllocsPerRun(20, func(){sink=%s(%s)}))
   fmt.Fprintf(hash,"%%#v\n",sink)
  }
 }
 fmt.Printf("EUSOCIA_SAMPLE %%x %%d\n",hash.Sum(nil),allocations)
}
`

func (g goal) sample(dir, replacement string) (measurement, error) {
	var result measurement
	args, repeat := "a", 1
	if len(g.Args) == 2 {
		args, repeat = "a,b", 13
	}
	temp, err := os.MkdirTemp(dir, "sample-")
	if err != nil {
		return result, err
	}
	abs, err := filepath.Abs(temp)
	if err != nil {
		return result, err
	}
	file, err := filepath.Abs(g.File)
	if err != nil {
		return result, err
	}
	destination := filepath.Join(filepath.Dir(file), "zz_eusocia_cost_sample_test.go")
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		return result, fmt.Errorf("sample destination unavailable")
	}
	test := filepath.Join(abs, "sample_test.go")
	if err = os.WriteFile(test, []byte(fmt.Sprintf(benchSource, g.Package, g.Result, repeat, g.Name, args)), 0600); err != nil {
		return result, err
	}
	changes := map[string]string{destination: test}
	if replacement != "" {
		changes[file] = replacement
	}
	manifest := filepath.Join(abs, "overlay.json")
	if err = save(manifest, map[string]any{"Replace": changes}); err != nil {
		return result, err
	}
	cmd := exec.Command("go", "test", "-run=^TestEusociaCostSample$", "-count=1", "-v", "-timeout=10s", "-overlay="+manifest, "./"+filepath.Dir(g.File))
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	b, err := cmd.CombinedOutput()
	if e := os.WriteFile(filepath.Join(abs, "result.log"), b, 0600); e != nil {
		return result, e
	}
	if err != nil {
		return result, err
	}
	for _, line := range bytes.Split(b, []byte("\n")) {
		if n, _ := fmt.Sscanf(string(line), "EUSOCIA_SAMPLE %s %d", &result.Digest, &result.Allocations); n == 2 && len(result.Digest) == 64 {
			return result, nil
		}
	}
	return result, fmt.Errorf("missing allocation measurement")
}

func (m measurement) gain(after measurement) (int, string) {
	if after.Digest != m.Digest {
		return 0, "sample outputs changed"
	}
	if after.Allocations >= m.Allocations {
		return 0, "allocation count did not decrease"
	}
	return m.Allocations - after.Allocations, ""
}
