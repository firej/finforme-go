package handlers

import (
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/gorilla/mux"
)

func TestFinanceReview(t *testing.T) {
	h := financeTestHandler(t)
	for _, q := range []string{
		"INSERT INTO transactions(id,user_id,post_date,enter_date,description) VALUES(1655,2,'2016-04-20 10:59:00','2016-04-20 10:59:00','')",
		"INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom) VALUES(2,1655,1,0,100)",
	} {
		if _, err := h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	cookie := authCookie(t, h, 2)
	call := func(action string, form url.Values, code int) string {
		t.Helper()
		method := "GET"
		if form != nil {
			method = "POST"
		}
		req := authRequest(method, "/finance/audit/1655/"+action, form, cookie)
		req = mux.SetURLVars(req, map[string]string{"id": "1655", "action": action})
		w := httptest.NewRecorder()
		h.RequireAuth(h.FinanceReview)(w, req)
		if w.Code != code {
			t.Fatalf("%d: %.300s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	token := func(body string) string {
		t.Helper()
		m := regexp.MustCompile(`name="confirmation" value="([a-f0-9]+)"`).FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatalf("missing confirmation: %.800s", body[max(0, len(body)-1000):])
		}
		return m[1]
	}
	contains := func(body string, words ...string) {
		t.Helper()
		for _, word := range words {
			if !strings.Contains(body, word) {
				t.Errorf("missing %q", word)
			}
		}
	}
	w := httptest.NewRecorder()
	h.FinanceAudit(w, authRequest("GET", "/finance/audit", nil, cookie))
	contains(w.Body.String(), "/finance/audit/1655/delete", "/finance/audit/1655/repair", "/finance/transaction/0/1655")
	w = httptest.NewRecorder()
	h.FinanceTransaction(w, mux.SetURLVars(authRequest("GET", "/finance/transaction/0/1655", nil, cookie), map[string]string{"account_id": "0", "tx_id": "1655"}))
	contains(w.Body.String(), "/finance/audit/1655/delete")
	del := call("delete", nil, 200)
	contains(del, "Без изменений", "восстановить эту операцию из истории не получится", "Подтвердить удаление")
	stale := token(del)
	contains(call("repair", nil, 200), "Проверить изменения", "Правильные проводки")
	form := url.Values{"step": {"preview"}, "account": {"1", "2"}, "value": {"-1,25", "1.24"}}
	contains(call("repair", form, 200), "Сумма проводок в одной валюте должна равняться нулю")
	form["value"][1] = "1.25"
	form["account"][1] = "5"
	contains(call("repair", form, 200), "Выберите доступный счёт")
	form["account"][1] = "2"
	preview := call("repair", form, 200)
	contains(preview, "-1.25 RUB", "&#43;1.25 RUB", "Подтвердить исправление")
	if got := splitSnapshot(t, h, 1655); len(got) != 1 || got[0].ValueNum != 0 {
		t.Fatal(got)
	}
	form.Set("confirmation", token(preview))
	form.Set("step", "confirm")
	form["account"][1] = "4"
	contains(call("repair", form, 200), "Данные изменились")
	form["account"][1] = "2"
	call("repair", form, 303)
	if got := splitSnapshot(t, h, 1655); len(got) != 2 || got[0].ValueNum != -125 || got[1].ValueNum != 125 {
		t.Fatal(got)
	}
	if r, err := h.auditFinance(t.Context(), 2, 1); err != nil || r.Total != 0 {
		t.Fatal(r, err)
	}
	confirm := url.Values{"step": {"confirm"}, "confirmation": {stale}}
	contains(call("delete", confirm, 200), "Данные изменились")
	del = call("delete", nil, 200)
	contains(del, "&#43;1.25 RUB", "-1.25 RUB")
	confirm.Set("confirmation", token(del))
	call("delete", confirm, 303)
	if got := splitSnapshot(t, h, 1655); len(got) != 0 {
		t.Fatal(got)
	}
	entries, err := h.transactionHistory(2, 1655, 0)
	if err != nil || len(entries) != 2 || entries[0].Action != "delete" || entries[1].Action != "update" || len(entries[1].Before.Splits) != 1 || len(entries[1].After.Splits) != 2 {
		t.Fatal(entries, err)
	}
}

func TestFinanceReviewSinglePosting(t *testing.T) {
	h := financeTestHandler(t)
	id, err := h.saveTransaction(2, validFinanceInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.db.Exec("DELETE FROM splits WHERE tx_id=? AND account_id=2", id); err != nil {
		t.Fatal(err)
	}
	store := h.ledger()
	if _, err = store.Preview(t.Context(), 1, id, true, nil); err == nil {
		t.Fatal("other user")
	}
	plan, err := store.Preview(t.Context(), 2, id, false, nil)
	if err != nil || len(plan.Rows) != 2 || plan.Rows[1].Value != "100" {
		t.Fatal(plan, err)
	}
	rows := []ledger.Correction{{AccountID: 1, Value: "-100"}, {AccountID: 2, Value: "100"}}
	plan, err = store.Preview(t.Context(), 2, id, false, rows)
	if err != nil || len(plan.Impacts) != 2 || plan.Impacts[0].Delta != "0" || plan.Impacts[1].Delta != "+100" {
		t.Fatal(plan, err)
	}
	if err = store.Confirm(2, id, false, rows, ""); err == nil {
		t.Fatal("missing confirmation")
	}
	if _, err = h.db.Exec("UPDATE transactions SET description='changed' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err = store.Confirm(2, id, false, rows, plan.Confirmation); err == nil {
		t.Fatal("stale confirmation")
	}
	if len(splitSnapshot(t, h, id)) != 1 {
		t.Fatal("unexpected write")
	}
}

func TestFinanceReviewDeleteZeroPosting(t *testing.T) {
	h := financeTestHandler(t)
	id, err := h.saveTransaction(2, validFinanceInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.db.Exec("DELETE FROM splits WHERE tx_id=? AND account_id=2", id); err != nil {
		t.Fatal(err)
	}
	if _, err = h.db.Exec("UPDATE splits SET value_num=0 WHERE tx_id=?", id); err != nil {
		t.Fatal(err)
	}
	store := h.ledger()
	plan, err := store.Preview(t.Context(), 2, id, true, nil)
	if err != nil || !plan.Invalid || len(plan.Impacts) != 1 || plan.Impacts[0].Delta != "0" {
		t.Fatal(plan, err)
	}
	if err = store.Confirm(2, id, true, nil, plan.Confirmation); err != nil {
		t.Fatal(err)
	}
	if r, err := h.auditFinance(t.Context(), 2, 1); err != nil || r.Total != 0 || r.Transactions != 0 || r.Splits != 0 {
		t.Fatal(r, err)
	}
	history, err := h.transactionHistory(2, id, 0)
	if err != nil || len(history) != 2 || history[0].Action != "delete" || history[0].Before.Splits[0].Num != 0 {
		t.Fatal(history, err)
	}
	if _, err := h.restoreDeletedTransaction(2, history[0].ID, "ui"); err == nil {
		t.Fatal("restored a zero posting")
	}
}
