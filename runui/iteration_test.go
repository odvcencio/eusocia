package runui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/journal"
)

func controlFor(t *testing.T, name, src string) (*ControlCenter, string) {
	t.Helper()
	dir := t.TempDir()
	for file, data := range map[string]string{name: src, "in.csv": "id\na\nb\n"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cc, err := NewControlCenter(t.Context(), ControlOptions{Dir: dir, HistoryBackend: "json"})
	if err != nil {
		t.Fatal(err)
	}
	return cc, dir
}

func (c *ControlCenter) findRun(t *testing.T, id string) (Environment, Run) {
	t.Helper()
	envs, err := c.Environments()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range envs {
		if r, ok := e.Find(id); ok {
			return e, r
		}
	}
	t.Fatalf("run %s not listed", id)
	return Environment{}, Run{}
}

func act(t *testing.T, c *ControlCenter, action, id string) {
	t.Helper()
	e, r := c.findRun(t, id)
	if err := c.Dispatch(Command{Action: action, Environment: e.ID, Plan: e.Plan, RunID: id, Revision: r.Revision, Node: r.Node}); err != nil {
		t.Fatalf("%s at %q: %v", action, r.Node, err)
	}
}

func TestConsoleShowsWhichItemAnApprovalIsFor(t *testing.T) {
	cc, dir := controlFor(t, "each.eus", `param source: string = "in.csv"
pipeline "each" {
  for_each row in manifest(source) {
    approve "ok" { message = "ship?" }
    exec "ship" { after ok argv = ["sh", "-c", "echo $0 >> shipped", row.id] }
  }
}`)
	l, err := cc.Launch(DispatchRequest{Mode: "workspace", Environment: "each.eus"})
	if err != nil {
		t.Fatal(err)
	}
	waitControlRun(t, cc, l.RunID, "waiting")
	var asked []string
	for range 2 {
		_, r := cc.findRun(t, l.RunID)
		asked = append(asked, r.Node)
		act(t, cc, "approve", l.RunID)
		act(t, cc, "resume", l.RunID)
		waitControlRun(t, cc, l.RunID, "")
	}
	slices.Sort(asked)
	if len(asked) != 2 || !strings.HasSuffix(asked[0], "[0]") || !strings.HasSuffix(asked[1], "[1]") {
		t.Fatalf("console asked about %q, want both items named", asked)
	}
	_, r := cc.findRun(t, l.RunID)
	data, _ := os.ReadFile(filepath.Join(dir, "shipped"))
	if r.Status != "ok" || len(strings.Fields(string(data))) != 2 {
		t.Fatalf("status %s, shipped %q", r.Status, data)
	}
	for name := range r.Steps {
		if name == "dynamic-step" {
			t.Fatalf("steps lost their names: %v", r.Steps)
		}
	}
}

// Another process can hold a run that is already waiting in one branch.
func TestConsoleDoesNotOfferToResumeARunThatIsExecuting(t *testing.T) {
	cc, dir := controlFor(t, "gate.eus", `pipeline "gate" {
  pause "hold" { message = "check" }
}`)
	rl, err := cc.store.StartRun(journal.RunMeta{RunID: "run-elsewhere", PipelineID: "gate", SourcePath: filepath.Join(dir, "gate.eus"), ActivePID: 999999})
	if err != nil {
		t.Fatal(err)
	}
	if _, r := cc.findRun(t, "run-elsewhere"); r.Recoverable != "" {
		t.Errorf("held run offered for recovery: %s", r.Recoverable)
	}
	if err := rl.RecordNodeWaiting("root.gate.hold", "pause", "check", "", ""); err != nil {
		t.Fatal(err)
	}
	if e, r := cc.findRun(t, "run-elsewhere"); slices.Contains(e.Actions(r), "resume") {
		t.Error("resume offered while another process executes the run")
	}
	rl.Release()
	if e, r := cc.findRun(t, "run-elsewhere"); r.Recoverable != string(journal.ReasonCrashedPID) || !slices.Contains(e.Actions(r), "resume") {
		t.Errorf("run whose owner died: recoverable=%q actions=%v", r.Recoverable, e.Actions(r))
	}
}
