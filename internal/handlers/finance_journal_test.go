package handlers

import (
	"reflect"
	"testing"

	"github.com/evbogdanov/finforme/internal/ledger"
)

func TestJournalFilteredWindows(t *testing.T) {
	h := financeTestHandler(t)
	day := validFinanceInput().PostDate
	// Insert in reverse date order. Alternate visible and hidden transactions,
	// with extra postings before and after the date range.
	ids := make([]int64, 212)
	for i := 211; i >= 1; i-- {
		when := day.AddDate(0, 0, i)
		description := "skip"
		if i%2 == 0 {
			description = "match"
		}
		res, err := h.db.Exec("INSERT INTO transactions(user_id,post_date,enter_date,description) VALUES(2,?,?,?)", when, day, description)
		if err != nil {
			t.Fatal(err)
		}
		ids[i], err = res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.db.Exec("INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom) VALUES (2,?,1,-1,4),(2,?,2,1,4)", ids[i], ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		sort                                   string
		offset, focus, wantOffset, first, size int
	}{
		{"desc", 0, 0, 0, 208, 50},
		{"asc", 0, 0, 0, 4, 50},
		{"asc", 7, 0, 7, 18, 50},
		{"desc", 50, 0, 50, 108, 50},
		{"desc", 999, 100, 50, 108, 50},
		{"asc", 0, 104, 50, 104, 50},
		{"desc", 999, 0, 100, 8, 3},
		{"asc", 999, 0, 100, 204, 3},
	} {
		f := ledger.PageFilter{
			Sort: tc.sort, Offset: tc.offset, Focus: ids[tc.focus],
			From: day.AddDate(0, 0, 4), To: day.AddDate(0, 0, 210), Search: "match",
		}
		p, err := h.ledger().AccountPage(t.Context(), 2, 1, f)
		if err != nil || p.Total != 103 || p.ExpenseCount != 103 || p.Expense != 25.75 || p.Offset != tc.wantOffset || len(p.Rows) != tc.size || p.HasMore != (tc.wantOffset+tc.size < 103) {
			t.Fatalf("%+v: %+v rows=%d err=%v", tc, p.PageStats, len(p.Rows), err)
		}
		cold, err := ledger.NewStore(h.db).AccountPage(t.Context(), 2, 1, f)
		if err != nil || !reflect.DeepEqual(p, cold) {
			t.Fatalf("cached and cold pages differ for %+v: %v", f, err)
		}
		step := 2
		if tc.sort == "desc" {
			step = -2
		}
		for j, row := range p.Rows {
			i := tc.first + step*j
			if row.ID != ids[i] || row.Balance != -float64(i)/4 || row.Expense != 0.25 {
				t.Fatalf("%+v row %d: %+v", tc, j, row)
			}
		}
	}
	if _, err := h.ledger().AccountPage(t.Context(), 2, 1, ledger.PageFilter{Search: "match", Focus: ids[5]}); err == nil {
		t.Fatal("filtered focus accepted")
	}
}

func TestJournalIncomeWithMixedSplits(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("UPDATE accounts SET account_type='INCOME' WHERE id=4"); err != nil {
		t.Fatal(err)
	}
	day := validFinanceInput().PostDate
	for i := 1; i <= 2; i++ {
		res, err := h.db.Exec("INSERT INTO transactions(user_id,post_date,enter_date) VALUES(2,?,?)", day, day)
		if err != nil {
			t.Fatal(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.db.Exec(`INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom)
 VALUES (2,?,4,-1,2),(2,?,4,-25,100),(2,?,4,1,4),(2,?,1,1,2)`, id, id, id, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, order := range []string{"asc", "desc"} {
		p, err := h.ledger().AccountPage(t.Context(), 2, 4, ledger.PageFilter{Sort: order})
		if err != nil || p.IncomeCount != 2 || p.ExpenseCount != 2 || p.Income != 1.5 || p.Expense != 0.5 || len(p.Rows) != 2 {
			t.Fatalf("%s: %+v %v", order, p, err)
		}
		for i, row := range p.Rows {
			want := float64(i+1) / 2
			if order == "desc" {
				want = 1.5 - want
			}
			if row.Balance != want || row.Income != 0.75 || row.Expense != 0.25 {
				t.Fatalf("%s: %+v", order, row)
			}
		}
	}
}

func TestJournalRevisionAcrossStores(t *testing.T) {
	h := financeTestHandler(t)
	writer := ledger.NewStore(h.db)
	in := validFinanceInput()
	first, err := writer.Save(2, in)
	if err != nil {
		t.Fatal(err)
	}
	filter := ledger.PageFilter{Search: in.Description}
	check := func(want float64, checked bool) {
		t.Helper()
		p, err := h.ledger().AccountPage(t.Context(), 2, 1, filter)
		if err != nil || p.Total != 1 || len(p.Rows) != 1 || p.Rows[0].ID != first || p.Rows[0].Balance != want || p.Expense != 100 || p.Rows[0].Checked != checked {
			t.Fatalf("want balance %v checked %v, got %+v: %v", want, checked, p, err)
		}
	}
	check(-100, false)
	if err := writer.SetChecked(2, first, true); err != nil {
		t.Fatal(err)
	}
	check(-100, true)
	if _, err := h.ledger().AccountPage(t.Context(), 1, 1, filter); err == nil {
		t.Fatal("cached page exposed to another user")
	}

	// A backdated transaction outside the search alters the opening balance.
	in.Description = "hidden"
	in.PostDate = in.PostDate.AddDate(0, 0, -1)
	in.Value = 25
	id, err := writer.Save(2, in)
	if err != nil {
		t.Fatal(err)
	}
	check(-125, true)
	check(-125, true)
	in.TxID = id
	in.Value = 50
	if _, err := writer.Save(2, in); err != nil {
		t.Fatal(err)
	}
	check(-150, true)
	if err := writer.UpdateMetadata(2, id, in.PostDate.AddDate(0, 0, 2), "hidden", "", nil, "ui"); err != nil {
		t.Fatal(err)
	}
	check(-100, true)
	if err := writer.UpdateMetadata(2, id, in.PostDate, filter.Search, "", nil, "ui"); err != nil {
		t.Fatal(err)
	}
	p, err := h.ledger().AccountPage(t.Context(), 2, 1, filter)
	if err != nil || p.Total != 2 || p.Expense != 150 || p.Rows[0].Balance != -150 {
		t.Fatal(p, err)
	}
	if err := writer.Delete(2, id); err != nil {
		t.Fatal(err)
	}
	check(-100, true)

	revision := func() int64 {
		t.Helper()
		var rev int64
		if err := h.db.QueryRow("SELECT ledger_revision FROM users WHERE id=2").Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	before := revision()
	tx, err := writer.BeginWrite(2)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if revision() != before {
		t.Fatal("rollback advanced journal revision")
	}
	check(-100, true)
}
