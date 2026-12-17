package execution

import (
	"reflect"
	"testing"
)

func TestExpandPartitions(t *testing.T) {
	cases := []struct {
		name    string
		spec    PartitionSpec
		want    []string
		wantErr bool
	}{
		{
			name: "iso date default 1d",
			spec: PartitionSpec{Param: "day", Range: "2026-12-01..2026-12-03"},
			want: []string{"2026-12-01", "2026-12-02", "2026-12-03"},
		},
		{
			name: "iso date 2d step",
			spec: PartitionSpec{Param: "day", Range: "2026-12-01..2026-12-05", Step: "2d"},
			want: []string{"2026-12-01", "2026-12-03", "2026-12-05"},
		},
		{
			name: "rfc3339 hourly",
			spec: PartitionSpec{Param: "hour", Range: "2026-12-01T00:00:00Z..2026-12-01T04:00:00Z", Step: "2h"},
			want: []string{"2026-12-01T00:00:00Z", "2026-12-01T02:00:00Z", "2026-12-01T04:00:00Z"},
		},
		{
			name: "zero padded int",
			spec: PartitionSpec{Param: "shard", Range: "00..06", Step: "2"},
			want: []string{"00", "02", "04", "06"},
		},
		{
			name: "explicit values deduped",
			spec: PartitionSpec{Param: "region", Values: []string{"us-east", "eu-west", "us-east"}},
			want: []string{"us-east", "eu-west"},
		},
		{
			name:    "reversed date range",
			spec:    PartitionSpec{Param: "day", Range: "2026-12-05..2026-12-01"},
			wantErr: true,
		},
		{
			name:    "exceeds max partitions",
			spec:    PartitionSpec{Param: "i", Range: "1..10", MaxPartitions: 5},
			wantErr: true,
		},
		{
			name:    "mutually exclusive values and range",
			spec:    PartitionSpec{Param: "i", Range: "1..3", Values: []string{"1"}},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExpandPartitions(tc.spec)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ExpandPartitions: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
