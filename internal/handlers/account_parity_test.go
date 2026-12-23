package handlers

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/evbogdanov/finforme/internal/models"
)

func TestFinanceAccountParity(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("UPDATE accounts SET parent_id=6,hidden=(id=4) WHERE id IN (2,4)"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec("INSERT INTO api_tokens(id,user_id,token_hash,name,prefix) VALUES(1,2,?,'test','test')", hashAPIToken("account-test")); err != nil {
		t.Fatal(err)
	}
	cookie := authCookie(t, h, 2)
	call := backlogMCPCall(t, h)
	// The form, API and MCP must traverse the same nested list, even when
	// siblings are interleaved with their parent in the original SQL result.
	want := []int64{1, 3, 6, 2, 4}
	w := httptest.NewRecorder()
	h.APIAccountFormGet(w, authRequest("GET", "/api/v1/finance/account/form", nil, cookie))
	selectHTML := regexp.MustCompile(`(?s)<select[^>]*name="account_parent".*?</select>`).FindString(w.Body.String())
	var ui, api, tools []int64
	for _, m := range regexp.MustCompile(`value="([0-9]+)"`).FindAllStringSubmatch(selectHTML, -1) {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		ui = append(ui, id)
	}
	w = httptest.NewRecorder()
	req := authRequest("GET", "/api/v1/finance/accounts/get", nil, nil)
	req.Header.Set("Authorization", "Bearer account-test")
	h.APIAccountsGet(w, req)
	var list []models.Account
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		api = append(api, a.ID)
	}
	result := call("list_accounts", map[string]any{"include_hidden": true}, false)
	for _, a := range result["accounts"].([]any) {
		tools = append(tools, int64(a.(map[string]any)["id"].(float64)))
	}
	if !slices.Equal(ui, want) || !slices.Equal(api, want) || !slices.Equal(tools, want) {
		t.Fatal(ui, api, tools)
	}
	if _, err := h.saveTransaction(2, validFinanceInput()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind       string
		parent, currency int64
		placeholder      bool
	}{
		{"   ", "BANK", 0, 1, false},
		{"Bank", "ROOT", 0, 1, false},
		{"Bank", "INVALID", 0, 1, false},
		{"Bank", "BANK", 0, 999, false},
		{"Bank", "BANK", 5, 1, false},
		{"Bank", "BANK", 1, 1, false},
		{"Bank", "BANK", 0, 2, false},
		{"Bank", "BANK", 0, 1, true},
	} {
		_, err := h.mutateMCPAccount(2, 1, updateAccountIn{Name: &tc.name, AccountType: &tc.kind, ParentID: &tc.parent, CommodityID: &tc.currency, Placeholder: &tc.placeholder})
		if err == nil {
			t.Fatalf("MCP accepted %+v", tc)
		}
		fields := url.Values{"id": {"1"}, "account_name": {tc.name}, "account_type": {tc.kind}, "account_parent": {strconv.FormatInt(tc.parent, 10)}, "commodity_id": {strconv.FormatInt(tc.currency, 10)}}
		if tc.placeholder {
			fields.Set("placeholder", "1")
		}
		for _, auth := range []string{"ui", "api"} {
			req := authRequest("POST", "/api/v1/finance/account/save", fields, cookie)
			if auth == "api" {
				req.Header.Del("Cookie")
				req.Header.Set("Authorization", "Bearer account-test")
			}
			w := httptest.NewRecorder()
			h.APIAccountSave(w, req)
			var got struct{ Error string }
			if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Error != err.Error() {
				t.Fatalf("%s: %s vs %v", auth, w.Body.String(), err)
			}
		}
	}
	if _, err := h.db.Exec("UPDATE accounts SET account_type='ROOT' WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	if w := financeDelete(h, 3); w.Code != 400 {
		t.Fatalf("empty ROOT deletion: %d", w.Code)
	}
	call("delete_account", map[string]any{"id": 3}, true)
}

func TestFinanceAccountCurrencyPrecision(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("UPDATE commodities SET fraction=100000000 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	cookie := authCookie(t, h, 2)
	values := url.Values{"account_name": {" New "}, "account_type": {"BANK"}, "commodity_id": {"2"}}
	w := httptest.NewRecorder()
	h.APIAccountSave(w, authRequest("POST", "/api/v1/finance/account/save", values, cookie))
	var created struct{ ID int64 }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &created) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	check := func(scu int) {
		t.Helper()
		a, err := h.getAccountByID(2, created.ID)
		if err != nil || a.Name != "New" || a.CommoditySCU != scu {
			t.Fatal(a, err)
		}
	}
	check(100000000)
	call := backlogMCPCall(t, h)
	call("update_account", map[string]any{"id": created.ID, "commodity_id": 1}, false)
	check(100)
	if _, err := h.db.Exec("UPDATE accounts SET non_std_scu=1,commodity_scu=1000 WHERE id=?", created.ID); err != nil {
		t.Fatal(err)
	}
	call("update_account", map[string]any{"id": created.ID, "commodity_id": 2}, false)
	check(1000)
}
