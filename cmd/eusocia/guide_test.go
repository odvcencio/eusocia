package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia"
)

func TestGuideExamplesCheck(t *testing.T) {
	for _, tc := range []struct{ topic, start string }{{"recovery", "pipeline \"publish\""}, {"adapters", "use py\n"}} {
		out, errout, code := runCmd(t, "guide", tc.topic)
		start := strings.Index(out, tc.start)
		if start < 0 || code != exitOK || !strings.Contains(out, eusocia.Version) {
			t.Fatalf("%q %q %d", out, errout, code)
		}
		file := filepath.Join(t.TempDir(), "guide.eus")
		if err := os.WriteFile(file, []byte(out[start:]), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"check"}
		if tc.topic == "adapters" {
			args = append(args, "--adapter-schema", "../../examples/adapters/python-eval/adapter.schema.json")
		}
		if _, errout, code := runCmd(t, append(args, file)...); code != exitOK {
			t.Fatalf("check %s: %s", tc.topic, errout)
		}
	}
	for _, args := range [][]string{{"guide", "../recovery"}, {"guide", "recovery", "adapters"}} {
		if _, _, code := runCmd(t, args...); code != exitUsage {
			t.Fatal(args)
		}
	}
}
