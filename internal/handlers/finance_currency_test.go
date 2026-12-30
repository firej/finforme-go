package handlers

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/evbogdanov/finforme/internal/csvimport"
	"github.com/evbogdanov/finforme/internal/models"
	"github.com/gorilla/mux"
)

func currencyFixture(t *testing.T) *Handler {
	t.Helper()
	h := financeTestHandler(t)
	for _, a := range []struct {
		id, commodity int
		kind, name    string
	}{
		{7, 2, "EXPENSE", "USD expenses"}, {8, 1, "INCOME", "RUB income"}, {9, 2, "INCOME", "USD income"}, {10, 2, "LIABILITY", "USD debt"}, {11, 2, "ASSET", "Nested USD"},
	} {
		if _, err := h.db.Exec(`INSERT INTO accounts(id,user_id,name,account_type,commodity_id,commodity_scu,non_std_scu,placeholder) VALUES(?,2,?,?,?,100,0,?)`, a.id, a.name, a.kind, a.commodity, a.id == 11); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []struct {
		from, to int64
		amount   float64
	}{{8, 1, 500}, {9, 3, 300}, {1, 2, 100}, {3, 7, 100}, {10, 3, 50}} {
		in := validFinanceInput()
		in.CreditAccountID = v.from
		in.DebitAccountID = v.to
		in.Value = v.amount
		if _, err := h.saveTransaction(2, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{`UPDATE accounts SET parent_id=6 WHERE id IN (1,11)`, `UPDATE accounts SET parent_id=11, hidden=1 WHERE id=3`} {
		if _, err := h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func TestFinanceCurrencyReport(t *testing.T) {
	h := currencyFixture(t)
	date := validFinanceInput().PostDate
	report, err := h.periodReport(2, date, date)
	if err != nil {
		t.Fatal(err)
	}
	want := []CurrencyPeriodTotal{{Currency: "RUB", TotalIncome: 500, TotalExpense: 100, Net: 400}, {Currency: "USD", TotalIncome: 300, TotalExpense: 100, Net: 200}}
	if !reflect.DeepEqual(report.Totals, want) {
		t.Fatalf("mixed report: %+v", report)
	}
	for _, category := range append(report.Income, report.Expense...) {
		if category.Currency == "" {
			t.Fatal("category has no currency")
		}
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["total_expense"]; ok {
		t.Fatal("ambiguous scalar total still present")
	}
	empty, err := h.periodReport(2, date.AddDate(0, 0, 1), date.AddDate(0, 0, 1))
	if err != nil || len(empty.Totals) != 0 {
		t.Fatal("period end is not inclusive only for the selected day", err)
	}
	foreign, err := h.periodReport(1, date, date)
	if err != nil || len(foreign.Totals) != 0 {
		t.Fatal("report leaks another user", err)
	}
	if _, err := h.periodReport(2, date.AddDate(0, 0, 1), date); err == nil {
		t.Fatal("reversed dates accepted")
	}
}

func TestFinanceCurrencyDashboardAndTree(t *testing.T) {
	h := currencyFixture(t)
	totals, err := h.dashboardTotals(2)
	if err != nil {
		t.Fatal(err)
	}
	want := []DashboardCurrencyTotal{{Currency: "RUB", TotalAssets: 400, NetWorth: 400, TotalIncome: 500, TotalExpense: 100}, {Currency: "USD", TotalAssets: 250, TotalLiabilities: 50, NetWorth: 200, TotalIncome: 300, TotalExpense: 100}}
	if !reflect.DeepEqual(totals, want) {
		t.Fatalf("mixed dashboard totals: %+v", totals)
	}
	accounts, err := h.accountsWithBalances(2)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range accounts {
		if a.ID == 6 {
			found = true
			expected := []models.CurrencyBalance{{Currency: "RUB", Amount: 400}, {Currency: "USD", Amount: 250}}
			if !reflect.DeepEqual(a.Balances, expected) || a.Balance != 0 {
				t.Fatalf("wrong parent totals: %+v", a)
			}
		}
	}
	if !found {
		t.Fatal("parent missing")
	}
	w := httptest.NewRecorder()
	h.FinanceIndex(w, authRequest("GET", "/finance/", nil, authCookie(t, h, 2)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "400,00 RUB") || !strings.Contains(w.Body.String(), "250,00 USD") {
		t.Fatalf("tree currencies missing: %d %s", w.Code, w.Body.String())
	}
	if os.Getenv("FINFORME_TEST_MYSQL_DSN") != "" {
		w = httptest.NewRecorder()
		h.renderDashboard(w, httptest.NewRequest("GET", "/", nil), 2)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `data-currency="RUB"`) || !strings.Contains(w.Body.String(), `data-currency="USD"`) {
			t.Fatalf("dashboard failed: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestFinanceAccountSidebarBalances(t *testing.T) {
	h := currencyFixture(t)
	page := accountPageHTML(t, h, "6")
	_, sidebar, ok := strings.Cut(page, `id="sidebar-accounts-tree"`)
	if !ok {
		t.Fatal("missing account sidebar")
	}
	for id, balances := range map[string][]string{
		"6":  {"400,00 RUB", "250,00 USD"},
		"1":  {"400,00 RUB"},
		"11": {"250,00 USD"},
	} {
		_, tail, found := strings.Cut(sidebar, `data-id="`+id+`"`)
		row, _, closed := strings.Cut(tail, "</a>")
		if !found || !closed || strings.Count(row, "<span title=") != len(balances) {
			t.Fatalf("unexpected sidebar row for account %s", id)
		}
		for _, balance := range balances {
			if !strings.Contains(row, `title="`+balance+`"`) {
				t.Errorf("sidebar account %s missing %s", id, balance)
			}
		}
	}
}

func TestFinanceAccountViewBalances(t *testing.T) {
	h := currencyFixture(t)
	for _, tc := range []struct {
		id       string
		balances []string
	}{
		{"6", []string{`400,00 <span class="stat-currency">RUB</span>`, `250,00 <span class="stat-currency">USD</span>`}},
		{"11", []string{`250,00 <span class="stat-currency">USD</span>`}},
		{"1", []string{`400,00 <span class="stat-currency">RUB</span>`}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			r := authRequest("GET", "/finance/account/"+tc.id+"/", nil, authCookie(t, h, 2))
			r = mux.SetURLVars(r, map[string]string{"id": tc.id})
			w := httptest.NewRecorder()
			h.FinanceAccountView(w, r)
			if w.Code != 200 {
				t.Fatalf("account view: %d %s", w.Code, w.Body.String())
			}
			for _, balance := range tc.balances {
				if !strings.Contains(w.Body.String(), balance) {
					t.Errorf("account balance missing: %s", balance)
				}
			}
		})
	}
}

type csvImportRow = csvimport.Row
type csvImportPreviewReq = csvimport.PreviewRequest
type csvImportPreviewItem = csvimport.PreviewItem
type csvImportSaveReq = csvimport.SaveRequest
type csvImportSaveItem = csvimport.SaveItem

func currencyPreview(t *testing.T, h *Handler, source int64, rows []csvImportRow) map[string]json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(csvImportPreviewReq{SourceAccountID: source, Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/v1/finance/import/csv/preview", strings.NewReader(string(raw)))
	r.AddCookie(authCookie(t, h, 2))
	w := httptest.NewRecorder()
	h.APIImportCSVPreview(w, r)
	if w.Code != 200 {
		t.Fatalf("preview %d: %s", w.Code, w.Body.String())
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}
func currencySave(t *testing.T, h *Handler, source int64, items []csvImportSaveItem) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(csvImportSaveReq{SourceAccountID: source, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/v1/finance/import/csv/save", strings.NewReader(string(raw)))
	r.AddCookie(authCookie(t, h, 2))
	w := httptest.NewRecorder()
	h.APIImportCSVSave(w, r)
	return w
}

func TestFinanceCurrencyCSVImbalance(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec(`UPDATE accounts SET name='Дисбаланс-RUB',account_type='EQUITY' WHERE id=4`); err != nil {
		t.Fatal(err)
	}
	// Previous cross-currency transaction must not suggest its RUB counter-account.
	in := validFinanceInput()
	in.CreditAccountID = 3
	in.DebitAccountID = 2
	in.Value = 1
	in.ValueTarget = moneyPointer(100)
	in.Description = "exchange"
	if _, err := h.saveTransaction(2, in); err != nil {
		t.Fatal(err)
	}
	result := currencyPreview(t, h, 3, []csvImportRow{
		{Date: "2026-09-06", Amount: -100, Currency: "USD", Description: "exchange"},
		{Date: "2026-09-06", Amount: -100, Currency: "USD", OtherID: 2},
		{Date: "2026-09-06", Amount: -100, Currency: "RUB"},
	})
	var id int64
	var items []csvImportPreviewItem
	if err := json.Unmarshal(result["imbalance_account_id"], &id); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(result["items"], &items); err != nil {
		t.Fatal(err)
	}
	if id != 0 || len(items) != 3 || items[0].OtherAccountID != 0 || !items[0].UseImbalance || items[0].OtherAccountName != "Дисбаланс-USD" || items[0].Error != "" || items[1].Error == "" || items[2].Error == "" {
		t.Fatalf("unsafe CSV preview: %s", result)
	}
	var count int
	if err := h.db.QueryRow("SELECT COUNT(*) FROM accounts WHERE user_id=2").Scan(&count); err != nil || count != 5 {
		t.Fatalf("preview changed accounts: %d %v", count, err)
	}
	save := csvImportSaveItem{Date: "2026-09-06", Amount: -100, Currency: "USD", UseImbalance: true}
	for range 2 {
		if w := currencySave(t, h, 3, []csvImportSaveItem{save}); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	if err := h.db.QueryRow("SELECT COUNT(*) FROM accounts WHERE user_id=2").Scan(&count); err != nil || count != 6 {
		t.Fatalf("expected one new account: %d %v", count, err)
	}
	if err := h.db.QueryRow("SELECT id FROM accounts WHERE user_id=2 AND commodity_id=2 AND name='Дисбаланс-USD'").Scan(&id); err != nil || id == 0 {
		t.Fatalf("saved fallback: %d %v", id, err)
	}
	items = nil
	result = currencyPreview(t, h, 3, []csvImportRow{{Date: "2026-09-07", Amount: -20}})
	if err := json.Unmarshal(result["items"], &items); err != nil || len(items) != 1 || items[0].OtherAccountID != id || items[0].UseImbalance {
		t.Fatalf("existing fallback not reused: %s %v", result, err)
	}
	result = currencyPreview(t, h, 1, nil)
	if err := json.Unmarshal(result["imbalance_account_id"], &id); err != nil || id != 4 {
		t.Fatal("existing RUB imbalance not reused", err)
	}
}

func TestFinanceCurrencyCSVSaveIsAtomic(t *testing.T) {
	h := financeTestHandler(t)
	valid := csvImportSaveItem{Date: "2026-09-05", Amount: -100, Currency: "USD", UseImbalance: true, Description: "USD expense"}
	for _, tc := range []struct {
		name   string
		change func(*csvImportSaveItem)
	}{
		{"different account currency", func(i *csvImportSaveItem) { i.UseImbalance = false; i.OtherAccountID = 2 }},
		{"missing account", func(i *csvImportSaveItem) { i.UseImbalance = false }},
		{"ambiguous account", func(i *csvImportSaveItem) { i.OtherAccountID = 2 }},
		{"different row currency", func(i *csvImportSaveItem) { i.Currency = "RUB" }},
		{"zero", func(i *csvImportSaveItem) { i.Amount = 0 }},
		{"excess precision", func(i *csvImportSaveItem) { i.Amount = 1.001 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := valid
			tc.change(&bad)
			w := currencySave(t, h, 3, []csvImportSaveItem{valid, bad})
			if w.Code != 400 {
				t.Fatalf("invalid CSV accepted: %d %s", w.Code, w.Body.String())
			}
			var count int
			if err := h.db.QueryRow(`SELECT COUNT(*) FROM transactions`).Scan(&count); err != nil || count != 0 {
				t.Fatal("CSV partially saved", err)
			}
			if err := h.db.QueryRow("SELECT COUNT(*) FROM accounts WHERE user_id=2").Scan(&count); err != nil || count != 5 {
				t.Fatal("failed save left an imbalance account", count, err)
			}
		})
	}
	valid.Currency = " usd "
	w := currencySave(t, h, 3, []csvImportSaveItem{valid})
	if w.Code != 200 {
		t.Fatal("valid USD CSV rejected", w.Body.String())
	}
	var sum int64
	var count int
	if err := h.db.QueryRow(`SELECT COUNT(*),SUM(value_num) FROM splits`).Scan(&count, &sum); err != nil || count != 2 || sum != 0 {
		t.Fatal("CSV not balanced", err)
	}
}

func TestFinanceCurrencyConcurrentImbalance(t *testing.T) {
	if os.Getenv("FINFORME_TEST_MYSQL_DSN") == "" {
		t.Skip("requires InnoDB row locks")
	}
	h := financeTestHandler(t)
	cookie := authCookie(t, h, 2)
	done := make(chan *httptest.ResponseRecorder, 2)
	for _, date := range []string{"2026-09-05", "2026-09-06"} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"source_account_id":3,"items":[{"date":"`+date+`","amount":-20,"use_imbalance":true}]}`))
		req.AddCookie(cookie)
		go func() {
			w := httptest.NewRecorder()
			h.APIImportCSVSave(w, req)
			done <- w
		}()
	}
	for range 2 {
		if w := <-done; w.Code != 200 {
			t.Errorf("concurrent save: %d %s", w.Code, w.Body.String())
		}
	}
	var accounts, splits int
	if err := h.db.QueryRow(`SELECT COUNT(DISTINCT a.id), COUNT(s.id) FROM accounts a LEFT JOIN splits s ON s.account_id=a.id WHERE a.user_id=2 AND a.name='Дисбаланс-USD'`).Scan(&accounts, &splits); err != nil || accounts != 1 || splits != 2 {
		t.Fatal("concurrent imbalance", accounts, splits, err)
	}
}

func TestFinanceCurrencyEmptyDashboard(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec(`DELETE FROM accounts WHERE user_id=1`); err != nil {
		t.Fatal(err)
	}
	totals, err := h.dashboardTotals(1)
	if err != nil || len(totals) != 0 {
		t.Fatal("empty dashboard invents a currency", err)
	}
	var html strings.Builder
	if err := h.templates.ExecuteTemplate(&html, "index.html", map[string]interface{}{"CurrencyTotals": totals}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "Пока нет счетов") {
		t.Fatal("empty state missing")
	}
}
