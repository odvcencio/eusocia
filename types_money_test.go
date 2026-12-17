package eusocia

import "testing"

func TestParseMoneyUSD_OverflowHeadroom(t *testing.T) {
	if _, err := ParseMoneyUSD("9223372036854.999999"); err == nil {
		t.Fatalf("expected ParseMoneyUSD to reject int64 micro-USD overflow")
	}
	if _, err := ParseMoneyUSD("-9223372036854.999999"); err == nil {
		t.Fatalf("expected negative overflowing amount to be rejected")
	}
	m, err := ParseMoneyUSD("9223372036854.775807")
	if err != nil {
		t.Fatalf("expected exact MaxInt64 micro-USD bound to succeed, got %v", err)
	}
	if m.Micros != 9223372036854775807 {
		t.Fatalf("unexpected Micros: %d", m.Micros)
	}
}
