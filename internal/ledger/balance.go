package ledger

import (
	"errors"
	"math/big"
	"strings"

	"github.com/evbogdanov/finforme/internal/amount"
)

var (
	ErrMissingDirection = errors.New("Нужны как минимум две проводки — списание и зачисление")
	ErrUnbalanced       = errors.New("Сумма проводок в одной валюте должна равняться нулю")
)

// Balance checks a transaction, including postings with different denominators.
// Its zero value is ready for use.
type Balance struct {
	currency                  string
	mixed, positive, negative bool
	total                     amount.Value
}

// AddImported also checks whether the amount can be restored without rounding.
// Legacy backups may use non-decimal denominators such as 4 for one quarter.
func (b *Balance) AddImported(currency string, num, denom int64) error {
	if _, _, err := amount.Normalize(num, denom); err != nil {
		return err
	}
	return b.Add(currency, num, denom)
}

func (b *Balance) Add(currency string, num, denom int64) error {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency == "" {
		return errors.New("Не указана валюта счёта проводки")
	}
	v, err := amount.Fraction(num, denom)
	if err != nil {
		return err
	}
	if num == 0 {
		return nil
	}
	if b.currency == "" {
		b.currency = currency
	}
	b.positive = b.positive || num > 0
	b.negative = b.negative || num < 0
	b.mixed = b.mixed || currency != b.currency
	if !b.mixed {
		b.total = b.total.Add(v)
	}
	return nil
}

func (b *Balance) Mixed() bool { return b.mixed }

func (b *Balance) Validate() error {
	if !b.positive || !b.negative {
		return ErrMissingDirection
	}
	if !b.mixed && b.total.Sign() != 0 {
		return ErrUnbalanced
	}
	return nil
}

// Difference returns the exact signed residual and currency for a single currency.
func (b *Balance) Difference() (*big.Rat, string) {
	if b.mixed || b.currency == "" {
		return nil, ""
	}
	return b.total.Rat(), b.currency
}
