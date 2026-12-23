// Package reports builds financial reports for dashboard and MCP clients.
package reports

import (
	"database/sql"
	"sort"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
)

// CategoryAmount — сумма по одному счёту-категории
type CategoryAmount struct {
	AccountID   int64   `json:"account_id"`
	AccountName string  `json:"account_name"`
	Amount      float64 `json:"amount"`
	Currency    string  `json:"currency"`
}

// PeriodReport — отчёт по доходам и расходам за период
type PeriodReport struct {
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

// Period aggregates income and expenses by account and currency.
// Both dates are inclusive. Callers pass the start of each calendar day.
func Period(db *sql.DB, userID int64, from, to time.Time) (*PeriodReport, error) {
	if to.Before(from) {
		return nil, ledger.ValidationError("Конец периода раньше начала")
	}
	rows, err := db.Query(`
		SELECT a.id, a.name, a.account_type, c.mnemonic, SUM(CAST(s.value_num AS DECIMAL(65,16)) * 100.0 / s.value_denom)
		FROM splits s
		JOIN transactions t ON t.id = s.tx_id AND t.user_id = s.user_id
		JOIN accounts a ON a.id = s.account_id AND a.user_id = s.user_id
		JOIN commodities c ON c.id = a.commodity_id
		WHERE s.user_id = ?
		  AND a.account_type IN ('INCOME', 'EXPENSE')
		  AND t.post_date >= ? AND t.post_date < ?
		GROUP BY a.id, a.name, a.account_type, c.mnemonic
		HAVING SUM(CAST(s.value_num AS DECIMAL(65,16)) * 100.0 / s.value_denom) <> 0
		ORDER BY ABS(SUM(CAST(s.value_num AS DECIMAL(65,16)) * 100.0 / s.value_denom)) DESC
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

	totals := make(map[string]*CurrencyPeriodTotal)
	for rows.Next() {
		var id int64
		var valueNum float64
		var name, accountType, currency string
		if err := rows.Scan(&id, &name, &accountType, &currency, &valueNum); err != nil {
			return nil, err
		}
		amount := valueNum / 100.0
		if totals[currency] == nil {
			totals[currency] = &CurrencyPeriodTotal{Currency: currency}
		}
		total := totals[currency]

		switch accountType {
		case models.AccountTypeIncome:
			// Доход хранится отрицательным (кредит) — инвертируем в положительный
			amount = -amount
			report.Income = append(report.Income, CategoryAmount{
				AccountID: id, AccountName: name, Amount: amount, Currency: currency,
			})
			total.TotalIncome += amount
		case models.AccountTypeExpense:
			report.Expense = append(report.Expense, CategoryAmount{
				AccountID: id, AccountName: name, Amount: amount, Currency: currency,
			})
			total.TotalExpense += amount
		}
	}
	for _, total := range totals {
		total.Net = total.TotalIncome - total.TotalExpense
		report.Totals = append(report.Totals, *total)
	}
	sort.Slice(report.Totals, func(i, j int) bool { return report.Totals[i].Currency < report.Totals[j].Currency })

	return report, rows.Err()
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
