package githubactions

import (
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func TestAdapterRunCommand(t *testing.T) {
	t.Run("framework verify node uses eusocia run", func(t *testing.T) {
		n := &eusocia.Node{ID: "verify"}
		n.Kind.Dialect = "fw"
		n.Kind.Name = "verify"

		got, ok := adapterRunCommand(n)
		if !ok {
			t.Fatal("adapterRunCommand returned false for fw.verify")
		}
		want := "eusocia run --no-cache --target-node verify"
		if got != want {
			t.Fatalf("adapterRunCommand() = %q, want %q", got, want)
		}
		if strings.HasPrefix(got, "echo ") {
			t.Fatalf("framework node unexpectedly lowers to echo: %q", got)
		}
	})

	t.Run("source filename with spaces is shell quoted", func(t *testing.T) {
		n := &eusocia.Node{ID: "verify"}
		n.Kind.Dialect = "fw"
		n.Kind.Name = "verify"
		n.Origin.File = "src/my workflow.eusocia"

		got, ok := adapterRunCommand(n)
		if !ok {
			t.Fatal("adapterRunCommand returned false for framework node")
		}
		want := "eusocia run --no-cache --target-node verify 'src/my workflow.eusocia'"
		if got != want {
			t.Fatalf("adapterRunCommand() = %q, want %q", got, want)
		}
	})

	t.Run("core node is not adapted", func(t *testing.T) {
		n := &eusocia.Node{ID: "build"}
		n.Kind.Dialect = "core"
		n.Kind.Name = "exec"

		if got, ok := adapterRunCommand(n); ok {
			t.Fatalf("adapterRunCommand() = (%q, true), want no adapter command for core node", got)
		}
	})
}
