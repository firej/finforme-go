package handlers

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/evbogdanov/finforme/internal/csvimport"
)

func TestCSVBatchRollbackAndHistory(t *testing.T) {
	h := financeTestHandler(t)
	req := csvimport.SaveRequest{RequestID: "batch", SourceAccountID: 1, Items: make([]csvimport.SaveItem, 181)}
	for i := range req.Items {
		req.Items[i] = csvimport.SaveItem{Description: fmt.Sprintf("row %d", i), Date: "2026-09-05", AmountExact: "-1.25", OtherAccountID: 2}
	}
	// The error follows two complete batches.
	req.Items[180].OtherAccountID = 5
	if _, err := csvimport.Save(h.db, 2, req); err == nil {
		t.Fatal("foreign account accepted")
	}
	for _, table := range []string{"transactions", "splits", "transaction_history", "csv_import_batches"} {
		var count int
		if err := h.db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE user_id=2").Scan(&count); err != nil || count != 0 {
			t.Fatalf("rollback %s: %d %v", table, count, err)
		}
	}
	req.Items[180].OtherAccountID = 4
	req.Items[180].AmountExact = "3.75"
	for _, retry := range []bool{false, true} {
		result, err := csvimport.Save(h.db, 2, req)
		if err != nil || result.AlreadyImported != retry || result.Saved != len(req.Items) {
			t.Fatal(result, err)
		}
	}
	var count int
	if err := h.db.QueryRow("SELECT COUNT(*) FROM transaction_history WHERE user_id=2").Scan(&count); err != nil || count != len(req.Items) {
		t.Fatal(count, err)
	}
	for _, i := range []int{0, 89, 90, 179, 180} {
		item := req.Items[i]
		var id int64
		if err := h.db.QueryRow("SELECT id FROM transactions WHERE user_id=2 AND description=?", item.Description).Scan(&id); err != nil {
			t.Fatal(err)
		}
		// Editing captures an independent snapshot of the stored transaction.
		if err := h.ledger().UpdateMetadata(2, id, validFinanceInput().PostDate, "updated", "", nil, "ui"); err != nil {
			t.Fatal(err)
		}
		history, err := h.transactionHistory(2, id, 0)
		if err != nil || len(history) != 2 {
			t.Fatal(history, err)
		}
		created := history[1]
		if created.Action != "create" || created.Source != "import" || created.Before != nil || created.After == nil || !reflect.DeepEqual(created.After, history[0].Before) {
			t.Fatalf("row %d: %+v", i, history)
		}
		splits := created.After.Splits
		if len(splits) != 2 || splits[0].AccountID != 1 || splits[1].AccountID != item.OtherAccountID || splits[0].Amount != item.AmountExact || splits[1].Num != -splits[0].Num {
			t.Fatalf("row %d: %+v", i, splits)
		}
	}
}

func TestCSVHistoryOutsideStatement(t *testing.T) {
	h := financeTestHandler(t)
	prefix := strings.Repeat("я", 64)
	in := validFinanceInput()
	in.Description = prefix + "A"
	day := in.PostDate
	post := func(offset int, source, other int64, description string) int64 {
		t.Helper()
		in.PostDate = day.AddDate(0, 0, offset)
		in.CreditAccountID, in.DebitAccountID = source, other
		in.Description = description
		id, err := h.saveTransaction(2, in)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	post(-1, 1, 2, prefix+"A")
	id := post(0, 1, 2, prefix+"A")
	post(1, 1, 4, prefix+"A")
	post(2, 1, 2, prefix+"B")
	post(3, 4, 2, prefix+"A")
	row := csvimport.Row{Date: "2026-09-05", AmountExact: "-100", Description: prefix + "A"}
	explicit := row
	explicit.OtherID = 2
	r, err := csvimport.Preview(t.Context(), h.db, 2, csvimport.PreviewRequest{SourceAccountID: 1, Rows: []csvimport.Row{row, explicit, explicit}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Items) != 3 || r.Items[0].OtherAccountID != 4 || !r.Items[0].PossibleDuplicate || r.Items[1].ExistingTxID != id || !r.Items[2].PossibleDuplicate || r.Items[2].IsDuplicate {
		t.Fatal(r.Items)
	}
}
