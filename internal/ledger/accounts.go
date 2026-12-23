package ledger

import (
	"database/sql"
	"time"

	"github.com/evbogdanov/finforme/internal/models"
)

// EndOfDay is the exclusive calendar boundary for wall-clock DATETIME values.
func EndOfDay(day time.Time) string { return day.AddDate(0, 0, 1).Format(time.DateOnly) }

// Filter by posting date in the join so accounts without movements are retained.
const closingBalanceSQL = `COALESCE(SUM(CASE WHEN t.id IS NOT NULL THEN CAST(s.value_num AS DECIMAL(65,16)) * 100.0 / s.value_denom ELSE 0 END),0) / 100.0`
const closingAccountsSQL = ` FROM accounts a JOIN commodities c ON c.id=a.commodity_id
 LEFT JOIN splits s ON s.account_id=a.id AND s.user_id=a.user_id
 LEFT JOIN transactions t ON t.id=s.tx_id AND t.user_id=a.user_id AND t.post_date < ?
 WHERE a.user_id=? `

// Accounts returns individual ledger balances, before tree aggregation and display signs.
func (h Store) Accounts(userID int64, day time.Time) ([]*models.Account, error) {
	rows, err := h.db.Query(`SELECT a.id,a.name,a.account_type,a.commodity_id,a.commodity_scu,
 a.non_std_scu,a.parent_id,a.code,a.description,a.hidden,a.placeholder,`+closingBalanceSQL+`,c.mnemonic`+closingAccountsSQL+`
 GROUP BY a.id,a.name,a.account_type,a.commodity_id,a.commodity_scu,a.non_std_scu,a.parent_id,a.code,a.description,a.hidden,a.placeholder,c.mnemonic
 ORDER BY a.name`, EndOfDay(day), userID)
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
			&acc.Hidden, &acc.Placeholder, &acc.Balance, &acc.Currency)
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

		allAccounts = append(allAccounts, &acc)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return allAccounts, nil
}

type ActiveAccount struct {
	ID             int64
	Name, Currency string
	Balance        float64
}

func (h Store) ActiveAccounts(userID int64, day time.Time, limit int) ([]ActiveAccount, error) {
	rows, err := h.db.Query(`SELECT a.id,a.name,c.mnemonic,`+closingBalanceSQL+closingAccountsSQL+`
 AND a.account_type IN ('ASSET','BANK','CASH') AND a.hidden=0 AND t.id IS NOT NULL
 GROUP BY a.id,a.name,c.mnemonic ORDER BY MAX(t.post_date) DESC,a.id LIMIT ?`, EndOfDay(day), userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ActiveAccount
	for rows.Next() {
		var a ActiveAccount
		if err := rows.Scan(&a.ID, &a.Name, &a.Currency, &a.Balance); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

// CurrencyTotal contains independent totals for one account currency.
type CurrencyTotal struct {
	Currency                                                           string
	TotalAssets, TotalLiabilities, NetWorth, TotalIncome, TotalExpense float64
}

func (h Store) CurrencyTotals(userID int64, day time.Time) ([]CurrencyTotal, error) {
	rows, err := h.db.Query(`SELECT c.mnemonic,a.account_type,`+closingBalanceSQL+closingAccountsSQL+`
 AND a.account_type IN ('ASSET','BANK','CASH','LIABILITY','INCOME','EXPENSE')
 GROUP BY c.mnemonic,a.account_type ORDER BY c.mnemonic,a.account_type`, EndOfDay(day), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := make(map[string]*CurrencyTotal)
	for rows.Next() {
		var currency, kind string
		var amount float64
		if err := rows.Scan(&currency, &kind, &amount); err != nil {
			return nil, err
		}
		if totals[currency] == nil {
			totals[currency] = &CurrencyTotal{Currency: currency}
		}
		total := totals[currency]
		switch kind {
		case "ASSET", "BANK", "CASH":
			total.TotalAssets += amount
		case "LIABILITY":
			total.TotalLiabilities -= amount
		case "INCOME":
			total.TotalIncome -= amount
		case "EXPENSE":
			total.TotalExpense += amount
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]CurrencyTotal, 0, len(totals))
	for _, total := range totals {
		total.NetWorth = total.TotalAssets - total.TotalLiabilities
		result = append(result, *total)
	}
	return result, nil
}
