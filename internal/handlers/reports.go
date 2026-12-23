package handlers

import (
	"sort"
	"time"

	"github.com/evbogdanov/finforme/internal/accounts"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
	"github.com/evbogdanov/finforme/internal/reports"
)

type CategoryAmount = reports.CategoryAmount
type PeriodReport = reports.PeriodReport
type CurrencyPeriodTotal = reports.CurrencyPeriodTotal

func (h *Handler) periodReport(userID int64, from, to time.Time) (*PeriodReport, error) {
	return reports.Period(h.db, userID, from, to)
}

// AccountBalance — счёт с балансом и валютой (для MCP list_accounts)
type AccountBalance struct {
	ID          int64                    `json:"id"`
	ParentID    *int64                   `json:"parent_id"`
	CommodityID int64                    `json:"commodity_id"`
	Name        string                   `json:"name"`
	AccountType string                   `json:"account_type"`
	Currency    string                   `json:"currency"`
	Balance     float64                  `json:"balance"`
	Placeholder bool                     `json:"placeholder"`
	Hidden      bool                     `json:"hidden"`
	Balances    []models.CurrencyBalance `json:"balances"`
}

// accountsWithBalances возвращает счета пользователя с балансами и валютой.
// Используется MCP-инструментом list_accounts.
func (h *Handler) accountsWithBalances(userID int64) ([]AccountBalance, error) {
	list, err := h.getAccountsWithBalance(userID)
	if err != nil {
		return nil, err
	}
	for _, a := range list {
		// Preserve the existing MCP list_accounts convention, including for
		// mixed-type subtrees. These objects belong only to this response.
		if a.IsNegativeBalance() {
			a.Balance = -a.Balance
		}
	}
	accounts.Tree(list)
	result := make([]AccountBalance, 0, len(list))
	for _, a := range list {
		result = append(result, AccountBalance{ID: a.ID, ParentID: a.ParentID, CommodityID: a.CommodityID, Name: a.Name, AccountType: a.AccountType, Currency: a.Currency,
			Balance: a.Balance, Placeholder: a.Placeholder == 1, Hidden: a.Hidden == 1, Balances: a.GetBalances()})
	}
	return result, nil
}

type DashboardCurrencyTotal = ledger.CurrencyTotal

func (h *Handler) dashboardTotals(userID int64) ([]DashboardCurrencyTotal, error) {
	result, err := h.ledger().CurrencyTotals(userID, time.Now())
	if err != nil {
		return nil, err
	}
	// Preferred display order; any other currencies follow alphabetically.
	priority := func(currency string) int {
		switch currency {
		case "RUB":
			return 0
		case "USD":
			return 1
		case "EUR":
			return 2
		case "ARS":
			return 3
		default:
			return 4
		}
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := priority(result[i].Currency), priority(result[j].Currency)
		if a != b {
			return a < b
		}
		return result[i].Currency < result[j].Currency
	})
	return result, nil
}
