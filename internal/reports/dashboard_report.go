package reports

import (
	"database/sql"
	"fmt"
	"net/url"
	"sort"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
)

type MonthCategory struct {
	exact, previous  amount.Value
	AccountID        int64
	Name, URL        string
	Amount, Previous float64
	Change           string
	Bar              float64
}
type monthCurrencyReport struct {
	Currency                                     string
	Income, Expense, Net                         float64
	PreviousIncome, PreviousExpense, PreviousNet float64
	IncomeChange, ExpenseChange, NetChange       string
	Expenses, Incomes                            []MonthCategory
	ExpenseChart                                 expenseChart
	SpendingTrend                                SpendingTrend
	CashFlow                                     cashFlowChart
}
type DashboardMonth struct {
	Value, Label, PreviousLabel, PreviousURL, NextURL string
	Current                                           bool
	Currencies                                        []monthCurrencyReport
}

func ReportMonth(value string, now time.Time) (time.Time, error) {
	if value == "" {
		month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		if now.Day() <= 20 {
			month = month.AddDate(0, -1, 0)
		}
		value = month.Format("2006-01")
	}
	month, err := time.Parse("2006-01", value)
	if err != nil || month.Year() < 1900 || month.Year() > 9998 {
		return time.Time{}, ledger.ValidationError("Выберите месяц в формате ГГГГ-ММ")
	}
	return month, nil
}

func monthLabel(month time.Time) string {
	names := []string{"Январь", "Февраль", "Март", "Апрель", "Май", "Июнь", "Июль", "Август", "Сентябрь", "Октябрь", "Ноябрь", "Декабрь"}
	return fmt.Sprintf("%s %d", names[month.Month()-1], month.Year())
}

func CurrencyLess(a, b string) bool {
	priority := func(c string) int {
		switch c {
		case "RUB":
			return 0
		case "USD":
			return 1
		case "EUR":
			return 2
		case "ARS":
			return 3
		}
		return 4
	}
	if priority(a) != priority(b) {
		return priority(a) < priority(b)
	}
	return a < b
}

func AmountChange(current, previous float64) string {
	return exactChange(amount.Legacy(current), amount.Legacy(previous))
}

func money(v amount.Value) string { return CapitalMoney(toCents(v).Rat()) }
func exactChange(current, previous amount.Value) string {
	delta := current.Sub(previous)
	if delta.Abs().Cmp(amount.Legacy(.005)) < 0 {
		return "Без изменений"
	}
	sign := ""
	if delta.Sign() > 0 {
		sign = "+"
	}
	if previous.Sign() <= 0 {
		return sign + money(delta)
	}
	return fmt.Sprintf("%s%s · %+.0f%%", sign, money(delta), delta.Float64()/previous.Float64()*100)
}

// Legacy numeric fields also support reports constructed by older callers.
func exactOrLegacy(v amount.Value, f float64) amount.Value {
	if v.Sign() == 0 && f != 0 {
		return amount.Legacy(f)
	}
	return v
}

func (c MonthCategory) value() amount.Value { return exactOrLegacy(c.exact, c.Amount) }
func monthCategories(current, previous []CategoryAmount, currency, month string) []MonthCategory {
	rows := map[int64]*MonthCategory{}
	for _, c := range previous {
		if c.Currency == currency {
			rows[c.AccountID] = &MonthCategory{AccountID: c.AccountID, Name: c.AccountName, Previous: c.Amount, previous: exactOrLegacy(c.exact, c.Amount)}
		}
	}
	for _, c := range current {
		if c.Currency != currency {
			continue
		}
		if rows[c.AccountID] == nil {
			rows[c.AccountID] = &MonthCategory{AccountID: c.AccountID, Name: c.AccountName}
		}
		rows[c.AccountID].Amount = c.Amount
		rows[c.AccountID].exact = c.exact
	}
	max := 0.0
	for _, row := range rows {
		if row.Amount > max {
			max = row.Amount
		}
	}
	result := make([]MonthCategory, 0, len(rows))
	for _, row := range rows {
		row.URL = fmt.Sprintf("/finance/account/%d?month=%s", row.AccountID, month)
		row.Change = exactChange(row.value(), row.previous)
		if max > 0 && row.Amount > 0 {
			row.Bar = row.Amount / max
		}
		result = append(result, *row)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Amount != result[j].Amount {
			return result[i].Amount > result[j].Amount
		}
		if result[i].Name != result[j].Name {
			return result[i].Name < result[j].Name
		}
		return result[i].AccountID < result[j].AccountID
	})
	return result
}

