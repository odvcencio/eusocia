package local_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/target/local"
)

func TestNestedManifestGroupByBatchesReportsStdout(t *testing.T) {
	tmp := t.TempDir()
	csvPath := filepath.Join(tmp, "orders.csv")
	csv := "order_id,region\n101,west\n102,east\n103,west\n104,west\n"
	if err := os.WriteFile(csvPath, []byte(csv), 0600); err != nil {
		t.Fatalf("write CSV: %v", err)
	}

	src := fmt.Sprintf(`pipeline "partitions" {
  for_each market in group_by(manifest(%q, required = ["region", "order_id"]), "region") {
    for_each batch in batches(market.rows, 2) {
      shell "report" {
        command = "printf '%%s batch %%s: %%s orders\n' \"${market.key}\" \"${batch.index}\" \"${batch.count}\" >> reports.log"
      }
    }
  }
}`, csvPath)
	plan := compileLocalTestPlan(t, src, nil)

	exec := local.NewExecutor(local.LocalOptions{})
	rec, err := exec.Execute(context.Background(), plan, eusocia.Runtime{
		WorkDir:    tmp,
		HistoryDir: filepath.Join(tmp, "history"),
		RunsDir:    filepath.Join(tmp, ".eusocia", "runs"),
	})
	if err != nil || !rec.Succeeded {
		t.Fatalf("Execute: rec=%+v err=%v", rec, err)
	}

	report, err := os.ReadFile(filepath.Join(tmp, "reports.log"))
	if err != nil {
		t.Fatalf("read reports: %v", err)
	}
	got := strings.Split(strings.TrimSpace(string(report)), "\n")
	sort.Strings(got)

	want := []string{
		"east batch 0: 1 orders",
		"west batch 0: 2 orders",
		"west batch 1: 1 orders",
	}
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("reported lines = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reported lines = %q, want %q", got, want)
		}
	}
}
