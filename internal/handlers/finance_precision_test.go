package handlers

import (
	"testing"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
)

func TestExactCancellationAcrossReportsAndJournal(t *testing.T) {
	h := financeTestHandler(t)
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Historical postings can carry different denominators for the same account.
	for i, p := range [][2]int64{{9007199254740991, 100}, {1, 100000000}, {-9007199254740991, 100}} {
		text := "purchase"
		if i == 2 {
			text = "refund"
		}
		r, err := h.db.Exec("INSERT INTO transactions(user_id,post_date,enter_date,description,tags) VALUES (2,?,?,?,'')", day, day, text)
		if err != nil {
			t.Fatal(err)
		}
		id, err := r.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.db.Exec("INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom) VALUES (2,?,1,?,?),(2,?,2,?,?)", id, -p[0], p[1], id, p[0], p[1]); err != nil {
			t.Fatal(err)
		}
	}
	report, err := h.periodReport(2, day, day)
	if err != nil || len(report.Totals) != 1 || report.Totals[0].Net != -1e-8 || len(report.Expense) != 1 || report.Expense[0].Amount != 1e-8 {
		t.Fatalf("period: %+v %v", report, err)
	}
	totals, err := h.ledger().CurrencyTotals(2, day)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range totals {
		if v.Currency == "RUB" {
			found = true
			if v.TotalExpense != 1e-8 || v.NetWorth != -1e-8 {
				t.Fatalf("currency totals: %+v", v)
			}
		}
	}
	if !found {
		t.Fatal("missing RUB total")
	}
	page, err := h.ledger().AccountPage(t.Context(), 2, 1, ledger.PageFilter{Search: "refund"})
	if err != nil || len(page.Rows) != 1 || page.Rows[0].Balance != -1e-8 {
		t.Fatalf("filtered balance: %+v %v", page, err)
	}
	active, err := h.ledger().ActiveAccounts(2, day, 5)
	if err != nil || len(active) != 1 || active[0].Balance != -1e-8 {
		t.Fatalf("active accounts: %+v %v", active, err)
	}
	capital, err := h.capitalHoldings(t.Context(), 2, day)
	if err != nil || len(capital) == 0 || capital[0].Assets != "-1/1000000" {
		t.Fatalf("capital: %+v %v", capital, err)
	}
}