func BuildDashboardMonth(month, now time.Time, current, previous *PeriodReport, query url.Values) DashboardMonth {
	result := DashboardMonth{Value: month.Format("2006-01"), Label: monthLabel(month), PreviousLabel: monthLabel(month.AddDate(0, -1, 0)), Current: month.Format("2006-01") == now.Format("2006-01")}
	link := func(offset int) string {
		copy := url.Values{}
		for key, values := range query {
			copy[key] = append([]string(nil), values...)
		}
		copy.Set("month", month.AddDate(0, offset, 0).Format("2006-01"))
		return "/?" + copy.Encode() + "#monthly-report"
	}
	if month.Year() > 1900 || month.Month() > 1 {
		result.PreviousURL = link(-1)
	}
	if month.Year() < 9998 || month.Month() < 12 {
		result.NextURL = link(1)
	}
	currencies := map[string]*monthCurrencyReport{}
	for _, total := range previous.Totals {
		currencies[total.Currency] = &monthCurrencyReport{Currency: total.Currency, PreviousIncome: total.TotalIncome, PreviousExpense: total.TotalExpense, PreviousNet: total.Net}
	}
	for _, total := range current.Totals {
		if currencies[total.Currency] == nil {
			currencies[total.Currency] = &monthCurrencyReport{Currency: total.Currency}
		}
		c := currencies[total.Currency]
		c.Income = total.TotalIncome
		c.Expense = total.TotalExpense
		c.Net = total.Net
	}
	for _, c := range currencies {
		now, before := current.totals[c.Currency], previous.totals[c.Currency]
		c.IncomeChange = exactChange(exactOrLegacy(now.income, c.Income), exactOrLegacy(before.income, c.PreviousIncome))
		c.ExpenseChange = exactChange(exactOrLegacy(now.expense, c.Expense), exactOrLegacy(before.expense, c.PreviousExpense))
		c.NetChange = exactChange(exactOrLegacy(now.income.Sub(now.expense), c.Net), exactOrLegacy(before.income.Sub(before.expense), c.PreviousNet))
		c.Expenses = monthCategories(current.Expense, previous.Expense, c.Currency, result.Value)
		c.ExpenseChart = BuildExpenseChart(c.Expenses)
		c.Incomes = monthCategories(current.Income, previous.Income, c.Currency, result.Value)
		c.CashFlow = BuildCashFlowChart(c.Incomes, c.Expenses)
		result.Currencies = append(result.Currencies, *c)
	}
	sort.Slice(result.Currencies, func(i, j int) bool { return CurrencyLess(result.Currencies[i].Currency, result.Currencies[j].Currency) })
	return result
}

func (h Dashboard) MonthlyReport(userID int64, month, now time.Time, query url.Values) (DashboardMonth, error) {
	current, previous, err := MonthComparison(h.DB, userID, month, now)
	if err != nil {
		return DashboardMonth{}, err
	}
	result := BuildDashboardMonth(month, now, current, previous, query)
	trends, err := h.SpendingTrends(userID, month, now)
	if err != nil {
		return DashboardMonth{}, err
	}
	for i := range result.Currencies {
		report := &result.Currencies[i]
		report.SpendingTrend = trends[report.Currency]
		delete(trends, report.Currency)
	}
	// Spending and refunds can cancel out over a month but still move the daily curve.
	if len(trends) > 0 {
		for currency, trend := range trends {
			zeroChange := AmountChange(0, 0)
			result.Currencies = append(result.Currencies, monthCurrencyReport{
				Currency: currency, SpendingTrend: trend,
				IncomeChange: zeroChange, ExpenseChange: zeroChange, NetChange: zeroChange,
			})
		}
		sort.Slice(result.Currencies, func(i, j int) bool { return CurrencyLess(result.Currencies[i].Currency, result.Currencies[j].Currency) })
	}
	return result, nil
}

type Dashboard struct{ DB *sql.DB }
