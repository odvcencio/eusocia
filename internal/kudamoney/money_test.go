package kudamoney_test

import (
	"errors"
	"fmt"
	"math/big"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/internal/ast"
	"github.com/odvcencio/eusocia/internal/kudamoney"
)

func TestMoneyExact(t *testing.T) {
	// Treat each amount as an unbounded integer with a fixed six-digit
	// suffix. Only the positive magnitude may consume the signed range.
	check := func(whole, fraction string) {
		t.Helper()
		magnitude, ok := new(big.Int).SetString(whole+fraction+strings.Repeat("0", 6-len(fraction)), 10)
		if !ok {
			t.Fatal("invalid test digits")
		}
		raw := "$" + whole
		if fraction != "" {
			raw += "." + fraction
		}
		literal, litErr := ast.DecodeMoneyUSD(raw)
		positive, posErr := eusocia.ParseMoneyUSD(raw)
		negative, negErr := eusocia.ParseMoneyUSD(" - " + raw + " uSd ")
		if !magnitude.IsInt64() {
			if litErr == nil || posErr == nil || negErr == nil {
				t.Fatalf("%s overflow: literal %v, positive %v, negative %v", raw, litErr, posErr, negErr)
			}
			return
		}
		want := magnitude.Int64()
		if litErr != nil || posErr != nil || negErr != nil || literal != want ||
			positive != (eusocia.Money{Micros: want, Currency: "USD"}) ||
			negative != (eusocia.Money{Micros: -want, Currency: "USD"}) {
			t.Fatalf("%s want %d micros, got %d (%v), %+v (%v), %+v (%v)", raw, want, literal, litErr, positive, posErr, negative, negErr)
		}
	}
	check("000000000000000000000000", "000001")
	for _, fraction := range []string{"775806", "775807", "775808", "77581"} {
		check("9223372036854", fraction)
	}
	rng := rand.New(rand.NewPCG(17, 23))
	for range 2000 {
		whole := strconv.FormatUint(rng.Uint64N(10_000_000_000_000), 10)
		digits := fmt.Sprintf("%06d", rng.IntN(1_000_000))
		check(whole, digits[:rng.IntN(7)])
	}
}

func TestMoneyErrorPrecedence(t *testing.T) {
	for _, tc := range []struct{ input, amount, literal string }{
		{"$1x..", "multiple decimal points", "unexpected character \"x..\""},
		{"$1.2345678x", "invalid character 'x'", "more than 6 fractional digits precision is below one micro-USD"},
		{"$1.¥", "invalid character '¥'", "expected digits after decimal point"},
		{"$9223372036854775808x", "invalid character 'x'", "value overflows int64 micro-USD"},
	} {
		if _, err := eusocia.ParseMoneyUSD(tc.input); err == nil || err.Error() != fmt.Sprintf("eusocia: parse money USD %q: %s", tc.input, tc.amount) {
			t.Errorf("ParseMoneyUSD(%q) error = %v, want %s", tc.input, err, tc.amount)
		}
		if _, err := ast.DecodeMoneyUSD(tc.input); err == nil || err.Error() != fmt.Sprintf("money %q: %s", tc.input, tc.literal) {
			t.Errorf("DecodeMoneyUSD(%q) error = %v, want %s", tc.input, err, tc.literal)
		}
	}
	_, err := eusocia.ParseMoneyUSD("-$9223372036854775808.0")
	var num *strconv.NumError
	if !errors.Is(err, strconv.ErrRange) || !errors.As(err, &num) || num.Num != "9223372036854775808" || num.Func != "ParseInt" {
		t.Errorf("oversized whole part lost its wrapped range error: %v", err)
	}
}

func TestMoneyBudget(t *testing.T) {
	source := []byte("exec \"probe\" { argv = [\"true\"] budget = $9223372036854.775807 }")
	ir, diags, err := compile.Source("budget.eus", source, compile.Options{})
	if err != nil || eusocia.HasErrors(diags) || ir == nil || len(ir.Root.Nodes) != 1 {
		t.Fatalf("compile budget: %v, %v", err, diags)
	}
	budget := ir.Root.Nodes[0].Controls.Budget
	if budget == nil || budget.Currency != "USD" || budget.Micros != 9223372036854775807 {
		t.Fatalf("wrong budget: %+v", budget)
	}
	bad := []byte("exec \"probe\" { argv = [\"true\"] budget = $1.0000000 }")
	_, diags, err = compile.Source("bad.eus", bad, compile.Options{})
	if err != nil || len(diags) == 0 || diags[0].Code != "EUS1003" || !strings.Contains(diags[0].Message, "below one micro-USD") {
		t.Fatalf("expected precision diagnostic, got %v, %v", err, diags)
	}
}

func TestMoneyKernelAllocations(t *testing.T) {
	if allocs := testing.AllocsPerRun(100, func() {
		kudamoney.PureGoParseMicros("9223372036854.775807", false, kudamoney.Syntax_Literal)
	}); allocs != 0 {
		t.Fatalf("got %g allocations per value", allocs)
	}
}
