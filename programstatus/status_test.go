package programstatus

import (
	"strings"
	"testing"
)

func TestRecordWire(t *testing.T) {
	var b strings.Builder
	n := 0
	err := (Record{App: "eusocia", ID: "run/1", State: "blocked", Kind: "permission", Message: "OK?", Progress: &n}).WriteOSC(&b)
	if err != nil || b.String() != "\x1b]7501;state=blocked:app=eusocia:id=run/1:kind=permission:progress=0:msg=T0s/\x1b\\" {
		t.Fatalf("got %q, %v", b.String(), err)
	}
}
func TestMalformedRecordsWriteNothing(t *testing.T) {
	n := 101
	for _, r := range []Record{
		{State: "done\x1b"}, {State: "clear", ID: "x//y"}, {State: "idle", App: "x:state=done"},
		{State: "blocked", Kind: "other"}, {State: "working", Progress: &n}, {State: "working", Kind: "auth"},
		{State: "working", Title: "\u009b"}, {State: "idle", Message: "x\ny"}, {State: "error", Message: strings.Repeat("a", 2049)},
		{State: "error", ID: strings.Repeat("a/", 8) + "b"},
	} {
		var b strings.Builder
		if err := r.WriteOSC(&b); err == nil || b.Len() != 0 {
			t.Fatalf("invalid record emitted %q", b.String())
		}
	}
}
