package ledger

import "testing"

func TestSearchAmountExact(t *testing.T) {
	for _, tc := range []struct {
		q    string
		n, d int64
		want bool
	}{
		{"1 250,50", -2501, 2, true},
		{"1\u00a0250.50", 125050, 100, true},
		{"−0,25", -1, 4, true},
		{"+0.25", -1, 4, false},
		{"0,25", 1, 3, false},
		{"0", 0, 100, true},
		{"90071992.54740991", 9007199254740991, 100000000, true},
		{"90071992.54740991", 9007199254740990, 100000000, false},
		{"0.000000001", 1, 100000000, false},
		{"12 34", 1234, 1, false},
		{"coffee", 0, 1, false},
	} {
		if got := parseSearchAmount(tc.q).matches(tc.n, tc.d); got != tc.want {
			t.Errorf("%q vs %d/%d: got %v", tc.q, tc.n, tc.d, got)
		}
	}
}
