package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/backup"
)

const backupMaxUploadSize = 64 << 20

func (h *Handler) exportBackup(userID int64) (*backup.Data, error) {
	return backup.Export(h.db, userID)
}

func (h *Handler) restoreBackup(userID int64, data *backup.Data, mode string) (*backup.RestoreResult, error) {
	return backup.Restore(h.db, userID, data, mode)
}

// APIExportJSON отдаёт полную резервную копию данных пользователя JSON-файлом.
func (h *Handler) APIExportJSON(w http.ResponseWriter, r *http.Request) {
	userID, authenticated := h.getUserID(r)
	if !authenticated {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	data, err := h.exportBackup(userID)
	if err != nil {
		log.Printf("ERROR building backup for user %d: %v", userID, err)
		http.Error(w, "Не удалось сформировать резервную копию", http.StatusInternalServerError)
		return
	}

	filename := fmt.Sprintf("finforme-backup-%s.json", time.Now().Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		// Заголовки уже отправлены — остаётся только залогировать
		log.Printf("ERROR writing backup for user %d: %v", userID, err)
	}
}

// APIImportJSON восстанавливает данные из резервной копии.
// Файл принимается либо как multipart-поле "file", либо как тело запроса.
// Восстановление возможно только в пустую книгу.
func (h *Handler) APIImportJSON(w http.ResponseWriter, r *http.Request) {
	userID, authenticated := h.getUserID(r)
	if !authenticated {
		writeBackupError(w, http.StatusUnauthorized, "Not authenticated")
		return
	}

	if !h.allowBookUpload(w, userID) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, backupMaxUploadSize+(1<<20))
	body, mode, err := readBackupRequest(r)
	if err != nil {
		writeBackupError(w, http.StatusBadRequest, err.Error())
		return
	}

	var data backup.Data
	if err := json.Unmarshal(body, &data); err != nil {
		writeBackupError(w, http.StatusBadRequest, "Не удалось разобрать JSON: "+err.Error())
		return
	}

	result, err := h.restoreBackup(userID, &data, mode)
	if err != nil {
		var vErr validationError
		if errors.As(err, &vErr) {
			writeBookImportError(w, vErr)
			return
		}
		log.Printf("ERROR restoring backup for user %d: %v", userID, err)
		writeBackupError(w, http.StatusInternalServerError, "Не удалось восстановить данные")
		return
	}

	log.Printf("User %d restored backup (mode=%s): %d accounts, %d transactions, %d splits",
		userID, mode, result.Accounts, result.Transactions, result.Splits)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"result":       "ok",
		"mode":         mode,
		"accounts":     result.Accounts,
		"transactions": result.Transactions,
		"splits":       result.Splits,
	})
}

// readBackupRequest достаёт содержимое файла резервной копии и режим восстановления.
func readBackupRequest(r *http.Request) ([]byte, string, error) {
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	mode := "empty"

	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			return nil, "", validationError("Не удалось разобрать форму")
		}
		if m := r.FormValue("mode"); m != "" {
			mode = m
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			return nil, "", validationError("Файл резервной копии не выбран")
		}
		defer file.Close()
		if header.Size > backupMaxUploadSize {
			return nil, "", validationError("Файл слишком большой (максимум 64 МБ)")
		}
		body, err := io.ReadAll(io.LimitReader(file, backupMaxUploadSize+1))
		if err != nil {
			return nil, "", validationError("Не удалось прочитать файл")
		}
		if len(body) > backupMaxUploadSize {
			return nil, "", validationError("Файл слишком большой (максимум 64 МБ)")
		}
		mode = backup.NormalizeMode(mode)
		if mode == "" {
			return nil, "", validationError("Неизвестный режим восстановления")
		}
		return body, mode, nil
	}

	if m := r.URL.Query().Get("mode"); m != "" {
		mode = m
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, backupMaxUploadSize+1))
	if err != nil {
		return nil, "", validationError("Не удалось прочитать запрос")
	}
	if len(body) > backupMaxUploadSize {
		return nil, "", validationError("Файл слишком большой (максимум 64 МБ)")
	}
	if len(body) == 0 {
		return nil, "", validationError("Пустой запрос: нужен файл резервной копии")
	}
	mode = backup.NormalizeMode(mode)
	if mode == "" {
		return nil, "", validationError("Неизвестный режим восстановления")
	}
	return body, mode, nil
}

func writeBackupError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": message})
}

// deleteUserFinanceData удаляет все счета, транзакции и сплиты пользователя
func deleteUserFinanceData(tx *sql.Tx, userID int64) error {
	for _, table := range []string{"gnucash_import_ids", "transaction_history", "csv_import_batches", "transaction_requests", "transaction_checks", "account_reconciliations"} {
		if _, err := tx.Exec("DELETE FROM "+table+" WHERE user_id=?", userID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM splits WHERE user_id = ?", userID); err != nil {
		return fmt.Errorf("failed to delete splits: %w", err)
	}
	if _, err := tx.Exec("DELETE FROM transactions WHERE user_id = ?", userID); err != nil {
		return fmt.Errorf("failed to delete transactions: %w", err)
	}
	// Обнуляем parent_id, иначе удаление упрётся в внешний ключ accounts.parent_id
	if _, err := tx.Exec("UPDATE accounts SET parent_id = NULL WHERE user_id = ?", userID); err != nil {
		return fmt.Errorf("failed to clear parent_id: %w", err)
	}
	if _, err := tx.Exec("DELETE FROM accounts WHERE user_id = ?", userID); err != nil {
		return fmt.Errorf("failed to delete accounts: %w", err)
	}
	return nil
}
