package handlers

import (
	"sort"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/reports"
)

type DashboardCurrencyTotal = ledger.CurrencyTotal

func (h *Handler) dashboardTotals(userID int64) ([]DashboardCurrencyTotal, error) {
	result, err := h.ledger().CurrencyTotals(userID, time.Now())
	if err != nil {
		return nil, err
	}
	sort.Slice(result, func(i, j int) bool { return reports.CurrencyLess(result[i].Currency, result[j].Currency) })
	return result, nil
}
