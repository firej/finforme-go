// Package reports builds financial reports for dashboard and MCP clients.
package reports

import (
	"database/sql"
	"sort"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
)

// CategoryAmount — сумма по одному счёту-категории
type CategoryAmount struct {
	exact       amount.Value
	AccountID   int64   `json:"account_id"`
	AccountName string  `json:"account_name"`
	Amount      float64 `json:"amount"`
	Currency    string  `json:"currency"`
}

// PeriodReport — отчёт по доходам и расходам за период
type PeriodReport struct {
	totals  map[string]currencySums
	From    string                `json:"from"`
	To      string                `json:"to"`
	Totals  []CurrencyPeriodTotal `json:"totals"`
	Income  []CategoryAmount      `json:"income"`
	Expense []CategoryAmount      `json:"expense"`
}

type CurrencyPeriodTotal struct {
	Currency     string  `json:"currency"`
	TotalIncome  float64 `json:"total_income"`
	TotalExpense float64 `json:"total_expense"`
	Net          float64 `json:"net"`
}

type currencySums struct{ income, expense amount.Value }

// Period aggregates income and expenses by account and currency.
// Both dates are inclusive. Callers pass the start of each calendar day.
func Period(db *sql.DB, userID int64, from, to time.Time) (*PeriodReport, error) {
	if to.Before(from) {
		return nil, ledger.ValidationError("Конец периода раньше начала")
	}
	rows, err := db.Query(`
		SELECT a.id, a.name, a.account_type, c.mnemonic, s.value_num,s.value_denom
		FROM splits s
		JOIN transactions t ON t.id = s.tx_id AND t.user_id = s.user_id
		JOIN accounts a ON a.id = s.account_id AND a.user_id = s.user_id
		JOIN commodities c ON c.id = a.commodity_id
		WHERE s.user_id = ?
		  AND a.account_type IN ('INCOME', 'EXPENSE')
		  AND t.post_date >= ? AND t.post_date < ?
		`, userID, from, to.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	report := &PeriodReport{
		From:    from.Format("2006-01-02"),
		To:      to.Format("2006-01-02"),
		Income:  []CategoryAmount{},
		Expense: []CategoryAmount{},
		Totals:  []CurrencyPeriodTotal{},
	}

	type category struct {
		CategoryAmount
		kind string
	}
	categories := map[int64]category{}
	for rows.Next() {
		var c category
		var num, den int64
		if err := rows.Scan(&c.AccountID, &c.AccountName, &c.kind, &c.Currency, &num, &den); err != nil {
			return nil, err
		}
		v, err := amount.Fraction(num, den)
		if err != nil {
			return nil, err
		}
		c.exact = categories[c.AccountID].exact.Add(v)
		categories[c.AccountID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	report.totals = map[string]currencySums{}
	for _, c := range categories {
		if c.exact.Sign() == 0 {
			continue
		}
		t := report.totals[c.Currency]
		if c.kind == models.AccountTypeIncome {
			c.exact = c.exact.Neg()
			t.income = t.income.Add(c.exact)
			c.Amount = c.exact.Float64()
			report.Income = append(report.Income, c.CategoryAmount)
		} else {
			t.expense = t.expense.Add(c.exact)
			c.Amount = c.exact.Float64()
			report.Expense = append(report.Expense, c.CategoryAmount)
		}
		report.totals[c.Currency] = t
	}
	for _, list := range [][]CategoryAmount{report.Income, report.Expense} {
		sort.Slice(list, func(i, j int) bool {
			cmp := list[i].exact.Abs().Cmp(list[j].exact.Abs())
			if cmp == 0 {
				return list[i].AccountID < list[j].AccountID
			}
			return cmp > 0
		})
	}
	for currency, t := range report.totals {
		report.Totals = append(report.Totals, CurrencyPeriodTotal{Currency: currency, TotalIncome: t.income.Float64(), TotalExpense: t.expense.Float64(), Net: t.income.Sub(t.expense).Float64()})
	}
	sort.Slice(report.Totals, func(i, j int) bool { return report.Totals[i].Currency < report.Totals[j].Currency })
	return report, nil
}

// MonthComparison returns the selected month and the preceding full month.
// For the current month only postings through today are included.
func MonthComparison(db *sql.DB, userID int64, month, now time.Time) (*PeriodReport, *PeriodReport, error) {
	previousStart, start, end := monthBounds(month, now)
	current, err := Period(db, userID, start, end)
	if err != nil {
		return nil, nil, err
	}
	previous, err := Period(db, userID, previousStart, start.AddDate(0, 0, -1))
	if err != nil {
		return nil, nil, err
	}
	return current, previous, nil
}

func monthBounds(month, now time.Time) (previousStart, start, end time.Time) {
	start = time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, month.Location())
	end = start.AddDate(0, 1, -1)
	if month.Year() == now.Year() && month.Month() == now.Month() {
		end = start.AddDate(0, 0, now.Day()-1)
	}
	return start.AddDate(0, -1, 0), start, end
}
