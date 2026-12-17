package githubactions

import (
	"strings"
	"testing"
)

func TestWriteStepEmitsRunWhenMetadataPresentWithoutAction(t *testing.T) {
	var b strings.Builder
	writeStep(&b, &Step{
		Name:             "Noop Check",
		If:               "always()",
		WorkingDirectory: "subpkg",
		Env:              map[string]string{"FOO": "bar"},
	})
	got := b.String()
	for _, want := range []string{
		"- name: Noop Check",
		"working-directory: subpkg",
		"if: always()",
		`run: "true"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in YAML step:\n%s", want, got)
		}
	}
}
