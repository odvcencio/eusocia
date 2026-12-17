package compiler

import "testing"

func TestContradictoryMsgBoundaries(t *testing.T) {
	tests := []struct {
		name string
		arg1 string
		arg2 string
		want string
	}{
		{name: "ordinary pipe names", arg1: "pipe-a", arg2: "pipe-b", want: "contradictory ordering: pipe orders \"pipe-a\" before \"pipe-b\" but after clause requires the reverse"},
		{name: "empty and quoted pipe names", arg1: "", arg2: "pipe\"b", want: "contradictory ordering: pipe orders \"\" before \"pipe\\\"b\" but after clause requires the reverse"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := contradictoryMsg(tc.arg1, tc.arg2)
			if got != tc.want {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}
