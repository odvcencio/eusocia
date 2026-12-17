package runui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSavePathHardening(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	cc, err := NewControlCenter(t.Context(), ControlOptions{Dir: root})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := cc.resolveSavePath("sub/.git/hooks/x.eus"); err == nil {
		t.Fatal("expected nested .git segment to be rejected")
	}

	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := cc.resolveSavePath("linked/workflow.eus"); err == nil {
		t.Fatal("expected symlinked parent escape to be rejected")
	}

	for _, tc := range []struct {
		name   string
		linkTo string
	}{
		{name: "live", linkTo: filepath.Join(outside, "existing.eus")},
		{name: "dangling", linkTo: filepath.Join(outside, "missing.eus")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := filepath.Join(root, tc.name+".eus")
			if err := os.Symlink(tc.linkTo, link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if _, _, err := cc.resolveSavePath(tc.name + ".eus"); err == nil {
				t.Fatalf("expected %s target symlink to be rejected", tc.name)
			}
		})
	}
}

func TestLaunchSavesNestedWorkflowAtomically(t *testing.T) {
	root := t.TempDir()
	cc, err := NewControlCenter(t.Context(), ControlOptions{Dir: root})
	if err != nil {
		t.Fatal(err)
	}
	const source = `pipeline "saved" { exec "step" { argv = ["echo", "ok"] } }`
	launch, err := cc.Launch(DispatchRequest{Mode: "source", SaveAs: "nested/workflow.eus", Source: source})
	if err != nil {
		t.Fatal(err)
	}
	waitControlRun(t, cc, launch.RunID, "ok")
	got, err := os.ReadFile(filepath.Join(root, "nested", "workflow.eus"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != source {
		t.Fatalf("saved source differs: %q", got)
	}
	if matches, err := filepath.Glob(filepath.Join(root, "nested", ".tmp-eus-*")); err != nil || len(matches) != 0 {
		t.Fatalf("temporary save files remain: %v (err %v)", matches, err)
	}
}
