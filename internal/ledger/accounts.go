package ledger

import (
	"database/sql"
	"sort"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/models"
)

// EndOfDay is the exclusive calendar boundary for wall-clock DATETIME values.
func EndOfDay(day time.Time) string { return day.AddDate(0, 0, 1).Format(time.DateOnly) }

// Accumulate the original fractions, including legacy denominators. SQL
// division would silently use binary floats on SQLite.
func closingBalances(tx *sql.Tx, userID int64, day time.Time) (map[int64]amount.Value, error) {
	rows, err := tx.Query(`SELECT s.account_id,s.value_num,s.value_denom FROM splits s
 JOIN transactions t ON t.id=s.tx_id AND t.user_id=s.user_id
 WHERE s.user_id=? AND t.post_date<?`, userID, EndOfDay(day))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := map[int64]amount.Value{}
	for rows.Next() {
		var id, n, d int64
		if err := rows.Scan(&id, &n, &d); err != nil {
			return nil, err
		}
		value, err := amount.Fraction(n, d)
		if err != nil {
			return nil, err
		}
		totals[id] = totals[id].Add(value)
	}
	return totals, rows.Err()
}

// Accounts returns individual ledger balances, before tree aggregation and display signs.
func (h Store) Accounts(userID int64, day time.Time) ([]*models.Account, error) {
	tx, err := h.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	balances, err := closingBalances(tx, userID, day)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT a.id,a.name,a.account_type,a.commodity_id,a.commodity_scu,
 a.non_std_scu,a.parent_id,a.code,a.description,a.hidden,a.placeholder,c.mnemonic
 FROM accounts a JOIN commodities c ON c.id=a.commodity_id WHERE a.user_id=? ORDER BY a.name,a.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	allAccounts := make([]*models.Account, 0)

	for rows.Next() {
		var acc models.Account
		var parentID sql.NullInt64
		var code, description sql.NullString

		err := rows.Scan(&acc.ID, &acc.Name, &acc.AccountType, &acc.CommodityID,
			&acc.CommoditySCU, &acc.NonStdSCU, &parentID, &code, &description,
			&acc.Hidden, &acc.Placeholder, &acc.Currency)
		if err != nil {
			return nil, err
		}

		if parentID.Valid {
			acc.ParentID = &parentID.Int64
		}
		if code.Valid {
			acc.Code = code.String
		}
		if description.Valid {
			acc.Description = description.String
		}

		acc.SetBalance(balances[acc.ID])
		allAccounts = append(allAccounts, &acc)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return allAccounts, tx.Commit()
}

type ActiveAccount struct {
	ID             int64
	Name, Currency string
	Balance        float64
}

func (h Store) ActiveAccounts(userID int64, day time.Time, limit int) ([]ActiveAccount, error) {
	rows, err := h.db.Query(`SELECT active.id,active.name,active.mnemonic,s.value_num,s.value_denom
 FROM (SELECT a.id,a.name,c.mnemonic,MAX(t.post_date) AS latest
 FROM accounts a JOIN commodities c ON c.id=a.commodity_id
 JOIN splits s ON s.account_id=a.id AND s.user_id=a.user_id
 JOIN transactions t ON t.id=s.tx_id AND t.user_id=a.user_id
 WHERE a.user_id=? AND t.post_date<? AND a.account_type IN ('ASSET','BANK','CASH') AND a.hidden=0
 GROUP BY a.id,a.name,c.mnemonic ORDER BY latest DESC,a.id LIMIT ?) active
 JOIN splits s ON s.account_id=active.id AND s.user_id=?
 JOIN transactions t ON t.id=s.tx_id AND t.user_id=s.user_id AND t.post_date<?
 ORDER BY active.latest DESC,active.id`, userID, EndOfDay(day), limit, userID, EndOfDay(day))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ActiveAccount
	var total amount.Value
	for rows.Next() {
		var a ActiveAccount
		var n, d int64
		if err := rows.Scan(&a.ID, &a.Name, &a.Currency, &n, &d); err != nil {
			return nil, err
		}
		v, err := amount.Fraction(n, d)
		if err != nil {
			return nil, err
		}
		if len(result) == 0 || result[len(result)-1].ID != a.ID {
			if len(result) > 0 {
				result[len(result)-1].Balance = total.Float64()
			}
			result = append(result, a)
			total = amount.Value{}
		}
		total = total.Add(v)
	}
	if len(result) > 0 {
		result[len(result)-1].Balance = total.Float64()
	}
	return result, rows.Err()
}

// CurrencyTotal contains independent totals for one account currency.
type CurrencyTotal struct {
	Currency                                                           string
	TotalAssets, TotalLiabilities, NetWorth, TotalIncome, TotalExpense float64
}

func (h Store) CurrencyTotals(userID int64, day time.Time) ([]CurrencyTotal, error) {
	accounts, err := h.Accounts(userID, day)
	if err != nil {
		return nil, err
	}
	type sums struct{ assets, debt, income, expense amount.Value }
	totals := map[string]sums{}
	for _, a := range accounts {
		t := totals[a.Currency]
		v := a.ExactBalance()
		switch a.AccountType {
		case "ASSET", "BANK", "CASH":
			t.assets = t.assets.Add(v)
		case "LIABILITY":
			t.debt = t.debt.Sub(v)
		case "INCOME":
			t.income = t.income.Sub(v)
		case "EXPENSE":
			t.expense = t.expense.Add(v)
		default:
			continue
		}
		totals[a.Currency] = t
	}
	result := make([]CurrencyTotal, 0, len(totals))
	for currency, t := range totals {
		result = append(result, CurrencyTotal{Currency: currency, TotalAssets: t.assets.Float64(), TotalLiabilities: t.debt.Float64(), TotalIncome: t.income.Float64(), TotalExpense: t.expense.Float64(), NetWorth: t.assets.Sub(t.debt).Float64()})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Currency < result[j].Currency })
	return result, nil
}
