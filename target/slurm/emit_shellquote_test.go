package slurm

import "testing"

func TestShellQuoteBoundaries(t *testing.T) {
	tests := []struct {
		name string
		arg1 string
		want string
	}{
		{name: "empty string", arg1: "", want: "''"},
		{name: "plain string", arg1: "hello", want: "'hello'"},
		{name: "embedded apostrophe", arg1: "it's", want: "'it'\"'\"'s'"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := shellQuote(tc.arg1)
			if got != tc.want {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}
