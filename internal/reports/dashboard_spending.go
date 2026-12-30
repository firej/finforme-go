package reports

import (
	"fmt"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
)

type spendingDay struct {
	Current, Previous string
}

type spendingTick struct {
	Label string
	Y     int
}

type SpendingTrend struct {
	Days                            []spendingDay
	Ticks                           []spendingTick
	CurrentLine, PreviousLine       string
	CurrentArea                     string
	CurrentTotal, PreviousTotal     string
	CurrentThrough, PreviousThrough int
	Change                          string
	ChangeSign                      int
}

type dailySpending struct {
	current, previous []amount.Value
}

func (h Dashboard) SpendingTrends(userID int64, month, now time.Time) (map[string]SpendingTrend, error) {
	previousMonth, month, last := monthBounds(month, now)
	currentDays := last.Day()
	previousDays := month.AddDate(0, 0, -1).Day()
	inProgress := month.Format("2006-01") == now.Format("2006-01")

	end := month.AddDate(0, 0, currentDays)
	rows, err := h.DB.Query(`
		SELECT SUBSTR(CAST(t.post_date AS CHAR), 1, 10), c.mnemonic, s.value_num,s.value_denom
		FROM splits s
		JOIN transactions t ON t.id = s.tx_id AND t.user_id = s.user_id
		JOIN accounts a ON a.id = s.account_id AND a.user_id = s.user_id
		JOIN commodities c ON c.id = a.commodity_id
		WHERE s.user_id = ? AND a.account_type = 'EXPENSE'
		  AND t.post_date >= ? AND t.post_date < ?
		`, userID, previousMonth, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byCurrency := make(map[string]dailySpending)
	for rows.Next() {
		var date, currency string
		var n, d int64
		if err := rows.Scan(&date, &currency, &n, &d); err != nil {
			return nil, err
		}
		value, err := amount.Fraction(n, d)
		if err != nil {
			return nil, err
		}
		day, err := time.Parse("2006-01-02", date)
		if err != nil {
			return nil, err
		}
		series, ok := byCurrency[currency]
		if !ok {
			series = dailySpending{make([]amount.Value, currentDays), make([]amount.Value, previousDays)}
			byCurrency[currency] = series
		}
		if day.Before(month) {
			series.previous[day.Day()-1] = series.previous[day.Day()-1].Add(value)
		} else {
			series.current[day.Day()-1] = series.current[day.Day()-1].Add(value)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	trends := make(map[string]SpendingTrend, len(byCurrency))
	for currency, series := range byCurrency {
		trends[currency] = buildSpendingTrend(series, inProgress)
	}
	return trends, nil
}

func buildSpendingTrend(series dailySpending, inProgress bool) SpendingTrend {
	var low, high amount.Value
	accumulate := func(daily []amount.Value) {
		var total amount.Value
		for i, value := range daily {
			total = total.Add(value)
			daily[i] = total
			if total.Cmp(low) < 0 {
				low = total
			}
			if total.Cmp(high) > 0 {
				high = total
			}
		}
	}
	accumulate(series.current)
	accumulate(series.previous)

	currentDays, previousDays := len(series.current), len(series.previous)
	through := previousDays
	if inProgress {
		through = min(currentDays, previousDays)
	}
	currentTotal, previousTotal := series.current[currentDays-1], series.previous[through-1]
	trend := SpendingTrend{
		CurrentThrough: currentDays, PreviousThrough: through,
		CurrentTotal:  money(currentTotal),
		PreviousTotal: money(previousTotal),
		Change:        exactChange(currentTotal, previousTotal),
	}
	if currentTotal.Cmp(previousTotal) < 0 {
		trend.ChangeSign = -1
	} else if currentTotal.Cmp(previousTotal) > 0 {
		trend.ChangeSign = 1
	}
	dayCount := max(currentDays, previousDays)
	for i := 0; i < dayCount; i++ {
		day := spendingDay{Current: "—", Previous: "—"}
		if i < currentDays {
			day.Current = money(series.current[i])
		}
		if i < previousDays {
			day.Previous = money(series.previous[i])
		}
		trend.Days = append(trend.Days, day)
	}

	span := high.Sub(low).Float64()
	if span == 0 {
		return trend
	}
	y := func(value amount.Value) float64 { return 8 + 84*high.Sub(value).Float64()/span }
	line := func(values []amount.Value) string {
		var path strings.Builder
		fmt.Fprintf(&path, "M0 %.3f", y(amount.Value{}))
		for i, value := range values {
			fmt.Fprintf(&path, " L%.3f %.3f", 100*float64(i+1)/float64(dayCount), y(value))
		}
		return path.String()
	}
	trend.PreviousLine = line(series.previous)
	trend.CurrentLine = line(series.current)
	trend.CurrentArea = fmt.Sprintf("%s L%.3f %.3f H0 Z", trend.CurrentLine, 100*float64(currentDays)/float64(dayCount), y(amount.Value{}))
	for i, value := range []float64{high.Float64(), high.Float64() - span/2, low.Float64()} {
		label := FormatMoney(value)
		if value <= -1000 || value >= 1000 {
			label = FormatMoneyShort(value)
		}
		trend.Ticks = append(trend.Ticks, spendingTick{Label: label, Y: 8 + 42*i})
	}
	return trend
}
