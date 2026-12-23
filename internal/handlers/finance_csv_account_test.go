package handlers

import (
	"encoding/json"
	"testing"
)

func TestFinanceCSVAccountSelection(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.saveTransaction(2, validFinanceInput()); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"UPDATE accounts SET parent_id=6 WHERE id=2",
		"INSERT INTO accounts(id,user_id,name,account_type,commodity_id,commodity_scu,non_std_scu,parent_id,placeholder) VALUES(7,2,'Food','EXPENSE',1,100,0,4,0),(8,2,'Transport','EXPENSE',2,100,0,6,0)",
	} {
		if _, err := h.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name           string
		override, want int64
	}{
		{"Food", 0, 0},
		{" transport ", 0, 4},
		{" Container : FOOD ", 0, 2},
		{"Transport:Food", 0, 7},
		{"Bank USD", 0, 0},
		{"Bank RUB", 0, 0},
		{"Container", 0, 0},
		{"Other user's account", 0, 0},
		{"Unknown", 0, 0},
		{"", 0, 2},
		{"Food", 4, 4},
	}
	var rows []csvImportRow
	for _, c := range cases {
		rows = append(rows, csvImportRow{Date: "2026-09-05", Amount: -100, Description: "Purchase", Account: c.name, OtherID: c.override})
	}
	result := currencyPreview(t, h, 1, rows)
	var items []csvImportPreviewItem
	if err := json.Unmarshal(result["items"], &items); err != nil || len(items) != len(cases) {
		t.Fatal(err, result)
	}
	for i, item := range items {
		want := cases[i].want
		if item.Error != "" || item.UseImbalance || item.OtherAccountID != want || (item.AccountIssue != "") != (want == 0) || item.IsDuplicate != (i == 2) {
			t.Errorf("%q: %+v", cases[i].name, item)
		}
	}
	var paths map[int64]string
	if err := json.Unmarshal(result["account_paths"], &paths); err != nil || paths[2] != "Container:Food" || paths[7] != "Transport:Food" || len(paths) != 3 {
		t.Fatal(err, paths)
	}
	save := csvImportSaveItem{Date: items[0].Date, Amount: items[0].Amount, Description: "Manual", OtherAccountID: 7}
	if w := currencySave(t, h, 1, []csvImportSaveItem{save}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var count int
	if err := h.db.QueryRow("SELECT COUNT(*) FROM splits WHERE account_id=7 AND user_id=2").Scan(&count); err != nil || count != 1 {
		t.Fatal(err, count)
	}
}
