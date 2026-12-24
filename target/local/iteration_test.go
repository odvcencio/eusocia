package local_test

import (
	"slices"
	"strings"
	"testing"
)

const forEachWork = `param source: string = "in.csv"
pipeline "p" {
  for_each row in manifest(source) {
    concurrency = 1
    exec "work" { argv = ["sh", "-c", "echo $0 >> done.log; echo out-$0", row.id] }
  }
}`

func TestForEachResumeRunsTheItemsThatNeverRan(t *testing.T) {
	r := newCrashRig(t, forEachWork)
	r.write("in.csv", "id\na\nb\nc\nd\n")
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "a", "b", "c", "d")

	r.crashAfter(2)
	r.write("done.log", "a\nb\n")
	rec, err = r.resume()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "a", "b", "c", "d")

	var outs []string
	for _, id := range slices.Sorted(func(yield func(string) bool) {
		st, err := r.store().LoadState("r")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range st.Completed {
			if !yield(c.Outputs["stdout"].String) {
				return
			}
		}
	}) {
		outs = append(outs, id)
	}
	if strings.Join(outs, " ") != "out-a out-b out-c out-d" {
		t.Fatalf("journal holds outputs %v, want one for every item", outs)
	}
}

// The items are read once. Editing the manifest between a crash and a resume
// must not shift finished work onto different rows.
func TestForEachResumeKeepsTheOriginalItems(t *testing.T) {
	r := newCrashRig(t, forEachWork)
	r.write("in.csv", "id\na\nb\nc\n")
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")

	r.crashAfter(1)
	r.write("done.log", "a\n")
	r.write("in.csv", "id\nz\na\nb\nc\n")
	rec, err = r.resume()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "a", "b", "c")
}

func TestLoopResumeRunsTheRoundsThatNeverRan(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  loop "l"(max = 4) { exec "body" { argv = ["sh", "-c", "echo round >> done.log"] } } until false
}`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "round", "round", "round", "round")

	r.crashAfter(2)
	r.write("done.log", "round\nround\n")
	rec, err = r.resume()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "round", "round", "round", "round")
}

func TestApprovalInForEachReleasesOnlyItsOwnItem(t *testing.T) {
	r := newCrashRig(t, `param source: string = "in.csv"
pipeline "p" {
  for_each row in manifest(source) {
    approve "ok" { message = "deploy this item?" }
    exec "deploy" { after ok argv = ["sh", "-c", "echo $0 >> done.log", row.id] }
  }
}`)
	r.write("in.csv", "id\na\nb\nc\n")
	rec, err := r.run()
	wantStatus(t, rec, err, "waiting")
	wantDone(t, r.done())

	for i := range 3 {
		if _, err := r.store().RecordApproval("r", "", true, "", "tester"); err != nil {
			t.Fatalf("approval %d: %v", i+1, err)
		}
		rec, err = r.resume()
		if i < 2 {
			wantStatus(t, rec, err, "waiting")
		}
		if got := len(r.done()); got != i+1 {
			t.Fatalf("after %d approvals %d items deployed: %v", i+1, got, r.done())
		}
	}
	wantStatus(t, rec, err, "ok")
}

func TestApprovalInLoopReleasesOnlyItsOwnRound(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  loop "l"(max = 3) {
    approve "ok" { message = "another round?" }
    exec "act" { after ok argv = ["sh", "-c", "echo act >> done.log"] }
  } until false
}`)
	rec, err := r.run()
	wantStatus(t, rec, err, "waiting")
	for i := range 3 {
		if _, err := r.store().RecordApproval("r", "ok", true, "", "tester"); err != nil {
			t.Fatal(err)
		}
		rec, err = r.resume()
		if i < 2 {
			wantStatus(t, rec, err, "waiting")
		}
		if got := len(r.done()); got != i+1 {
			t.Fatalf("after %d approvals the loop acted %d times", i+1, got)
		}
	}
	wantStatus(t, rec, err, "ok")
}

func TestSignalInLoopReleasesOnlyOneRound(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  loop "l"(max = 3) {
    pause "go" { signal = "go" }
    exec "act" { after go argv = ["sh", "-c", "echo $0 >> done.log", go.payload] }
  } until false
}`)
	rec, err := r.run()
	wantStatus(t, rec, err, "waiting")
	signal := func(payload string) {
		t.Helper()
		if _, err := r.store().RecordSignal("r", "go", payload); err != nil {
			t.Fatal(err)
		}
	}
	signal("one")
	rec, err = r.resume()
	wantStatus(t, rec, err, "waiting")
	wantDone(t, r.done(), "one")

	// Two deliveries before the next resume release two rounds, in order.
	signal("two")
	signal("three")
	rec, err = r.resume()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "one", "two", "three")
}
