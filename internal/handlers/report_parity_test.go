package handlers

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestPeriodReportDashboardAndMCP(t *testing.T) {
	h := currencyFixture(t)
	call := backlogMCPCall(t, h)
	purchase := validFinanceInput()
	purchase.Value = 12.25
	purchase.PostDate = time.Date(2026, 9, 30, 23, 59, 59, 0, time.UTC)
	if _, err := h.saveTransaction(2, purchase); err != nil {
		t.Fatal(err)
	}
	purchase.PostDate = purchase.PostDate.Add(time.Second)
	if _, err := h.saveTransaction(2, purchase); err != nil {
		t.Fatal(err)
	}

	check := func(from, to, expected string) {
		t.Helper()
		got := call("get_report", map[string]any{"from": from, "to": to}, false)
		var want map[string]any
		if err := json.Unmarshal([]byte(expected), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("get_report = %#v, want %#v", got, want)
		}
	}
	check("2026-09-01", "2026-09-30", `{
 "from":"2026-09-01","to":"2026-09-30",
 "totals":[{"currency":"RUB","total_income":500,"total_expense":112.25,"net":387.75},
 {"currency":"USD","total_income":300,"total_expense":100,"net":200}],
 "income":[{"account_id":8,"account_name":"RUB income","amount":500,"currency":"RUB"},
 {"account_id":9,"account_name":"USD income","amount":300,"currency":"USD"}],
 "expense":[{"account_id":2,"account_name":"Food","amount":112.25,"currency":"RUB"},
 {"account_id":7,"account_name":"USD expenses","amount":100,"currency":"USD"}]}`)
	check("2026-08-01", "2026-08-31", `{"from":"2026-08-01","to":"2026-08-31","income":[],"expense":[],"totals":[]}`)
	call("get_report", map[string]any{"from": "2026-09-30", "to": "2026-09-01"}, true)
	month := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	dashboard, err := h.dashboardMonthlyReport(2, month, purchase.PostDate, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(dashboard.Currencies) != 2 {
		t.Fatalf("currencies: %+v", dashboard.Currencies)
	}
	rub, usd := dashboard.Currencies[0], dashboard.Currencies[1]
	if rub.Currency != "RUB" || rub.Income != 500 || rub.Expense != 112.25 || rub.Net != 387.75 || usd.Currency != "USD" || usd.Income != 300 || usd.Expense != 100 || usd.Net != 200 {
		t.Fatalf("unexpected dashboard: %+v", dashboard.Currencies)
	}
}
