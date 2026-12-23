package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
)

type reconciliationResult = ledger.Reconciliation

func (h *Handler) reconcileAccount(userID, accountID int64, date time.Time, expected string, save bool) (reconciliationResult, error) {
	return h.ledger().Reconcile(userID, accountID, date, expected, save)
}
func (h *Handler) latestReconciliation(userID, accountID int64) (*reconciliationResult, error) {
	return h.ledger().LatestReconciliation(userID, accountID)
}
func (h *Handler) setTransactionChecked(userID, id int64, checked bool) error {
	return h.ledger().SetChecked(userID, id, checked)
}

func (h *Handler) APIReconcileAccount(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	id, err := strconv.ParseInt(r.FormValue("account_id"), 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Некорректный счёт"))
		return
	}
	date, err := time.Parse("2006-01-02", r.FormValue("date"))
	if err != nil {
		writeFinanceError(w, validationError("Некорректная дата"))
		return
	}
	out, err := h.reconcileAccount(userID, id, date, r.FormValue("expected"), r.FormValue("save") == "true")
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
func (h *Handler) APITransactionCheck(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Некорректная операция"))
		return
	}
	checked, err := strconv.ParseBool(r.FormValue("checked"))
	if err != nil {
		writeFinanceError(w, validationError("Некорректная отметка"))
		return
	}
	if err := h.setTransactionChecked(userID, id, checked); err != nil {
		writeFinanceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
