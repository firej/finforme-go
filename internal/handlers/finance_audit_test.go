package handlers

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestFinanceAudit(t *testing.T) {
	h := financeTestHandler(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.db.Exec(q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	audit := func(page int) financeAudit {
		t.Helper()
		r, err := h.auditFinance(t.Context(), 2, page)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	html := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		h.RequireAuth(h.FinanceAudit)(w, authRequest("GET", "/finance/audit", nil, authCookie(t, h, 2)))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	const insertTx = "INSERT INTO transactions(id,user_id,post_date,enter_date,description) VALUES(?,?,'2026-09-05','2026-09-05',?)"
	const insertSplit = "INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom) VALUES(2,?,?,?,?)"
	for id, d := 1, 1; id <= 9; id, d = id+1, d*10 {
		exec(insertTx, id, 2, "exact")
		exec(insertSplit, id, 1, -1, 1)
		exec(insertSplit, id, 2, d, d)
	}
	exec(insertTx, 10, 2, "exchange")
	exec(insertSplit, 10, 1, -9000, 100)
	exec(insertSplit, 10, 3, 1, 1)
	if r := audit(1); r.Total != 0 || r.Mixed != 1 || r.Transactions != 10 || r.Splits != 20 || !strings.Contains(html(), "Нарушений не найдено") {
		t.Fatal(r)
	}

	exec(insertTx, 11, 2, "no splits")
	exec(insertTx, 12, 2, "one split")
	exec(insertSplit, 12, 1, 1, 1)
	exec(insertTx, 13, 2, "bad denominator")
	exec(insertSplit, 13, 1, 1, nil)
	exec(insertSplit, 13, 2, -1, 3)
	exec(insertTx, 14, 2, "wrong owner")
	exec(insertSplit, 14, 5, 50, 100)
	exec(insertSplit, 14, 1, -50, 100)
	exec(insertTx, 15, 2, "no currency")
	exec("UPDATE accounts SET commodity_id=NULL WHERE id=4")
	exec(insertSplit, 15, 4, 50, 100)
	exec(insertSplit, 15, 1, -50, 100)
	exec(insertTx, 16, 2, "tiny difference")
	exec(insertSplit, 16, 1, -1, 1)
	exec(insertSplit, 16, 2, 100000001, 100000000)
	exec(insertTx, 17, 2, "missing debit")
	exec(insertSplit, 17, 1, -10, 1)
	exec(insertSplit, 17, 3, -50, 100)
	exec(insertTx, 90871, 1, "private transaction")
	exec(insertSplit, 90871, 1, 1, 0)
	exec("UPDATE commodities SET fraction=30 WHERE id=2")
	r := audit(1)
	if r.Total != 12 || r.Transactions != 17 || r.Splits != 32 {
		t.Fatalf("%+v", r)
	}
	body := html()
	for _, s := range []string{"Операция №11", "Операция №12", "Операция №13", "Операция №14", "Операция №15", "Операция №16", "Операция №17", "Проводка №", "Счёт №4", "0,00000001 RUB", "Недопустимый знаменатель 0", "Недопустимый знаменатель 3", "Не указан знаменатель", "Некорректная точность валюты", "отсутствует или недоступен", "не связана с операцией", "Нет списания или зачисления"} {
		if !strings.Contains(body, s) {
			t.Errorf("missing %q", s)
		}
	}
	for _, s := range []string{"90871", "private transaction", "Other user's account", "Нарушений не найдено"} {
		if strings.Contains(body, s) {
			t.Errorf("unexpected %q", s)
		}
	}
	script, err := os.ReadFile("../../scripts/audit_finance.sql")
	if err != nil {
		t.Fatal(err)
	}
	queries := strings.Split(strings.TrimSpace(string(script)), ";")
	want := []int{3, 2, 3, 1, 1, 1, 1}
	if len(queries) != len(want)+1 {
		t.Fatal(len(queries))
	}
	for i, n := range want {
		var got int
		if err := h.db.QueryRow(queries[i]).Scan(&got); err != nil || got != n {
			t.Errorf("query %d: got %d want %d err %v", i, got, n, err)
		}
	}
	for id := 20; id < 70; id++ {
		exec(insertTx, id, 2, fmt.Sprint(id))
	}
	first, second := audit(1), audit(2)
	if first.Next != 2 || len(first.Issues) != 50 || second.Previous != 1 || second.Next != 0 || len(second.Issues) != 12 || second.Issues[11].TransactionID != 69 {
		t.Fatal(first, second)
	}
}

func TestFinanceAuditReadFailure(t *testing.T) {
	h := financeTestHandler(t)
	req := authRequest("GET", "/finance/audit", nil, authCookie(t, h, 2))
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	w := httptest.NewRecorder()
	h.FinanceAudit(w, req.WithContext(ctx))
	if w.Code != 500 || strings.Contains(w.Body.String(), "Нарушений не найдено") {
		t.Fatal(w.Code, w.Body.String())
	}
}
