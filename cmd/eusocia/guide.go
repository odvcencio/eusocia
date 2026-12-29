package main

import (
	"fmt"
	"io"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/examples"
)

const adapterExample = `use py

pipeline "math" {
  py.eval "calc" {
    expr = "(2 + 3) * 7"
  }
}
`

func cmdGuide(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		return usageError(stderr, "guide", fmt.Errorf("expected one topic"))
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(stdout, "eusocia guide [recovery|adapters]   Read a bundled guide offline")
		return exitOK
	}
	var body string
	switch args[0] {
	case "recovery":
		example, err := examples.Workflows.ReadFile("approval.eus")
		if err != nil {
			return failError(stderr, "guide", err)
		}
		body = `Find your run and check what stopped it. Replace RUN with its ID.

  eusocia runs
  eusocia status RUN
  eusocia recover

Review any interrupted step before resuming. It may already have written
to an external system. Restore the original secrets and adapter pins.

For an approval wait, review the request first. Record the decision with
eusocia approve --decision approve RUN or eusocia approve --decision reject RUN.
Resume the run with eusocia resume RUN. A later interruption can require
another decision. Watch from a second terminal with eusocia status --follow RUN.

Here is a workflow that asks for approval after its tests finish.

` + string(example)
	case "adapters":
		body = `Save the example below as math.eus. From the Eusocia source directory,
check the workflow against the Python adapter's static manifest.

  eusocia check --adapter-schema examples/adapters/python-eval/adapter.schema.json math.eus

Checking never runs the adapter. Review the executable and pin its SHA-256
digest and command in eusocia.adapters.lock before running a trusted workflow.

  eusocia adapters verify eusocia.adapters.lock
  eusocia run --lockfile eusocia.adapters.lock --adapter-schema examples/adapters/python-eval/adapter.schema.json math.eus

` + adapterExample
	default:
		return usageError(stderr, "guide", fmt.Errorf("unknown topic %q (see eusocia guide)", args[0]))
	}
	if _, err := fmt.Fprintf(stdout, "eusocia v%s · %s\n\n%s", eusocia.Version, args[0], body); err != nil {
		return failError(stderr, "guide", err)
	}
	return exitOK
}
