package handlers

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/evbogdanov/finforme/internal/reports"
)

// formatMoney is display-only: input values and API numbers remain unlocalized.
func formatAmount(value float64) string {
	if math.Abs(value) < 0.000000005 {
		value = 0
	}
	precision := 2
	for precision < 8 && math.Abs(value-math.Round(value*math.Pow10(precision))/math.Pow10(precision)) > 0.0000000001 {
		precision++
	}
	parts := strings.SplitN(fmt.Sprintf("%.*f", precision, math.Abs(value)), ".", 2)
	whole := parts[0]
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "\u00a0" + whole[i:]
	}
	if value < 0 {
		whole = "−" + whole
	}
	return whole + "," + parts[1]
}

// formatMoneyInput preserves the float value without scientific notation or rounding.
func formatMoneyInput(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func formatMoney(value float64) string      { return reports.FormatMoney(value) }
func formatMoneyShort(value float64) string { return reports.FormatMoneyShort(value) }
