package runui

import (
	"slices"
	"testing"
	"time"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
)

func TestConsoleAsksAgainAfterASecondInterruption(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := journal.NewStore(t.TempDir())
	check(err)
	l, err := s.CreateRun(journal.RunMeta{RunID: "r", PipelineID: "p"})
	check(err)
	ref := journal.NodeRef{NodeID: "root.p.charge"}
	check(l.RecordStarted(ref, "key"))
	check(l.RecordWaiting(ref, "approve", "", "", ""))
	check(l.RecordRunSuspended())
	_, err = s.RecordApproval("r", "", true, "", "")
	check(err)
	l, _, err = s.OpenRun("r")
	check(err)
	check(l.RecordRunResumed())
	check(l.RecordStarted(ref, "key"))
	check(l.RecordRunResumed())
	check(l.RecordWaiting(ref, "approve", "", "", ""))
	check(l.RecordRunSuspended())
	st, err := s.LoadState("r")
	check(err)
	_, valid := st.Decision(ref)
	r := runFromState(st, false, eusocia.Receipt{}, nil, time.Now())

	actions := (Environment{Online: true}).Actions(r)
	if valid || r.Decision != "" || !slices.Equal(actions, []string{"approve", "reject"}) {
		t.Fatalf("after second interruption: decision=%q actions=%v, want fresh approval", r.Decision, actions)
	}
}

func TestConsoleRequiresOneSignalPerItem(t *testing.T) {
	cc, _ := controlFor(t, "each.eus", `param source: string = "in.csv"
pipeline "each" {
  for_each row in manifest(source) {
    pause "hold" { signal = "go" }
  }
}`)
	launch, err := cc.Launch(DispatchRequest{Mode: "workspace", Environment: "each.eus"})
	if err != nil {
		t.Fatal(err)
	}
	waitControlRun(t, cc, launch.RunID, "waiting")
	for item := range 2 {
		env, run := cc.findRun(t, launch.RunID)
		if got := env.Actions(run); !slices.Equal(got, []string{"signal"}) || run.Decision != "" {
			t.Fatalf("item %d: decision=%q actions=%v, want signal", item, run.Decision, got)
		}
		act(t, cc, "signal", launch.RunID)
		act(t, cc, "resume", launch.RunID)
		waitControlRun(t, cc, launch.RunID, "")
	}
	if _, run := cc.findRun(t, launch.RunID); run.Status != "ok" {
		t.Fatalf("after two deliveries: status=%q, want ok", run.Status)
	}
}
