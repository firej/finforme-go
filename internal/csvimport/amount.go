package csvimport

import (
	"strings"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
)

func validateCurrency(currency, source string) error {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency != "" && currency != strings.ToUpper(source) {
		return ledger.ValidationError("Валюта строки CSV не совпадает с валютой исходного счёта")
	}
	return nil
}

func amountUnits(value float64, fraction int64, exact string) (int64, error) {
	var n int64
	var err error
	if exact != "" {
		n, err = amount.Parse(exact, fraction)
	} else {
		n, err = amount.Float(value, fraction)
	}
	if err != nil {
		return 0, ledger.ValidationError(err.Error())
	}
	if n == 0 {
		return 0, ledger.ValidationError("Сумма должна отличаться от нуля")
	}
	return n, nil
}
