package handlers

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/evbogdanov/finforme/internal/ledger"
)

func TestFinancePostingParity(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("INSERT INTO api_tokens(id,user_id,token_hash,name,prefix) VALUES(1,2,?,'test','test')", hashAPIToken("posting-test")); err != nil {
		t.Fatal(err)
	}
	cookie := authCookie(t, h, 2)
	for _, tc := range []struct {
		name          string
		to            int64
		value, target string
		valid         bool
	}{
		{"purchase", 2, "12.34", "", true},
		{"exchange", 3, "90.00", "1.25", true},
		{"precision", 2, "0.001", "", false},
		{"mismatch", 2, "1", "1.01", false},
		{"missing exchange amount", 3, "90", "", false},
		{"same account", 1, "10", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, mcp, err := h.mcpSaveTransaction(2, 0, writeTransactionIn{Date: "2026-09-05", Description: tc.name, FromAccountID: 1, ToAccountID: tc.to, AmountExact: tc.value, AmountToExact: tc.target})
			if (err == nil) != tc.valid {
				t.Fatal(err)
			}
			postings := func(id int64) [2]ledger.Posting {
				t.Helper()
				splits := splitSnapshot(t, h, id)
				if len(splits) != 2 {
					t.Fatalf("got %d splits", len(splits))
				}
				var values [2]ledger.Posting
				for i, s := range splits {
					values[i] = ledger.Posting{AccountID: s.AccountID, Num: s.ValueNum, Denom: s.ValueDenom}
				}
				return values
			}
			for _, source := range []string{"ui", "api"} {
				v := url.Values{"post_date": {"2026-09-05"}, "description": {tc.name}, "value": {tc.value}, "value_target": {tc.target}, "credit_account": {"1"}, "debit_account": {strconv.FormatInt(tc.to, 10)}}
				r := authRequest("POST", "/api/v1/finance/transaction/save", v, cookie)
				if source == "api" {
					r.Header.Del("Cookie")
					r.Header.Set("Authorization", "Bearer posting-test")
				}
				w := httptest.NewRecorder()
				h.APITransactionSave(w, r)
				var out struct {
					ID    int64
					Error string
				}
				if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
					t.Fatal(e)
				}
				if tc.valid {
					if w.Code != 200 || postings(out.ID) != postings(mcp.ID) {
						t.Fatalf("%s: %s", source, w.Body.String())
					}
				} else if w.Code != 400 || out.Error != err.Error() {
					t.Fatalf("%s: %s, MCP: %v", source, w.Body.String(), err)
				}
			}
		})
	}
}
