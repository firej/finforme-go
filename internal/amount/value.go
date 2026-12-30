package amount

import (
	"fmt"
	"math/big"
	"strconv"
)

// Value is an immutable rational amount in one currency. Its zero value is zero.
// The limits for individual postings do not apply to accumulated balances.
type Value struct{ r *big.Rat }

func Fraction(num, denom int64) (Value, error) {
	if denom <= 0 {
		return Value{}, fmt.Errorf("знаменатель суммы должен быть положительным")
	}
	if num == 0 {
		return Value{}, nil
	}
	return Value{big.NewRat(num, denom)}, nil
}

// Legacy converts a numeric field from an older API or a display model.
// New postings enter the calculation through Fraction instead.
func Legacy(f float64) Value {
	if f == 0 {
		return Value{}
	}
	v, _ := new(big.Rat).SetString(strconv.FormatFloat(f, 'f', -1, 64))
	return Value{v}
}

func (v Value) read() *big.Rat {
	if v.r == nil {
		return new(big.Rat)
	}
	return v.r
}

func (v Value) Rat() *big.Rat { return new(big.Rat).Set(v.read()) }
func (v Value) Add(w Value) Value {
	if v.r == nil {
		return w
	}
	if w.r == nil {
		return v
	}
	return Value{new(big.Rat).Add(v.r, w.r)}
}

func (v Value) Sub(w Value) Value { return Value{new(big.Rat).Sub(v.read(), w.read())} }
func (v Value) Neg() Value        { return Value{new(big.Rat).Neg(v.read())} }
func (v Value) Abs() Value {
	if v.Sign() < 0 {
		return v.Neg()
	}
	return v
}

func (v Value) Sign() int       { return v.read().Sign() }
func (v Value) Cmp(w Value) int { return v.read().Cmp(w.read()) }

// Float64 is for numeric API fields and chart coordinates.
func (v Value) Float64() float64 { f, _ := v.read().Float64(); return f }
