package handlers

import (
	"fmt"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
)

type txListFilter = ledger.ListFilter

type transactionEntry struct {
	models.Transaction
	Splits []transactionPosting
}

type transactionPosting struct {
	models.Split
	AccountName    string
	CommodityID    int64
	Sign, Currency string
}

// Select a page of transactions before joining their postings. The list and
// detail endpoints read the same fields in one database snapshot.
func (h *Handler) readTransactions(userID int64, f txListFilter) ([]transactionEntry, error) {
	if f.Limit <= 0 {
		f.Limit = transactionPageSize
	}
	query := `SELECT t.id, t.user_id, t.post_date, t.enter_date, t.description, t.comment, t.tags
        FROM transactions t WHERE t.user_id = ?`
	args := []any{userID}
	if f.ID != 0 {
		query += " AND t.id = ?"
		args = append(args, f.ID)
	}
	if f.AccountID != 0 {
		query += ` AND EXISTS (SELECT 1 FROM splits fs WHERE fs.tx_id=t.id AND fs.user_id=t.user_id AND fs.account_id=?)`
		args = append(args, f.AccountID)
	}
	if !f.From.IsZero() {
		query += " AND t.post_date >= ?"
		args = append(args, f.From)
	}
	if !f.To.IsZero() {
		query += " AND t.post_date < ?"
		args = append(args, f.To.AddDate(0, 0, 1))
	}
	if f.Tag != "" {
		query += " AND t.tags LIKE ?"
		args = append(args, "%"+f.Tag+"%")
	}
	if f.Search != "" {
		query += " AND t.description LIKE ?"
		args = append(args, "%"+f.Search+"%")
	}
	query += " ORDER BY t.post_date DESC, t.id DESC LIMIT ? OFFSET ?"
	args = append(args, min(f.Limit, 500), max(f.Offset, 0))
	rows, err := h.db.Query(`
        SELECT t.id, t.post_date, t.enter_date, COALESCE(t.description,''), COALESCE(t.comment,''), COALESCE(t.tags,''),
            s.id, s.account_id, s.value_num, s.value_denom, a.name, a.commodity_id, COALESCE(c.sign,''), c.mnemonic
        FROM (`+query+`) t
        LEFT JOIN splits s ON s.tx_id=t.id AND s.user_id=t.user_id
        LEFT JOIN accounts a ON a.id=s.account_id AND a.user_id=t.user_id
        LEFT JOIN commodities c ON c.id=a.commodity_id
        ORDER BY t.post_date DESC, t.id DESC, s.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []transactionEntry
	for rows.Next() {
		var tx models.Transaction
		var p transactionPosting
		if err := rows.Scan(&tx.ID, &tx.PostDate, &tx.EnterDate, &tx.Description, &tx.Comment, &tx.Tags,
			&p.ID, &p.AccountID, &p.ValueNum, &p.ValueDenom, &p.AccountName, &p.CommodityID, &p.Sign, &p.Currency); err != nil {
			return nil, err
		}
		if p.ValueDenom <= 0 {
			return nil, fmt.Errorf("invalid split denominator for transaction %d", tx.ID)
		}
		if len(entries) == 0 || entries[len(entries)-1].ID != tx.ID {
			entries = append(entries, transactionEntry{Transaction: tx})
		}
		entry := &entries[len(entries)-1]
		entry.Splits = append(entry.Splits, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func (h *Handler) listTransactions(userID int64, f txListFilter) ([]map[string]any, error) {
	entries, err := h.readTransactions(userID, f)
	if err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0, len(entries))
	for _, tx := range entries {
		tags := []string{}
		for _, tag := range strings.Split(tx.Tags, ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				tags = append(tags, tag)
			}
		}
		splits := make([]map[string]any, 0, len(tx.Splits))
		for _, p := range tx.Splits {
			splits = append(splits, map[string]any{
				"account_id": p.AccountID, "account_name": p.AccountName,
				"amount":       float64(p.ValueNum) / float64(p.ValueDenom),
				"amount_exact": amount.Decimal(p.ValueNum, p.ValueDenom),
				"value_num":    p.ValueNum, "value_denom": p.ValueDenom, "currency": p.Currency,
			})
		}
		result = append(result, map[string]any{
			"id": tx.ID, "date": tx.PostDate.Format(time.DateOnly), "time": tx.PostDate.Format(time.TimeOnly),
			"description": tx.Description, "comment": tx.Comment, "tags": tags, "splits": splits,
		})
	}
	return result, nil
}

func (h *Handler) getTransaction(userID, txID int64) (*models.Transaction, []map[string]any, []map[string]any, error) {
	if txID <= 0 {
		return nil, nil, nil, nil
	}
	entries, err := h.readTransactions(userID, txListFilter{ID: txID, Limit: 1})
	if err != nil || len(entries) == 0 {
		return nil, nil, nil, err
	}
	tx := &entries[0]
	debit, credit := []map[string]any{}, []map[string]any{}
	for _, p := range tx.Splits {
		value := float64(p.ValueNum) / float64(p.ValueDenom)
		if value < 0 {
			value = -value
		}
		split := map[string]any{
			"id": p.ID, "account_id": p.AccountID, "account_name": p.AccountName,
			"value": value, "value_exact": strings.TrimPrefix(amount.Decimal(p.ValueNum, p.ValueDenom), "-"),
			"value_num": p.ValueNum, "value_denom": p.ValueDenom,
			"commodity_id": p.CommodityID, "commodity_sign": p.Sign, "commodity_mnemonic": p.Currency,
		}
		if p.ValueNum < 0 {
			credit = append(credit, split)
		} else {
			debit = append(debit, split)
		}
	}
	return &tx.Transaction, debit, credit, nil
}
