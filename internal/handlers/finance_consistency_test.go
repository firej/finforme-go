package handlers

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

func accountPageHTML(t *testing.T, h *Handler, account string) string {
	t.Helper()
	r := authRequest("GET", "/finance/account/"+account, nil, authCookie(t, h, 2))
	w := httptest.NewRecorder()
	h.FinanceAccountView(w, mux.SetURLVars(r, map[string]string{"id": account}))
	if w.Code != 200 {
		t.Fatalf("account view %d: %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestFinanceCurrentBalanceExcludesTomorrow(t *testing.T) {
	h := rateBindingsTestHandler(t)
	today := historyDay(time.Now().Format(time.DateOnly))
	if _, err := h.db.Exec("UPDATE accounts SET account_type='INCOME' WHERE id=4"); err != nil {
		t.Fatal(err)
	}
	for _, v := range []txSaveInput{
		{Description: "Today at close", PostDate: today.Add(24*time.Hour - time.Second), CreditAccountID: 4, DebitAccountID: 1, Value: 400},
		{Description: "Tomorrow at midnight", PostDate: today.AddDate(0, 0, 1), CreditAccountID: 1, DebitAccountID: 2, Value: 100},
	} {
		if _, err := h.saveTransaction(2, v); err != nil {
			t.Fatal(err)
		}
	}

	page := accountPageHTML(t, h, "1")
	if !strings.Contains(page, `400,00 <span class="stat-currency">RUB</span>`) || !strings.Contains(page, "Tomorrow at midnight") || strings.Count(page, "Будущая") != 1 || !strings.Contains(page, "300,00") {
		t.Fatal("account must show today's balance and retain the future movement and running balance")
	}
	accounts, err := h.accountsWithBalances(2)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		if (a.ID == 1 && a.Balance != 400) || (a.ID == 2 && a.Balance != 0) {
			t.Fatalf("MCP balance: %+v", a)
		}
	}
	totals, err := h.dashboardTotals(2)
	if err != nil || len(totals) == 0 || totals[0].NetWorth != 400 || totals[0].TotalExpense != 0 {
		t.Fatal(totals, err)
	}
	holdings, err := h.capitalHoldings(t.Context(), 2, today)
	if err != nil || len(holdings) == 0 || holdings[0].Assets != "40000" {
		t.Fatal(holdings, err)
	}
	w := httptest.NewRecorder()
	h.renderDashboard(w, httptest.NewRequest("GET", "/?month="+today.Format("2006-01"), nil), 2)
	html := w.Body.String()
	_, section, _ := strings.Cut(html, "Активные счета")
	section, _, _ = strings.Cut(section, "Прирост капитала")
	if w.Code != 200 || !strings.Contains(section, `class="account-balance">400,00`) || !strings.Contains(section, "Today at close") || strings.Contains(section, "Tomorrow at midnight") {
		t.Fatalf("dashboard did not use today's closing date: %d %.2300s", w.Code, section)
	}
}

func TestFinanceDashboardCurrentMonthUsesElapsedDays(t *testing.T) {
	h := financeTestHandler(t)
	v := validFinanceInput()
	for _, date := range []string{"2024-02-28", "2024-02-29"} {
		v.PostDate = historyDay(date)
		if _, err := h.saveTransaction(2, v); err != nil {
			t.Fatal(err)
		}
	}
	report, err := h.dashboardMonthlyReport(2, historyDay("2024-02-01"), historyDay("2024-02-28"), nil)
	if err != nil || len(report.Currencies) != 1 || report.Currencies[0].Expense != 100 || report.Currencies[0].SpendingTrend.CurrentTotal != "100,00" {
		t.Fatalf("summary disagrees with chart: %+v %v", report, err)
	}
}

func TestFinanceTinyPageStatistics(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("UPDATE commodities SET fraction=100000000 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	in := validFinanceInput()
	in.Value = 0.00000001
	in.ValueText = "0.00000001"
	if _, err := h.saveTransaction(2, in); err != nil {
		t.Fatal(err)
	}
	// Refunds fill a full first page without changing either of the
	// original movement totals. The tiny transaction falls on page two.
	refund := validFinanceInput()
	refund.CreditAccountID, refund.DebitAccountID = 2, 1
	refund.Description = "Refund"
	for range transactionPageSize {
		if _, err := h.saveTransaction(2, refund); err != nil {
			t.Fatal(err)
		}
	}
	cookie := authCookie(t, h, 2)
	for _, tc := range []struct{ account, field string }{{"1", "expense"}, {"2", "income"}} {
		if !strings.Contains(accountPageHTML(t, h, tc.account), `id="stat-`+tc.field+`">0,00000001</div>`) {
			t.Fatal("initial HTML", tc)
		}
		for _, query := range []string{"search=Purchase", "from=2026-09-01&to=2026-10-01", "offset=50"} {
			w := httptest.NewRecorder()
			h.APITransactionPage(w, authRequest("GET", "/api/v1/finance/transaction/page?account_id="+tc.account+"&"+query, nil, cookie))
			var result map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || result[tc.field] != "0,00000001" || (query == "offset=50" && result["offset"] != float64(50)) {
				t.Fatalf("%s %s: %v %v", tc.field, query, result[tc.field], err)
			}
		}
	}
}

func TestFinanceNullableTransactionReads(t *testing.T) {
	h := financeTestHandler(t)
	id := complexFinanceTransaction(t, h)
	if _, err := h.db.Exec("UPDATE transactions SET description=NULL, tags=NULL, comment=NULL WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := h.saveTransaction(2, validFinanceInput()); err != nil {
		t.Fatal(err)
	}
	cookie := authCookie(t, h, 2)
	w := httptest.NewRecorder()
	h.APITransactionsGet(w, authRequest("GET", "/?account_id=1&limit=1&offset=1", nil, cookie))
	var list []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 || len(list) != 1 || list[0]["id"] != float64(id) || list[0]["description"] != "" || list[0]["comment"] != "" || len(list[0]["tags"].([]any)) != 0 || len(list[0]["splits"].([]any)) != 3 {
		t.Fatalf("API list: %s %v", w.Body.String(), err)
	}
	call := backlogMCPCall(t, h)
	transactions := call("list_transactions", map[string]any{"account_id": 1}, false)["transactions"].([]any)
	if len(transactions) != 2 || transactions[1].(map[string]any)["id"] != float64(id) {
		t.Fatal(transactions)
	}
	tx := call("get_transaction", map[string]any{"id": id}, false)
	if tx["description"] != "" || tx["tags"] != "" || tx["comment"] != "" || len(tx["debit"].([]any)) != 2 || len(tx["credit"].([]any)) != 1 {
		t.Fatal(tx)
	}
	form := fmt.Sprintf("/?account_id=1&tx_id=%d", id)
	w = httptest.NewRecorder()
	h.APITransactionFormGet(w, authRequest("GET", form, nil, cookie))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Transport") {
		t.Fatal("missing operation form", w.Code)
	}

	// A malformed posting follows a valid transaction. Never return the prefix as a successful result.
	if _, err := h.db.Exec("UPDATE splits SET value_denom=NULL WHERE tx_id=? AND account_id=4", id); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	h.APITransactionsGet(w, authRequest("GET", "/", nil, cookie))
	if w.Code != 500 || strings.Contains(w.Body.String(), "Purchase") {
		t.Fatalf("partial success: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.APITransactionFormGet(w, authRequest("GET", form, nil, cookie))
	if w.Code != 500 {
		t.Fatal("failed read must not render a partial form or 404", w.Code)
	}
	call("list_transactions", map[string]any{}, true)
	call("get_transaction", map[string]any{"id": id}, true)
}

func TestFinanceCSVMatchesEachPurchaseOnce(t *testing.T) {
	h := financeTestHandler(t)
	in := validFinanceInput()
	in.PostDate = in.PostDate.Add(12 * time.Hour)
	id, err := h.saveTransaction(2, in)
	if err != nil {
		t.Fatal(err)
	}
	result := currencyPreview(t, h, 1, []csvImportRow{
		{Date: "2026-09-05", Amount: -100, Description: "Café", OtherID: 2},
		{Date: "2026-09-05", Amount: -100, Description: "Bus", OtherID: 4},
		{Date: "2026-09-05", Amount: -100, Description: "Purchase", OtherID: 4},
		{Date: "2026-09-05", Amount: -100, Description: " Purchase "},
		{Date: "2026-09-05", Amount: -100, Description: "Purchase"},
		{Date: "2026-09-05", Amount: -100},
		{Date: "2026-09-06", Amount: -100, Description: "Purchase"},
	})
	var items []csvImportPreviewItem
	if err := json.Unmarshal(result["items"], &items); err != nil || len(items) != 7 {
		t.Fatal(err, result)
	}
	for i, item := range items {
		if item.Error != "" || item.IsDuplicate != (i == 3) || item.PossibleDuplicate != (i != 3 && i != 6) || (i != 3 && item.ExistingTxID != 0) {
			t.Fatalf("row %d: %+v", i, item)
		}
	}
	if items[3].ExistingTxID != id || items[6].OtherAccountID != 2 {
		t.Fatal(items)
	}
	var n int
	if err := h.db.QueryRow("SELECT COUNT(*) FROM accounts WHERE user_id=2").Scan(&n); err != nil || n != 5 {
		t.Fatalf("preview created an account: %d %v", n, err)
	}
}

func TestFinanceCSVPreviewLimitAndExactAmounts(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("UPDATE commodities SET fraction=100000000 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	in := validFinanceInput()
	in.ValueText = "90071992.54740991"
	in.Value = 90071992.54740991
	id, err := h.saveTransaction(2, in)
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]csvImportRow, 10000)
	for i := range rows {
		rows[i] = csvImportRow{Date: "2026-09-05", Amount: -100, Description: fmt.Sprintf("Row %d", i)}
	}
	rows[0] = csvImportRow{Date: "2026-09-05", AmountExact: "-90071992.54740990", Description: in.Description}
	rows[len(rows)-1] = csvImportRow{Date: "2026-09-05", AmountExact: "-90071992.54740991", Description: in.Description}
	result := currencyPreview(t, h, 1, rows)
	var items []csvImportPreviewItem
	if err := json.Unmarshal(result["items"], &items); err != nil || len(items) != len(rows) {
		t.Fatal("preview row count", len(items), err)
	}
	if items[0].IsDuplicate || items[0].PossibleDuplicate || items[len(items)-1].ExistingTxID != id {
		t.Fatal(items[0], items[len(items)-1])
	}
}
