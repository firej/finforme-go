package backup

import (
	"database/sql"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
)

type Reconciliation struct {
	AccountID int64     `json:"account_id"`
	Date      time.Time `json:"date"`
	Num       int64     `json:"numerator"`
	Denom     int64     `json:"denominator"`
	Stale     bool      `json:"stale"`
	CreatedAt time.Time `json:"created_at"`
}

func exportLedgerBackup(tx *sql.Tx, userID int64, data *Data) error {
	rows, err := tx.Query(`SELECT id,transaction_id,action,source,created_at,before_json,after_json,restored_id FROM transaction_history WHERE user_id=? ORDER BY id`, userID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var item ledger.HistoryEntry
		var b, a string
		if err := rows.Scan(&item.ID, &item.TransactionID, &item.Action, &item.Source, &item.CreatedAt, &b, &a, &item.RestoredID); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal([]byte(b), &item.Before); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal([]byte(a), &item.After); err != nil {
			rows.Close()
			return err
		}
		data.History = append(data.History, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = tx.Query(`SELECT transaction_id FROM transaction_checks WHERE user_id=? ORDER BY transaction_id`, userID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		data.Checked = append(data.Checked, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = tx.Query(`SELECT account_id,as_of,expected_num,expected_denom,ledger_hash,created_at FROM account_reconciliations WHERE user_id=? ORDER BY id`, userID)
	if err != nil {
		return err
	}
	hashes := []string{}
	for rows.Next() {
		var item Reconciliation
		var hash string
		if err := rows.Scan(&item.AccountID, &item.Date, &item.Num, &item.Denom, &hash, &item.CreatedAt); err != nil {
			rows.Close()
			return err
		}
		data.Reconciliations = append(data.Reconciliations, item)
		hashes = append(hashes, hash)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for i, item := range data.Reconciliations {
		out, err := ledger.ReconciliationState(tx, userID, item.AccountID, item.Date, amount.Decimal(item.Num, item.Denom), item.Denom)
		if err != nil {
			return err
		}
		data.Reconciliations[i].Stale = out.Fingerprint() != hashes[i]
	}
	return nil
}

// Reserve an ID from the same sequence as live transactions so a future
// posting cannot inherit deleted history. The row never leaves the import tx.
func reserveHistoryTransactionID(tx *sql.Tx, userID int64) (int64, error) {
	res, err := tx.Exec(`INSERT INTO transactions(user_id,post_date,enter_date) VALUES(?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`, userID)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(`DELETE FROM transactions WHERE user_id=? AND id=?`, userID, id)
	return id, err
}

func restoreLedgerBackup(tx *sql.Tx, userID int64, data *Data, accounts, transactions, commodities map[int64]int64) error {
	// All references are mapped through this backup's own entities, never through
	// live IDs supplied by a file. Missing historical accounts remain unrestorable.
	remap := func(original *ledger.Snapshot) (*ledger.Snapshot, error) {
		if original == nil {
			return nil, nil
		}
		s := *original
		s.Splits = append([]ledger.SnapshotPosting(nil), original.Splits...)
		if s.Date.IsZero() || s.Entered.IsZero() || s.Date.Year() < 1000 || s.Date.Year() > 9999 || s.Entered.Year() < 1000 || s.Entered.Year() > 9999 {
			return nil, ledger.ValidationError("Некорректная дата в истории")
		}
		if err := ledger.ValidateComment(&s.Comment); err != nil {
			return nil, err
		}
		for i, p := range s.Splits {
			if _, _, err := amount.Normalize(p.Num, p.Denom); err != nil {
				return nil, ledger.ValidationError(err.Error())
			}
			s.Splits[i].AccountID = accounts[p.AccountID]
			s.Splits[i].CommodityID = commodities[p.CommodityID]
			s.Splits[i].Amount = amount.Decimal(p.Num, p.Denom)
		}
		return &s, nil
	}
	// A restored_id can refer to a later event whose transaction was also
	// deleted. Resolve all IDs up front, keeping checks limited to live rows.
	historyIDs := maps.Clone(transactions)
	eventTxIDs := make([]int64, len(data.History))
	for i, item := range data.History {
		id := historyIDs[item.TransactionID]
		if id == 0 {
			var err error
			id, err = reserveHistoryTransactionID(tx, userID)
			if err != nil {
				return err
			}
			// Older imports lost some IDs. Never merge unrelated events
			// under zero, which also means "not restored" in restored_id.
			if item.TransactionID > 0 {
				historyIDs[item.TransactionID] = id
			}
		}
		eventTxIDs[i] = id
	}
	for i, item := range data.History {
		switch item.Action {
		case "create", "update", "delete", "restore":
		default:
			return ledger.ValidationError("Неизвестное действие в истории")
		}
		switch item.Source {
		case "ui", "api", "mcp", "import":
		default:
			return ledger.ValidationError("Неизвестный источник истории")
		}
		if item.CreatedAt.IsZero() {
			return ledger.ValidationError("Отсутствует дата истории")
		}
		before, err := remap(item.Before)
		if err != nil {
			return err
		}
		after, err := remap(item.After)
		if err != nil {
			return err
		}
		if item.Action == "delete" && (before == nil || len(before.Splits) == 0) {
			return ledger.ValidationError("Отсутствуют проводки удалённой операции")
		}
		restored := historyIDs[item.RestoredID]
		if item.RestoredID != 0 && restored == 0 {
			restored = -1
		}
		b, _ := json.Marshal(before)
		a, _ := json.Marshal(after)
		if _, err := tx.Exec(`INSERT INTO transaction_history(user_id,transaction_id,action,source,created_at,before_json,after_json,restored_id) VALUES(?,?,?,?,?,?,?,?)`, userID, eventTxIDs[i], item.Action, item.Source, item.CreatedAt, string(b), string(a), restored); err != nil {
			return err
		}
	}
	seen := map[int64]bool{}
	for _, oldID := range data.Checked {
		id := transactions[oldID]
		if id == 0 || seen[id] {
			return ledger.ValidationError("Некорректная отметка проверки в копии")
		}
		seen[id] = true
		if _, err := tx.Exec(`INSERT INTO transaction_checks(user_id,transaction_id,checked_at) VALUES(?,?,?)`, userID, id, time.Now().UTC()); err != nil {
			return err
		}
	}
	for _, item := range data.Reconciliations {
		id := accounts[item.AccountID]
		if id == 0 || item.Date.IsZero() || item.Date.Year() < 1000 || item.Date.Year() > 9999 || item.CreatedAt.IsZero() {
			return ledger.ValidationError("Некорректная сверка в копии")
		}
		if _, err := amount.Digits(item.Denom); err != nil {
			return ledger.ValidationError(err.Error())
		}
		out, err := ledger.ReconciliationState(tx, userID, id, item.Date, amount.Decimal(item.Num, item.Denom), item.Denom)
		if err != nil {
			return err
		}
		hash := out.Fingerprint()
		if item.Stale || !out.Matches {
			hash = strings.Repeat("0", 64)
		}
		if _, err := tx.Exec(`INSERT INTO account_reconciliations(user_id,account_id,as_of,expected_num,expected_denom,ledger_hash,created_at) VALUES(?,?,?,?,?,?,?)`, userID, id, item.Date, item.Num, item.Denom, hash, item.CreatedAt); err != nil {
			return err
		}
	}
	return nil
}
