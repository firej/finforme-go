package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/evbogdanov/finforme/internal/ledger"
)

type historySplit = ledger.SnapshotPosting
type transactionSnapshot = ledger.Snapshot
type transactionHistory = ledger.HistoryEntry

func (h *Handler) transactionHistory(userID, transactionID, beforeID int64) ([]transactionHistory, error) {
	return h.ledger().History(userID, transactionID, beforeID)
}

func (h *Handler) restoreDeletedTransaction(userID, historyID int64, source string) (int64, error) {
	return h.ledger().Restore(userID, historyID, source)
}

func financeSource(r *http.Request) string {
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return "api"
	}
	return "ui"
}
func (h *Handler) FinanceHistory(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	txID, _ := strconv.ParseInt(r.URL.Query().Get("transaction_id"), 10, 64)
	beforeID, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	items, err := h.transactionHistory(userID, txID, beforeID)
	if err != nil {
		http.Error(w, "Не удалось загрузить историю", 500)
		return
	}
	data := h.pageData(userID, "history")
	data["Title"] = "История изменений"
	data["History"] = items
	data["TransactionID"] = txID
	if len(items) == 50 {
		data["NextHistoryID"] = items[len(items)-1].ID
	}
	h.renderTemplate(w, "finance_history.html", data)
}
func (h *Handler) APITransactionRestore(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	id, err := strconv.ParseInt(r.FormValue("history_id"), 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Некорректный ID истории"))
		return
	}
	restored, err := h.restoreDeletedTransaction(userID, id, financeSource(r))
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"result": "ok", "id": restored})
}

func (h *Handler) APITransactionHistory(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	id, _ := strconv.ParseInt(r.URL.Query().Get("transaction_id"), 10, 64)
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	items, err := h.transactionHistory(userID, id, before)
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"history": items})
}
