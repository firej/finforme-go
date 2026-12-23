package handlers

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/gorilla/mux"
)

func TestFinanceCreateRequestFormsAndMCP(t *testing.T) {
	h := financeTestHandler(t)
	cookie := authCookie(t, h, 2)
	formKey := func(modal bool) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := authRequest("GET", "/finance/transaction?account_id=1", nil, cookie)
		if modal {
			h.APITransactionFormGet(w, req)
		} else {
			h.FinanceTransaction(w, mux.SetURLVars(req, map[string]string{"account_id": "1"}))
		}
		m := regexp.MustCompile(`name="request_id" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
		if w.Code != 200 || len(m) != 2 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("missing form key or cache protection: %d %v", w.Code, w.Header())
		}
		return m[1]
	}
	key := formKey(true)
	next := formKey(false)
	if next == key || key == formKey(true) {
		t.Fatal("new form reused key")
	}
	values := url.Values{"request_id": {key}, "description": {"Purchase"}, "post_date": {"2026-09-05"}, "value": {"100.00"}, "debit_account": {"2"}, "credit_account": {"1"}, "comment": {""}, "post_time": {"00:00"}}
	post := func(status int) int64 {
		t.Helper()
		w := httptest.NewRecorder()
		h.APITransactionSave(w, authRequest("POST", "/api/v1/finance/transaction/save", values, cookie))
		if w.Code != status {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var result struct{ ID int64 }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.ID
	}
	id := post(200)
	if id == 0 || post(200) != id {
		t.Fatal("HTTP retry did not return original ID")
	}
	input := writeTransactionIn{RequestID: key, Description: "Purchase", Date: "2026-09-05", Amount: 100, FromAccountID: 1, ToAccountID: 2}
	_, out, err := h.mcpSaveTransaction(2, 0, input)
	if err != nil || out.ID != id {
		t.Fatal(out, err)
	}
	input.AmountExact = "100.01"
	if _, _, err = h.mcpSaveTransaction(2, 0, input); err == nil {
		t.Fatal("changed amount accepted")
	}
	values.Set("comment", "changed")
	post(400)
	values.Set("comment", "")
	values.Set("request_id", next)
	if post(200) == id {
		t.Fatal("new purchase suppressed")
	}
	values.Set("request_id", strings.Repeat("x", 129))
	post(400)
	values.Del("request_id")
	if post(200) == post(200) {
		t.Fatal("legacy creates were deduplicated")
	}
}

func TestFinanceCreateRequestConcurrent(t *testing.T) {
	h := financeTestHandler(t)
	in := validFinanceInput()
	in.RequestID = "same-sale"
	type result struct {
		id  int64
		err error
	}
	done := make(chan result, 2)
	for range 2 {
		go func() { id, err := h.saveTransaction(2, in); done <- result{id, err} }()
	}
	a, b := <-done, <-done
	if a.err != nil || b.err != nil || a.id == 0 || a.id != b.id {
		t.Fatal(a, b)
	}
	for table, want := range map[string]int{"transactions": 1, "splits": 2, "transaction_history": 1, "transaction_requests": 1} {
		var n int
		if err := h.db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE user_id=2").Scan(&n); err != nil || n != want {
			t.Fatal(table, n, err)
		}
	}
	if err := h.deleteTransaction(2, a.id, "api"); err != nil {
		t.Fatal(err)
	}
	if id, err := h.saveTransaction(2, in); err != nil || id != a.id {
		t.Fatal("retry after delete", id, err)
	}
	tx, err := h.beginFinanceWrite(2)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := deleteUserFinanceData(tx, 2); err != nil {
		t.Fatal(err)
	}
	if exists, err := hasFinanceData(tx, 2); err != nil || exists {
		t.Fatal("retained key after clearing book", err)
	}
}

func TestFinanceCreateRequestUserScope(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("INSERT INTO accounts(id,user_id,name,account_type,commodity_id,commodity_scu,non_std_scu,placeholder) VALUES(7,1,'Food','EXPENSE',1,100,0,0)"); err != nil {
		t.Fatal(err)
	}
	in := validFinanceInput()
	in.RequestID = "purchase-1"
	in.ValueText = "0"
	if _, err := h.saveTransaction(2, in); err == nil {
		t.Fatal("zero accepted")
	}
	in.ValueText = "100"
	first, err := h.saveTransaction(2, in)
	if err != nil {
		t.Fatal(err)
	}
	in.CreditAccountID, in.DebitAccountID = 5, 7
	second, err := h.saveTransaction(1, in)
	if err != nil || second == first {
		t.Fatal(second, err)
	}
	if id, err := h.saveTransaction(1, in); err != nil || id != second {
		t.Fatal(id, err)
	}
}
