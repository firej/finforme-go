package amount

import (
	"math"
	"testing"
)

func TestSumExactSnapshots(t *testing.T) {
	var sum Sum
	var want Value
	for _, p := range [][2]int64{
		{math.MaxInt64, 100}, {1, 100}, {-math.MaxInt64, 100},
		{1, 4}, {1, 100000000}, {math.MinInt64, 10}, {-1, 10}, {math.MaxInt64, 10},
	} {
		before := sum
		if err := sum.AddFraction(p[0], p[1]); err != nil {
			t.Fatal(err)
		}
		if before.Value().Cmp(want) != 0 {
			t.Fatal("snapshot changed")
		}
		v, err := Fraction(p[0], p[1])
		if err != nil {
			t.Fatal(err)
		}
		want = want.Add(v)
		if sum.Value().Cmp(want) != 0 {
			t.Fatalf("after %v: got %s, want %s", p, sum.Value().Rat(), want.Rat())
		}
	}
	for _, d := range []int64{0, -1} {
		if sum.AddFraction(1, d) == nil || sum.Value().Cmp(want) != 0 {
			t.Fatal("invalid denominator accepted or changed total")
		}
	}
}
