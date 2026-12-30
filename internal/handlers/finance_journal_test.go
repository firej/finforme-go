package handlers

import (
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
		{"asc", 7, 0, 7, 18, 50},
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
