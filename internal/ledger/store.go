package ledger

import "database/sql"

// Store scopes transaction changes and balance reads to a database.
type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) Store { return Store{db: db} }

// ValidationError — ошибка входных данных (API отдаёт её с кодом 400)
type ValidationError string

func (e ValidationError) Error() string { return string(e) }

// Serialize financial writes for one user before reading any validation state.
// UPDATE takes an InnoDB row lock even if the value does not change. It also
// works with SQLite in tests; RowsAffected is intentionally not used here.
func (h Store) BeginWrite(userID int64) (*sql.Tx, error) {
	tx, err := h.db.Begin()
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`UPDATE users SET id = id WHERE id = ?`, userID); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func deleteInTx(tx *sql.Tx, userID, txID int64, source string, before *Snapshot) error {
	// Сначала удаляем все splits, связанные с транзакцией
	if _, err := tx.Exec("DELETE FROM splits WHERE tx_id = ? AND user_id = ?", txID, userID); err != nil {
		return err
	}

	// Затем удаляем саму транзакцию
	result, err := tx.Exec("DELETE FROM transactions WHERE id = ? AND user_id = ?", txID, userID)
	if err != nil {
		return err
	}
	if rowsAffected, _ := result.RowsAffected(); rowsAffected == 0 {
		return ValidationError("Транзакция не найдена")
	}

	return RecordHistory(tx, userID, txID, "delete", source, before)
}
