package handlers

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestFinanceBackupRejectsInvalidReplacement(t *testing.T) {
	for _, name := range []string{"mode", "precision", "zero denominator", "overflow", "date", "duplicate"} {
		t.Run(name, func(t *testing.T) {
			h := financeTestHandler(t)
			if _, err := h.saveTransaction(2, validFinanceInput()); err != nil {
				t.Fatal(err)
			}
			before, err := h.exportBackup(2)
			if err != nil {
				t.Fatal(err)
			}
			input, err := h.exportBackup(2)
			if err != nil {
				t.Fatal(err)
			}
			mode := "replace"
			switch name {
			case "mode":
				mode = "replcae"
			case "precision":
				input.Transactions[0].Splits[0].ValueNum = 1
				input.Transactions[0].Splits[0].ValueDenom = 1000000000
			case "zero denominator":
				input.Transactions[0].Splits[0].ValueDenom = 0
			case "overflow":
				input.Transactions[0].Splits[0].ValueNum = 1 << 62
				input.Transactions[0].Splits[0].ValueDenom = 1
			case "date":
				input.Transactions[0].EnterDate = "bad"
			case "duplicate":
				input.Transactions = append(input.Transactions, input.Transactions[0])
			}
			if _, err := h.restoreBackup(2, input, mode); err == nil {
				t.Fatal("invalid replacement accepted")
			}
			after, err := h.exportBackup(2)
			if err != nil {
				t.Fatal(err)
			}
			after.ExportedAt = before.ExportedAt
			if !reflect.DeepEqual(before, after) {
				t.Fatal("existing data changed after failed replacement")
			}
		})
	}
}
func TestFinanceBackupRoundTrip(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.saveTransaction(2, validFinanceInput()); err != nil {
		t.Fatal(err)
	}
	data, err := h.exportBackup(2)
	if err != nil {
		t.Fatal(err)
	}
	clearFinanceForTest(t, h, 2)
	result, err := h.restoreBackup(2, data, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Accounts != 5 || result.Transactions != 1 || result.Splits != 2 {
		t.Fatalf("wrong result: %+v", result)
	}
	restored, err := h.exportBackup(2)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Transactions[0].Description != data.Transactions[0].Description || restored.Transactions[0].Splits[0].ValueNum != data.Transactions[0].Splits[0].ValueNum {
		t.Fatal("round trip lost values")
	}
}
func TestBackupRequestRejectsUnknownMode(t *testing.T) {
	r := httptest.NewRequest("POST", "/import?mode=replcae", strings.NewReader(`{}`))
	if _, _, err := readBackupRequest(r); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestFinanceBackupPostingIntegrity(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.saveTransaction(2, validFinanceInput()); err != nil {
		t.Fatal(err)
	}
	before, err := h.exportBackup(2)
	if err != nil {
		t.Fatal(err)
	}
	for name, splits := range map[string][]backupSplit{
		"empty":              nil,
		"single":             {{AccountID: 1, ValueNum: -1, ValueDenom: 1}},
		"subunit difference": {{AccountID: 1, ValueNum: -1, ValueDenom: 1}, {AccountID: 2, ValueNum: 99999999, ValueDenom: 100000000}},
		"one-sided FX":       {{AccountID: 1, ValueNum: -1, ValueDenom: 1}, {AccountID: 3, ValueNum: -100, ValueDenom: 1}},
		"zero FX leg":        {{AccountID: 1, ValueNum: -1, ValueDenom: 1}, {AccountID: 2, ValueNum: 2, ValueDenom: 1}, {AccountID: 3, ValueNum: 0, ValueDenom: 1}},
		"container":          {{AccountID: 1, ValueNum: -1, ValueDenom: 1}, {AccountID: 6, ValueNum: 1, ValueDenom: 1}},
		"large amounts":      {{AccountID: 1, ValueNum: -9007199254740991, ValueDenom: 1}, {AccountID: 2, ValueNum: 9007199254740991, ValueDenom: 1}, {AccountID: 4, ValueNum: 1, ValueDenom: 100000000}},
	} {
		t.Run(name, func(t *testing.T) {
			input := *before
			input.Transactions = append([]backupTransaction(nil), before.Transactions...)
			input.Transactions[0].Splits = splits
			for _, mode := range []string{"merge", "replace"} {
				_, err := h.restoreBackup(2, &input, mode)
				if _, ok := err.(validationError); !ok || err == errFinanceNotEmpty {
					t.Fatalf("%s expected validation error, got %v", mode, err)
				}
			}
			after, err := h.exportBackup(2)
			if err != nil {
				t.Fatal(err)
			}
			after.ExportedAt = before.ExportedAt
			if !reflect.DeepEqual(before, after) {
				t.Fatal("failed restore modified existing data")
			}
		})
	}
	before.Transactions[0].Splits = []backupSplit{{AccountID: 1, ValueNum: -1, ValueDenom: 1}, {AccountID: 2, ValueNum: 3, ValueDenom: 10}, {AccountID: 4, ValueNum: 70, ValueDenom: 100}}
	clearFinanceForTest(t, h, 2)
	if _, err := h.restoreBackup(2, before, ""); err != nil {
		t.Fatalf("balanced multi-split with different denominators: %v", err)
	}
}

func TestFinanceDeletedPostingIntegrity(t *testing.T) {
	h := financeTestHandler(t)
	id, err := h.saveTransaction(2, validFinanceInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec("UPDATE splits SET value_num=value_num+1 WHERE tx_id=? AND account_id=1", id); err != nil {
		t.Fatal(err)
	}
	if err := h.deleteTransaction(2, id); err != nil {
		t.Fatal(err)
	}
	items, err := h.transactionHistory(2, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.restoreDeletedTransaction(2, items[0].ID, "ui"); err == nil {
		t.Fatal("unbalanced historical postings restored")
	}
	var n int
	if err := h.db.QueryRow("SELECT COUNT(*) FROM transactions WHERE user_id=2").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
