package handlers

import (
	"testing"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
)

func TestBackupReconciliationBatch(t *testing.T) {
	h := financeTestHandler(t)
	day := validFinanceInput().PostDate
	post := func(offset int, reverse bool) {
		t.Helper()
		in := validFinanceInput()
		in.PostDate = day.AddDate(0, 0, offset)
		if reverse {
			in.CreditAccountID, in.DebitAccountID = in.DebitAccountID, in.CreditAccountID
		}
		if _, err := h.saveTransaction(2, in); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id int64, offset int, expected string) {
		t.Helper()
		if _, err := h.reconcileAccount(2, id, day.AddDate(0, 0, offset), expected, true); err != nil {
			t.Fatal(err)
		}
	}
	post(2, false)
	post(0, false)
	check(1, 2, "-200")
	check(2, 0, "100")
	check(1, -1, "0")
	check(1, 1, "-100")
	// The two backdated postings cancel out. Only checks whose history
	// changed must go stale, even if a newer check has the same date.
	post(1, false)
	post(1, true)
	check(1, 1, "-100")
	check(1, 2, "-200")
	check(2, 2, "200")
	check(3, 0, "0")
	want := []bool{true, false, false, true, false, false, false, false}
	data, err := h.exportBackup(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Reconciliations) != len(want) {
		t.Fatalf("got %d checks", len(data.Reconciliations))
	}
	for i, r := range data.Reconciliations {
		if r.Stale != want[i] {
			t.Fatalf("export check %d: %+v", i, r)
		}
	}
	target := financeTestHandler(t)
	clearFinanceForTest(t, target, 1)
	if _, err = target.restoreBackup(1, data, ""); err != nil {
		t.Fatal(err)
	}
	again, err := target.exportBackup(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Reconciliations) != len(want) {
		t.Fatal("lost reconciliations")
	}
	for i, r := range again.Reconciliations {
		if r.Stale != want[i] || !r.Date.Equal(data.Reconciliations[i].Date) {
			t.Fatalf("restored check %d: %+v", i, r)
		}
	}
}

func TestReconciliationStatesOriginalPrecision(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("UPDATE accounts SET account_type='INCOME' WHERE id=4"); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := h.db.Exec("INSERT INTO transactions(id,user_id,post_date,enter_date) VALUES (10,2,?,?)", day, day); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec("INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom) VALUES (2,10,4,-1,100000000),(2,10,1,1,100000000)"); err != nil {
		t.Fatal(err)
	}
	tx, err := h.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	points := []ledger.ReconciliationPoint{
		{AccountID: 4, Date: day, Expected: "0.00000001", Fraction: 100000000},
		{AccountID: 1, Date: day, Expected: "0", Fraction: 100},
		{AccountID: 4, Date: day.AddDate(0, 0, -1), Expected: "0", Fraction: 100},
		{AccountID: 4, Date: day, Expected: "0", Fraction: 100},
	}
	states, err := ledger.ReconciliationStates(tx, 2, points)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range points {
		single, err := ledger.ReconciliationState(tx, 2, p.AccountID, p.Date, p.Expected, p.Fraction)
		if err != nil || single != states[i] {
			t.Fatalf("check %d: %+v != %+v (%v)", i, single, states[i], err)
		}
	}
	if !states[0].Matches || states[1].Matches || !states[2].Matches || states[3].Difference != "0.00000001" {
		t.Fatalf("wrong precision or sign: %+v", states)
	}
	if _, err := ledger.ReconciliationStates(tx, 1, points); err == nil {
		t.Fatal("foreign account accepted")
	}
}
