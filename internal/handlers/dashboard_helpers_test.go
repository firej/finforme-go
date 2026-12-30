package handlers

import (
	"context"
	"net/url"
	"time"

	"github.com/evbogdanov/finforme/internal/mcptools"
	"github.com/evbogdanov/finforme/internal/reports"
)

type monthCategory = reports.MonthCategory
type capitalHolding = reports.CapitalHolding
type capitalQuote = reports.CapitalQuote
type capitalHistoryRow = reports.CapitalHistoryRow
type capitalSnapshot = reports.CapitalSnapshot

var amountChange = reports.AmountChange
var buildDashboardMonth = reports.BuildDashboardMonth
var buildCashFlowChart = reports.BuildCashFlowChart
var historyDates = reports.HistoryDates
var historyQuotesAt = reports.HistoryQuotesAt
var buildCapitalHistory = reports.BuildCapitalHistory
var buildCapitalTrend = reports.BuildCapitalTrend
var buildExpenseChart = reports.BuildExpenseChart

func (h *Handler) dashboardSpendingTrends(userID int64, month, now time.Time) (map[string]reports.SpendingTrend, error) {
	return reports.Dashboard{DB: h.db}.SpendingTrends(userID, month, now)
}

func (h *Handler) capitalSnapshots(ctx context.Context, userID int64, dates []time.Time) ([]capitalSnapshot, bool, error) {
	return reports.Dashboard{DB: h.db}.CapitalSnapshots(ctx, userID, dates)
}

func (h *Handler) capitalQuoteHistory(ctx context.Context, dates []time.Time) ([]capitalQuote, error) {
	return reports.Dashboard{DB: h.db}.CapitalQuoteHistory(ctx, dates)
}

var reportMonth = reports.ReportMonth
var capitalMoney = reports.CapitalMoney
var buildDashboardCapital = reports.BuildDashboardCapital

func (h *Handler) dashboardMonthlyReport(userID int64, month, now time.Time, query url.Values) (reports.DashboardMonth, error) {
	return reports.Dashboard{DB: h.db}.MonthlyReport(userID, month, now, query)
}

func (h *Handler) capitalHoldings(ctx context.Context, userID int64, date time.Time) ([]reports.CapitalHolding, error) {
	return reports.Dashboard{DB: h.db}.CapitalHoldings(ctx, userID, date)
}

func (h *Handler) capitalQuotes(ctx context.Context, date time.Time) ([]reports.CapitalQuote, error) {
	return reports.Dashboard{DB: h.db}.CapitalQuotes(ctx, date)
}

func (h *Handler) dashboardCapitalHistory(ctx context.Context, userID int64, now time.Time, base, selectedMonth string, query url.Values) (reports.DashboardHistory, error) {
	return reports.Dashboard{DB: h.db}.CapitalHistory(ctx, userID, now, base, selectedMonth, query)
}

type CategoryAmount = reports.CategoryAmount
type PeriodReport = reports.PeriodReport
type CurrencyPeriodTotal = reports.CurrencyPeriodTotal

func (h *Handler) periodReport(userID int64, from, to time.Time) (*PeriodReport, error) {
	return reports.Period(h.db, userID, from, to)
}

type AccountBalance = mcptools.AccountBalance

func (h *Handler) accountsWithBalances(userID int64) ([]AccountBalance, error) {
	return h.tools().AccountsWithBalances(userID)
}
