package amount

import "math"

// Sum accumulates fractions without allocating a rational for every posting.
// Copies are independent snapshots. The zero value is ready for use.
type Sum struct {
	base       Value
	num, denom int64
}

func (s *Sum) AddFraction(n, d int64) error {
	if d <= 0 {
		_, err := Fraction(n, d)
		return err
	}
	if s.denom != d || (n > 0 && s.num > math.MaxInt64-n) || (n < 0 && s.num < math.MinInt64-n) {
		s.base = s.Value()
		s.num, s.denom = 0, d
	}
	s.num += n
	return nil
}

func (s Sum) Value() Value {
	if s.num == 0 {
		return s.base
	}
	// AddFraction accepts only positive denominators.
	v, _ := Fraction(s.num, s.denom)
	return s.base.Add(v)
}
