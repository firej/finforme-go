package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
)

type validationError = ledger.ValidationError
type txSaveInput = ledger.SaveInput

func (h *Handler) ledger() ledger.Store { return ledger.NewStore(h.db) }
func (h *Handler) beginFinanceWrite(userID int64) (*sql.Tx, error) {
	return h.ledger().BeginWrite(userID)
}
func (h *Handler) saveTransaction(userID int64, in txSaveInput) (int64, error) {
	return h.ledger().Save(userID, in)
}
func (h *Handler) deleteTransaction(userID, txID int64, sources ...string) error {
	return h.ledger().Delete(userID, txID, sources...)
}
func (h *Handler) updateTransactionMetadataFrom(userID, id int64, date time.Time, description, tags string, comment *string, source string, clocks ...*string) error {
	return h.ledger().UpdateMetadata(userID, id, date, description, tags, comment, source, clocks...)
}

func writeFinanceError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	message := "Не удалось сохранить изменения. Попробуйте ещё раз."
	var invalid validationError
	if errors.As(err, &invalid) {
		status = http.StatusBadRequest
		message = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// Restrict to cents that float64 can represent exactly as integers. Reject
// non-finite, nonpositive, sub-cent and out-of-range amounts before conversion.
func transactionCents(value float64) (int64, error) {
	scaled := value * 100
	rounded := math.Round(scaled)
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 || rounded < 1 || rounded > (1<<53)-1 {
		return 0, validationError("Сумма должна быть положительной, не меньше 0,01 и не больше 90 071 992 547 409,90")
	}
	if value != rounded/100 {
		return 0, validationError("Укажите сумму с точностью до двух знаков после запятой")
	}
	return int64(rounded), nil
}

func (h *Handler) updateTransactionMetadata(userID, id int64, date time.Time, description, tags string, comment *string, clocks ...*string) error {
	return h.updateTransactionMetadataFrom(userID, id, date, description, tags, comment, "api", clocks...)
}
func (h *Handler) APITransactionMetadataSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeFinanceError(w, validationError("Не удалось прочитать форму"))
		return
	}
	userID, _ := h.getUserID(r)
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Некорректный ID транзакции"))
		return
	}
	date, err := time.Parse("2006-01-02", r.FormValue("post_date"))
	if err != nil {
		writeFinanceError(w, validationError("Некорректная дата"))
		return
	}
	if err := h.updateTransactionMetadataFrom(userID, id, date, r.FormValue("description"), r.FormValue("tags"), optionalFormComment(r), financeSource(r), optionalFormTime(r)); err != nil {
		writeFinanceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"result": "ok", "id": id})
}

// Omitted fields from older clients preserve comments; an explicit empty value clears them.
func optionalFormComment(r *http.Request) *string {
	if !r.PostForm.Has("comment") {
		return nil
	}
	value := r.PostForm.Get("comment")
	return &value
}

// Old postings can be more precise than today's currency settings. Keep them
// editable through metadata only rather than forcing a rounded replacement.
func transactionMetadataOnly(debit, credit []map[string]interface{}, currencies map[int64]*models.Commodity) bool {
	if len(debit) != 1 || len(credit) != 1 {
		return true
	}
	for _, split := range []map[string]interface{}{debit[0], credit[0]} {
		id, _ := split["commodity_id"].(int64)
		currency := currencies[id]
		if currency == nil {
			continue
		}
		text, _ := split["value_exact"].(string)
		if text == "" {
			value, _ := split["value"].(float64)
			text = strconv.FormatFloat(value, 'f', -1, 64)
		}
		if _, err := amount.Parse(text, int64(currency.Fraction)); err != nil {
			return true
		}
	}
	return false
}
