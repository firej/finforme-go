package handlers

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/evbogdanov/finforme/internal/ledger"
)

const errFinanceNotEmpty = ledger.ErrFinanceNotEmpty
const errMultipleRoots = ledger.ErrMultipleRoots

func hasFinanceData(db interface{ QueryRow(string, ...any) *sql.Row }, userID int64) (bool, error) {
	return ledger.HasFinanceData(db, userID)
}

// Fail early before accepting a large upload. BeginBookImport rechecks under lock.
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
