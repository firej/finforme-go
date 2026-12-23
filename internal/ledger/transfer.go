// Package ledger implements posting rules independently of storage and transport.
package ledger

import (
	"errors"

	"github.com/evbogdanov/finforme/internal/amount"
)

type Account struct {
	ID, CommodityID, Fraction int64
}

type Posting struct {
	AccountID, Num, Denom int64
}

type Transfer struct {
	Credit, Debit Posting
}

// NewTransfer takes positive decimal quantities. Only a same-currency
// transfer can omit the amount credited to the destination.
func NewTransfer(from, to Account, value, target string) (Transfer, error) {
	if from.ID == to.ID {
		return Transfer{}, errors.New("Выберите разные счета списания и зачисления")
	}
	num, err := positiveUnits(value, from.Fraction)
	if err != nil {
		return Transfer{}, err
	}
	if target == "" {
		if from.CommodityID != to.CommodityID {
			return Transfer{}, errors.New("Для разных валют укажите сумму зачисления")
		}
		target = value
	}
	other, err := positiveUnits(target, to.Fraction)
	if err != nil {
		return Transfer{}, err
	}
	if from.CommodityID == to.CommodityID && (from.Fraction != to.Fraction || num != other) {
		return Transfer{}, errors.New("Суммы списания и зачисления в одной валюте должны совпадать")
	}
	return Transfer{
		Credit: Posting{from.ID, -num, from.Fraction},
		Debit:  Posting{to.ID, other, to.Fraction},
	}, nil
}

func positiveUnits(text string, fraction int64) (int64, error) {
	n, err := amount.Parse(text, fraction)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, errors.New("Сумма должна быть положительной")
	}
	return n, nil
}
