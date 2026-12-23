package handlers

import (
	"database/sql"
	"errors"
	"net/http"
)

const errFinanceNotEmpty = validationError("Уже есть финансовые данные. Перед импортом сохраните резервную копию и самостоятельно удалите все финансовые данные в настройках.")
const errMultipleRoots = validationError("В файле несколько системных счетов ROOT. Допустим только один корневой счёт.")

// Check the underlying tables, including hidden accounts and history remaining
// after individual deletions. The sidebar can be empty in both cases.
func hasFinanceData(q interface {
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
func (h *Handler) beginBookImport(userID int64) (*sql.Tx, error) {
	tx, err := h.beginFinanceWrite(userID)
	if err != nil {
		return nil, err
	}
	exists, err := hasFinanceData(tx, userID)
	if err != nil || exists {
		tx.Rollback()
		if err != nil {
			return nil, err
		}
		return nil, errFinanceNotEmpty
	}
	return tx, nil
}

// Fail early before accepting a large upload. beginBookImport rechecks under lock.
func (h *Handler) allowBookUpload(w http.ResponseWriter, userID int64) bool {
	exists, err := hasFinanceData(h.db, userID)
	if err != nil {
		writeBackupError(w, http.StatusInternalServerError, "Не удалось проверить наличие финансовых данных")
		return false
	}
	if exists {
		writeBackupError(w, http.StatusConflict, errFinanceNotEmpty.Error())
		return false
	}
	return true
}

func writeBookImportError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, errFinanceNotEmpty) {
		status = http.StatusConflict
	}
	writeBackupError(w, status, err.Error())
}
