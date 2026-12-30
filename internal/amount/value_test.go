package amount

import (
	"math"
	"testing"
)

func TestValueCancellation(t *testing.T) {
	large, _ := Fraction(math.MaxInt64, 1)
	tiny, _ := Fraction(1, 100000000)
	twice := large.Add(large)
	got := twice.Add(tiny).Sub(large).Add(large.Neg())
	if got.Cmp(tiny) != 0 || got.Rat().FloatString(8) != "0.00000001" {
		t.Fatal(got.Rat())
	}
	got.Rat().SetInt64(8)
	if got.Cmp(tiny) != 0 {
		t.Fatal("mutable alias")
	}
	if _, err := Fraction(1, 0); err == nil {
		t.Fatal("zero denominator")
	}
}
