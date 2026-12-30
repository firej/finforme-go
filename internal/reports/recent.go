package reports

import (
	"context"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
)

type RecentTransaction struct {
	ID                                                        int64
	Description, PostDate, Currency, AccountName, AccountType string
	Amount                                                    float64
}

// RecentTransactions lists the latest incoming postings through the selected day.
func (h Dashboard) RecentTransactions(ctx context.Context, userID int64, day time.Time) ([]RecentTransaction, error) {
	rows, err := h.DB.QueryContext(ctx, `
		SELECT DISTINCT t.id, COALESCE(t.description,''), SUBSTR(CAST(t.post_date AS CHAR),1,10) AS post_date,
		       s.value_num,s.value_denom,
		       a.name AS account_name, a.account_type, c.mnemonic
		FROM transactions t
		JOIN splits s ON s.tx_id = t.id AND s.user_id = t.user_id
		JOIN accounts a ON a.id = s.account_id AND a.user_id = s.user_id
		JOIN commodities c ON c.id = a.commodity_id
		WHERE t.user_id = ? AND t.post_date < ?
		  AND a.account_type NOT IN ('ROOT','EQUITY')
		  AND s.value_num > 0
		ORDER BY t.post_date DESC, t.id DESC
		LIMIT 8
	`, userID, ledger.EndOfDay(day))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []RecentTransaction
	for rows.Next() {
		var t RecentTransaction
		var num, den int64
		if err := rows.Scan(&t.ID, &t.Description, &t.PostDate, &num, &den, &t.AccountName, &t.AccountType, &t.Currency); err != nil {
			return nil, err
		}
		v, err := amount.Fraction(num, den)
		if err != nil {
			return nil, err
		}
		t.Amount = v.Float64()
		if t.Description == "" {
			t.Description = "—"
		}
		result = append(result, t)
	}
	return result, rows.Err()
}
