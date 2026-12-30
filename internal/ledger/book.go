package ledger

import "database/sql"

const ErrFinanceNotEmpty = ValidationError("Уже есть финансовые данные. Перед импортом сохраните резервную копию и самостоятельно удалите все финансовые данные в настройках.")
const ErrMultipleRoots = ValidationError("В файле несколько системных счетов ROOT. Допустим только один корневой счёт.")

// Check the underlying tables, including hidden accounts and history remaining
// after individual deletions. The sidebar can be empty in both cases.
func HasFinanceData(q interface {
	QueryRow(string, ...any) *sql.Row
}, userID int64) (bool, error) {
	var exists bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM accounts WHERE user_id=?)
		OR EXISTS(SELECT 1 FROM transactions WHERE user_id=?)
		OR EXISTS(SELECT 1 FROM splits WHERE user_id=?)
		OR EXISTS(SELECT 1 FROM transaction_history WHERE user_id=?)
		OR EXISTS(SELECT 1 FROM transaction_requests WHERE user_id=?)
		OR EXISTS(SELECT 1 FROM csv_import_batches WHERE user_id=?)
		OR EXISTS(SELECT 1 FROM gnucash_import_ids WHERE user_id=?)`,
		userID, userID, userID, userID, userID, userID, userID).Scan(&exists)
	return exists, err
}

// Serialize the emptiness check with every financial write, including a
// concurrent import of a different format. Never clear data during import.
func (h Store) BeginBookImport(userID int64) (*sql.Tx, error) {
	tx, err := h.BeginWrite(userID)
	if err != nil {
		return nil, err
	}
	exists, err := HasFinanceData(tx, userID)
	if err != nil || exists {
		tx.Rollback()
		if err != nil {
			return nil, err
		}
		return nil, ErrFinanceNotEmpty
	}
	return tx, nil
}

func CurrencyNamespace(s string) string {
	if s == "ISO4217" {
		return "CURRENCY"
	}
	return s
}
