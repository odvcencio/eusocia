package main

import "testing"

func TestNewerTag(t *testing.T) {
	tests := []struct {
		name    string
		current string
		tags    []string
		want    string
	}{
		{
			name:    "numeric comparison is not lexicographic",
			current: "v1.9.9",
			tags:    []string{"v1.10.0", "v1.8.10"},
			want:    "v1.10.0",
		},
		{
			name:    "does not downgrade",
			current: "v1.2.3",
			tags:    []string{"v1.2.2", "v1.1.99"},
			want:    "",
		},
		{
			name:    "ignores prerelease and pseudo tags",
			current: "v1.2.3",
			tags:    []string{"v1.2.4-rc.1", "v1.2.4-0.20240101000000-abcdefabcdef"},
			want:    "",
		},
		{
			name:    "corrupt current pin",
			current: "v1.02.3",
			tags:    []string{"v2.0.0"},
			want:    "",
		},
		{
			name:    "larger minor version",
			current: "v1.2.9",
			tags:    []string{"v1.3.0"},
			want:    "v1.3.0",
		},
		{
			name:    "larger patch version",
			current: "v1.2.3",
			tags:    []string{"v1.2.4"},
			want:    "v1.2.4",
		},
		{
			name:    "no suitable tags",
			current: "v1.2.3",
			tags:    []string{"latest", "v1.2", "v1.2.4+build.1"},
			want:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := newerTag(tt.current, tt.tags); got != tt.want {
				t.Errorf("newerTag(%q, %v) = %q, want %q", tt.current, tt.tags, got, tt.want)
			}
		})
	}
}
