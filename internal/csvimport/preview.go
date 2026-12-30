// Package csvimport previews and saves statement rows parsed by the CSV client.
package csvimport

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
)

// Row - одна строка для превью/сохранения
type Row struct {
	AmountExact string  `json:"amount_exact,omitempty"`
	Currency    string  `json:"currency,omitempty"`
	Date        string  `json:"date"`   // YYYY-MM-DD
	Amount      float64 `json:"amount"` // знаковая сумма со стороны source_account
	Description string  `json:"description"`
	Account     string  `json:"account,omitempty"`
	OtherID     int64   `json:"other_account_id,omitempty"`
}

// PreviewRequest - запрос для превью
type PreviewRequest struct {
	SourceAccountID int64 `json:"source_account_id"`
	Rows            []Row `json:"rows"`
}

// PreviewItem - результат превью одной строки
type PreviewItem struct {
	AmountExact       string  `json:"amount_exact,omitempty"`
	Currency          string  `json:"currency,omitempty"`
	Index             int     `json:"index"`
	Date              string  `json:"date"`
	Amount            float64 `json:"amount"`
	Description       string  `json:"description"`
	OtherAccountID    int64   `json:"other_account_id"`
	AccountIssue      string  `json:"account_issue,omitempty"`
	OtherAccountName  string  `json:"other_account_name"`
	UseImbalance      bool    `json:"use_imbalance,omitempty"`
	PossibleDuplicate bool    `json:"possible_duplicate,omitempty"`
	IsDuplicate       bool    `json:"is_duplicate"`
	ExistingTxID      int64   `json:"existing_tx_id,omitempty"`
	Error             string  `json:"error,omitempty"`
}

type PreviewResult struct {
	Items                []PreviewItem    `json:"items"`
	AccountPaths         map[int64]string `json:"account_paths"`
	ImbalanceAccountID   int64            `json:"imbalance_account_id"`
	ImbalanceAccountName string           `json:"imbalance_account_nm"`
	SourceAccountID      int64            `json:"source_account_id"`
	SourceAccountName    string           `json:"source_account_name"`
	SourceCommodityID    int64            `json:"source_commodity_id"`
	SourceCurrency       string           `json:"source_currency"`
}

const maxRows = 10000

// Preview resolves accounts and matches historical transactions without writing.
func Preview(ctx context.Context, db *sql.DB, userID int64, req PreviewRequest) (*PreviewResult, error) {
	if len(req.Rows) > maxRows {
		return nil, ledger.ValidationError("Не более 10000 строк за один импорт")
	}
	book, err := loadAccounts(db, userID, req.SourceAccountID)
	if err != nil {
		return nil, err
	}
	srcAcc := book.source
	history, err := loadHistory(ctx, db, userID, srcAcc.ID, req.Rows)
	if err != nil {
		return nil, err
	}

	accountIDs, paths := book.accountIndex()
	items := make([]PreviewItem, 0, len(req.Rows))
	for i, row := range req.Rows {
		item := PreviewItem{
			Index:       i,
			AmountExact: row.AmountExact,
			Date:        row.Date,
			Amount:      row.Amount,
			Description: strings.TrimSpace(row.Description),
			Currency:    row.Currency,
		}

		// Валидируем дату
		if _, err := time.Parse("2006-01-02", row.Date); err != nil {
			item.Error = "Неверный формат даты"
			items = append(items, item)
			continue
		}

		valueNum, err := amountUnits(row.Amount, srcAcc.Fraction, row.AmountExact)
		if err != nil {
			item.Error = err.Error()
			items = append(items, item)
			continue
		}
		if err := validateCurrency(row.Currency, srcAcc.Currency); err != nil {
			item.Error = err.Error()
			items = append(items, item)
			continue
		}
		item.AmountExact = amount.Decimal(valueNum, srcAcc.Fraction)
		item.Amount = float64(valueNum) / float64(srcAcc.Fraction)
		otherID := row.OtherID
		if name := strings.TrimSpace(row.Account); otherID == 0 && name != "" {
			id, found := accountIDs[accountKey(name)]
			if !found {
				item.AccountIssue = fmt.Sprintf("Счёт «%s» не найден в валюте выписки", name)
			} else if id == 0 {
				item.AccountIssue = fmt.Sprintf("Несколько счетов «%s»", name)
			}
			if item.AccountIssue != "" {
				// A movement can still be a possible duplicate. Do not consume an exact match.
				history.match(&item, valueNum, srcAcc.Fraction)
				items = append(items, item)
				continue
			}
			otherID = id
		}
		if otherID == 0 {
			otherID = history.suggestions[item.Description]
			other, ok := book.accounts[otherID]
			if !ok || other.CommodityID != srcAcc.CommodityID || other.Placeholder != 0 || other.ID == srcAcc.ID {
				otherID = book.imbalance.ID
			}
		}
		item.OtherAccountID = otherID
		if otherID == 0 {
			item.UseImbalance = true
			item.OtherAccountName = book.imbalance.Name
		} else if other, ok := book.accounts[otherID]; !ok {
			item.Error = "Второй счёт не найден"
		} else {
			item.OtherAccountName = other.Name
			if other.CommodityID != srcAcc.CommodityID {
				item.Error = "В CSV второй счёт должен быть в валюте исходного счёта"
			}
			if other.Placeholder != 0 || otherID == srcAcc.ID {
				item.Error = "Выберите другой конечный счёт"
			}
		}
		if item.Error == "" {
			history.match(&item, valueNum, srcAcc.Fraction)
		}

		items = append(items, item)
	}

	return &PreviewResult{
		Items:                items,
		AccountPaths:         paths,
		ImbalanceAccountID:   book.imbalance.ID,
		ImbalanceAccountName: book.imbalance.Name,
		SourceAccountID:      srcAcc.ID,
		SourceAccountName:    srcAcc.Name,
		SourceCommodityID:    srcAcc.CommodityID,
		SourceCurrency:       srcAcc.Currency,
	}, nil
}
