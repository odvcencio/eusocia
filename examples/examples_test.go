package examples

import (
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
)

func TestBundledOrdersData(t *testing.T) {
	body, err := Data.ReadFile("orders.csv")
	if err != nil {
		t.Fatal(err)
	}
	if len(body) == 0 {
		t.Fatal("embedded orders.csv is empty")
	}
}

func TestBundledWorkflows(t *testing.T) {
	files, err := Workflows.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		t.Run(file.Name(), func(t *testing.T) {
			body, err := Workflows.ReadFile(file.Name())
			if err != nil {
				t.Fatal(err)
			}
			_, ds, err := compile.Source(file.Name(), body, compile.Options{TargetName: "local-shell"})
			if err != nil || eusocia.HasErrors(ds) {
				t.Fatalf("compile: %v %v", err, ds)
			}
			if ok, err := compile.CheckFormat(body); err != nil || !ok {
				t.Fatalf("format: %v %v", ok, err)
			}
		})
	}
}
