package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/evbogdanov/finforme/internal/csvimport"
)

// FinanceImportCSV - страница импорта транзакций из CSV (GET)
func (h *Handler) FinanceImportCSV(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	accounts, err := h.getAccountsWithBalance(userID)
	if err != nil {
		http.Error(w, "Не удалось загрузить счета", 500)
		return
	}

	data := h.pageData(userID, "import_csv")
	data["Title"] = "Импорт транзакций из CSV"
	data["Accounts"] = accounts
	h.renderTemplate(w, "finance_import_csv.html", data)
}

func (h *Handler) APIImportCSVPreview(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	var req csvimport.PreviewRequest
	if !decodeCSVRequest(w, r, &req) {
		return
	}
	result, err := csvimport.Preview(r.Context(), h.db, userID, req)
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	json.NewEncoder(w).Encode(result)
}

func (h *Handler) APIImportCSVSave(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	var req csvimport.SaveRequest
	if !decodeCSVRequest(w, r, &req) {
		return
	}
	result, err := csvimport.Save(h.db, userID, req)
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	json.NewEncoder(w).Encode(result)
}

func decodeCSVRequest(w http.ResponseWriter, r *http.Request, req any) bool {
	w.Header().Set("Content-Type", "application/json")
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "Некорректный JSON: " + err.Error()})
		return false
	}
	return true
}
