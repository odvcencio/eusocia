package kudajournal

import "testing"

func TestRejectedRecordIsAtomic(t *testing.T) {
	var state State
	var slots [2]Slot
	previous := [3]uint32{42, 43, 44}
	first := Record{Run: [4]uint64{4, 3, 2, 1}, Digest: [4]uint64{1, 2, 3, 4}, Kind: NodeStarted, Revision: 1, Seq: 32, Key: 1}
	if got := PureGoReduce(&state, slots[:], previous[:], &first, []uint32{1}); got != Accepted {
		t.Fatalf("first delivery = %d", got)
	}
	wantState, wantSlots, wantPrevious := state, slots, previous
	for _, tc := range []struct {
		name   string
		modify func(*Record)
		ids    []uint32
		code   uint32
	}{
		{"duplicate", func(r *Record) { r.Revision = 1 }, nil, Duplicate},
		{"different payload", func(r *Record) { r.Revision = 1; r.Digest[3]++ }, nil, WrongRevision},
		{"different run", func(r *Record) { r.Run[2]++ }, nil, WrongRun},
		{"stale", func(r *Record) { r.Revision = 0 }, nil, WrongRevision},
		{"skipped revision", func(r *Record) { r.Revision = 3 }, nil, WrongRevision},
		{"node out of range", func(r *Record) { r.Key = 2 }, nil, OutOfBounds},
		{"name out of range", func(r *Record) {}, []uint32{0, 2}, OutOfBounds},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := first
			next.Revision = 2
			tc.modify(&next)
			if got := PureGoReduce(&state, slots[:], previous[:], &next, tc.ids); got != tc.code {
				t.Fatalf("result = %d, want %d", got, tc.code)
			}
			if state != wantState || slots != wantSlots || previous != wantPrevious {
				t.Fatal("rejected input modified projection")
			}
		})
	}
	next := first
	next.Kind = SignalReceived
	next.Seq = 3
	next.Revision = 2
	if got := PureGoReduce(&state, slots[:], previous[:1], &next, nil); got != OutOfBounds || state != wantState || slots != wantSlots || previous != wantPrevious {
		t.Fatal("short delivery table accepted or modified")
	}
	if got := PureGoReduce(&state, slots[:], previous[:], &next, nil); got != Accepted || state.MaxSeq != 32 || state.Seq != 3 || slots[1].Signal != 2 || previous[2] != 44 {
		t.Fatal("physical order and writer sequence were conflated")
	}
	if got := PureGoReduce(&state, slots[:], previous[:], &first, nil); got != WrongRevision {
		t.Fatalf("old revision = %d", got)
	}
}
