package reports

import (
	"testing"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
)

func TestSubcentAmountsAccumulateBeforeDisplay(t *testing.T) {
	small, err := amount.Fraction(4, 1000)
	if err != nil {
		t.Fatal(err)
	}
	trend := buildSpendingTrend(dailySpending{current: []amount.Value{small, small}, previous: make([]amount.Value, 2)}, false)
	if trend.CurrentTotal != "0,01" || trend.Days[0].Current != "0,00" {
		t.Fatalf("daily rounding: %+v", trend)
	}
	flow := BuildCashFlowChart([]MonthCategory{{Amount: 0.008, exact: small.Add(small)}}, []MonthCategory{{Amount: .004, exact: small}, {Amount: .004, exact: small}})
	if !flow.Balanced || len(flow.Uses) != 2 || len(flow.Sources) != 1 {
		t.Fatalf("cash flow: %+v", flow)
	}
}
func TestCapitalConversionCombinesBeforeRounding(t *testing.T) {
	holdings := []CapitalHolding{{Currency: "EUR", Assets: "1"}, {Currency: "USD", Assets: "1"}}
	quotes := []CapitalQuote{
		{Base: "EUR", Quote: "RUB", Code: "EUR/RUB", Source: "test", Rate: "0.4"},
		{Base: "USD", Quote: "RUB", Code: "USD/RUB", Source: "test", Rate: "0.4"},
	}
	result := BuildDashboardCapital(holdings, quotes, "RUB", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil)
	if result.Assets != "0,01" || result.netCents.RatString() != "4/5" {
		t.Fatalf("capital: %+v", result)
	}
}
