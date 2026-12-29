package kudaunits_test

import (
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/internal/ast"
	"github.com/odvcencio/eusocia/internal/kudaunits"
)

func TestDurationFractions(t *testing.T) {
	// The reference scales the entire decimal as an exact rational before
	// truncating each component, independently of the Kuda digit recurrence.
	units := []struct {
		suffix string
		scale  time.Duration
	}{
		{"ns", time.Nanosecond}, {"us", time.Microsecond}, {"µs", time.Microsecond},
		{"μs", time.Microsecond}, {"ms", time.Millisecond}, {"s", time.Second},
		{"m", time.Minute}, {"h", time.Hour}, {"d", 24 * time.Hour},
	}
	rng := rand.New(rand.NewPCG(47, 151))
	for _, unit := range units {
		for range 100 {
			fraction := make([]byte, 1+rng.IntN(200))
			for j := range fraction {
				fraction[j] = '0' + byte(rng.IntN(10))
			}
			number := fmt.Sprintf("%d.%s", rng.IntN(10000), fraction)
			exact, ok := new(big.Rat).SetString(number)
			if !ok {
				t.Fatalf("bad test decimal %q", number)
			}
			exact.Mul(exact, big.NewRat(int64(unit.scale), 1))
			want := new(big.Int).Quo(exact.Num(), exact.Denom()).Int64() + 1
			raw := "+1.9ns" + number + unit.suffix + "0.9ns"
			if got, err := ast.DecodeDuration(raw); err != nil || got != time.Duration(want) {
				t.Fatalf("DecodeDuration(%q) = %v, %v, want %d ns", raw, got, err, want)
			}
		}
	}
	// Even the last digit can move a minute fraction across one nanosecond.
	third := "0." + strings.Repeat("3", 8192)
	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{third + "3m", 20*time.Second - 1},
		{third + "4m", 20 * time.Second},
		{"9223372036.854775807999999999999999s", math.MaxInt64},
		{"9223372036s854775.807μs", math.MaxInt64},
	} {
		if got, err := ast.DecodeDuration(tc.raw); err != nil || got != tc.want {
			t.Errorf("duration ends in %q: got %v, %v, want %v", tc.raw[len(tc.raw)-12:], got, err, tc.want)
		}
	}
}

func TestByteSizeLimits(t *testing.T) {
	for suffix, scale := range map[string]int64{
		"": 1, "Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40,
		"KB": 1000, "MB": 1000000, "GB": 1000000000, "TB": 1000000000000,
	} {
		limit := int64(math.MaxInt64) / scale
		raw := "00" + strconv.FormatInt(limit, 10) + suffix
		if got, err := ast.DecodeByteSize(raw); err != nil || got != limit*scale {
			t.Errorf("DecodeByteSize(%q) = %v, %v, want %d", raw, got, err, limit*scale)
		}
		over := strconv.FormatUint(uint64(limit)+1, 10) + suffix
		if _, err := ast.DecodeByteSize(over); err == nil || err.Error() != fmt.Sprintf("byte size %q: value overflows int64", over) {
			t.Errorf("DecodeByteSize(%q) error = %v", over, err)
		}
	}
}

func TestUnitDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		status  kudaunits.UnitStatus
		offset  uintptr
		message string
	}{
		{"+1μs?", kudaunits.UnitStatus_ExpectedNumber, 5, "expected a number at offset 4"},
		{"+1µs2x", kudaunits.UnitStatus_UnknownUnit, 6, "unknown unit \"x\""},
		{"2.3s4.", kudaunits.UnitStatus_MissingFraction, 6, "expected digits after decimal point"},
		{"2h3", kudaunits.UnitStatus_MissingUnit, 3, "missing unit"},
		{"9223372036.854775808s", kudaunits.UnitStatus_Overflow, 20, "value overflows time.Duration"},
		{"9223372036s854775.808us", kudaunits.UnitStatus_Overflow, 21, "value overflows time.Duration"},
	} {
		got := kudaunits.PureGoParseDuration(tc.raw)
		if got.Status != tc.status || got.Offset != tc.offset || got.Value != 0 {
			t.Errorf("%q: got %+v, want status %d at byte %d", tc.raw, got, tc.status, tc.offset)
		}
		if _, err := ast.DecodeDuration(tc.raw); err == nil || err.Error() != fmt.Sprintf("duration %q: %s", tc.raw, tc.message) {
			t.Errorf("%q: got %v, want %s", tc.raw, err, tc.message)
		}
	}
	if _, err := ast.DecodeByteSize("1KiB"); err == nil || err.Error() != "byte size \"1KiB\": unknown suffix \"KiB\"" {
		t.Errorf("wrong byte-size suffix diagnostic: %v", err)
	}
}

func TestUnitAllocations(t *testing.T) {
	raw := "1h0." + strings.Repeat("3", 1024) + "m"
	if n := testing.AllocsPerRun(100, func() {
		_, _ = ast.DecodeDuration(raw)
		_, _ = ast.DecodeByteSize("1073741824Gi")
	}); n != 0 {
		t.Fatalf("got %g allocations per pair of valid inputs", n)
	}
}
