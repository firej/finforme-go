package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
)

// Used by existing tests of the full transaction table.
func (h *Handler) getAccountTransactions(userID, accountID int64, order string) ([]map[string]any, error) {
	rows, err := h.ledger().AccountMovements(context.Background(), userID, accountID, order)
	if err != nil {
		return nil, err
	}
	return transactionRows(accountID, rows), nil
}

func TestFinanceTransactionLifecycle(t *testing.T) {
	for _, source := range []string{"ui", "api", "mcp"} {
		t.Run(source, func(t *testing.T) {
			h := financeTestHandler(t)
			cookie := authCookie(t, h, 2)
			if source == "api" {
				cookie = nil
				if _, err := h.db.Exec("INSERT INTO api_tokens(id,user_id,token_hash,name,prefix) VALUES(1,2,?,'test','test')", hashAPIToken("ledger-test")); err != nil {
					t.Fatal(err)
				}
			}
			request := func(handle http.HandlerFunc, method, path string, values url.Values) int64 {
				t.Helper()
				r := authRequest(method, "/api/v1/finance/transaction/"+path, values, cookie)
				if source == "api" {
					r.Header.Set("Authorization", "Bearer ledger-test")
				}
				w := httptest.NewRecorder()
				handle(w, r)
				if method == "DELETE" && w.Code == 204 {
					return 0
				}
				var out struct{ ID int64 }
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID == 0 {
					t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
				}
				return out.ID
			}
			var call func(string, map[string]any, bool) map[string]any
			if source == "mcp" {
				call = backlogMCPCall(t, h)
			}
			save := func(id int64, amount string) int64 {
				t.Helper()
				if source == "mcp" {
					args := map[string]any{"date": "2025-01-03", "description": "Purchase", "amount_exact": amount, "from_account_id": 1, "to_account_id": 2}
					name := "create_transaction"
					if id != 0 {
						args["id"] = id
						name = "update_transaction"
					}
					return int64(call(name, args, false)["id"].(float64))
				}
				return request(h.APITransactionSave, "POST", "save", url.Values{"id": {strconv.FormatInt(id, 10)}, "post_date": {"2025-01-03"}, "description": {"Purchase"}, "credit_account": {"1"}, "debit_account": {"2"}, "value": {amount}})
			}
			check := func(action string, want float64) int64 {
				t.Helper()
				entries, err := h.ledger().History(2, 0, 0)
				if err != nil || len(entries) == 0 || entries[0].Source != source || entries[0].Action != action {
					t.Fatal(action, entries, err)
				}
				day := time.Date(2025, 1, 3, 0, 0, 0, 0, time.UTC)
				accounts, err := h.ledger().Accounts(2, day)
				if err != nil {
					t.Fatal(err)
				}
				byID := map[int64]float64{}
				for _, a := range accounts {
					byID[a.ID] = a.Balance
				}
				for id, expected := range map[int64]float64{1: -want, 2: want} {
					v, ok := byID[id]
					if !ok || v != expected {
						t.Fatalf("%s account %d: %v, want %v", action, id, v, expected)
					}
					page, err := h.ledger().AccountPage(t.Context(), 2, id, ledger.PageFilter{})
					if err != nil {
						t.Fatal(err)
					}
					if want == 0 {
						if page.Total != 0 || len(page.Rows) != 0 {
							t.Fatal("deleted transaction still visible")
						}
					} else if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].Balance != expected {
						t.Fatal(action, page)
					}
				}
				return entries[0].ID
			}
			id := save(0, "10.25")
			check("create", 10.25)
			if save(id, "23.50") != id {
				t.Fatal("update replaced the transaction")
			}
			check("update", 23.5)
			if source == "mcp" {
				call("delete_transaction", map[string]any{"id": id}, false)
			} else {
				request(h.APITransactionDelete, "DELETE", "delete?id="+strconv.FormatInt(id, 10), nil)
			}
			historyID := check("delete", 0)
			restore := func() int64 {
				if source == "mcp" {
					return int64(call("restore_transaction", map[string]any{"history_id": historyID}, false)["id"].(float64))
				}
				return request(h.APITransactionRestore, "POST", "restore", url.Values{"history_id": {strconv.FormatInt(historyID, 10)}})
			}
			if restore() != restore() {
				t.Fatal("restore repeated")
			}
			check("restore", 23.5)
		})
	}
}

func TestFinancePageAndFullTableCounterparties(t *testing.T) {
	h := financeTestHandler(t)
	id := complexFinanceTransaction(t, h)
	if _, err := h.db.Exec("UPDATE splits SET value_num=3000 WHERE tx_id=? AND account_id=2", id); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec("INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom) VALUES (2,?,2,30,1)", id); err != nil {
		t.Fatal(err)
	}
	if err := h.setTransactionChecked(2, id, true); err != nil {
		t.Fatal(err)
	}
	page, err := h.accountTransactionPage(t.Context(), 2, 1, accountPageFilter{Sort: "asc"})
	if err != nil || page.Total != 1 || page.Expense != 100 {
		t.Fatal(page, err)
	}
	full, err := h.getAccountTransactions(2, 1, "asc")
	if err != nil {
		t.Fatal(err)
	}
	for _, rows := range [][]map[string]any{page.Transactions, full} {
		if len(rows) != 1 || rows[0]["account_name"] != "Food, Transport" || rows[0]["account_balance"] != float64(-100) || rows[0]["checked"] != true {
			t.Fatal(rows)
		}
	}
}
