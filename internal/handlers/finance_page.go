package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
)

const transactionPageSize = ledger.PageSize

type accountPageFilter = ledger.PageFilter
type accountTransactionPage struct {
	ledger.PageStats
	Transactions []map[string]any
}

func (p accountTransactionPage) caption() string {
	if len(p.Transactions) == 0 {
		return "Нет операций"
	}
	return fmt.Sprintf("%d–%d из %d", p.Offset+1, p.Offset+len(p.Transactions), p.Total)
}

func parseAccountPageFilter(q url.Values) (accountPageFilter, error) {
	f := accountPageFilter{Sort: q.Get("sort"), Search: q.Get("search")}
	if f.Sort != "asc" {
		f.Sort = "desc"
	}
	var err error
	for _, field := range []struct {
		name   string
		target *time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if q.Get(field.name) != "" {
			*field.target, err = time.Parse("2006-01-02", q.Get(field.name))
			if err != nil {
				return f, validationError("Некорректный период")
			}
		}
	}
	if q.Get("month") != "" && f.From.IsZero() {
		f.From, err = time.Parse("2006-01", q.Get("month"))
		if err != nil {
			return f, validationError("Некорректный месяц")
		}
		f.To = f.From.AddDate(0, 1, 0)
	}
	if !f.From.IsZero() && !f.To.IsZero() && !f.To.After(f.From) {
		return f, validationError("Конец периода должен быть позже начала")
	}
	if q.Get("offset") != "" {
		f.Offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil || f.Offset < 0 {
			return f, validationError("Некорректная страница")
		}
	}
	if q.Get("focus") != "" {
		f.Focus, err = strconv.ParseInt(q.Get("focus"), 10, 64)
		if err != nil || f.Focus <= 0 {
			return f, validationError("Некорректная операция")
		}
		f.From = time.Time{}
		f.To = time.Time{}
		f.Search = ""
	}
	if len(f.Search) > 1000 {
		return f, validationError("Слишком длинный поисковый запрос")
	}
	return f, nil
}

func (h *Handler) accountTransactionPage(ctx context.Context, userID, accountID int64, f accountPageFilter) (accountTransactionPage, error) {
	page, err := h.ledger().AccountPage(ctx, userID, accountID, f)
	if err != nil {
		return accountTransactionPage{}, err
	}
	return accountTransactionPage{PageStats: page.PageStats, Transactions: transactionRows(accountID, page.Rows)}, nil
}

func transactionRows(accountID int64, rows []ledger.Movement) []map[string]any {
	result := make([]map[string]any, 0, len(rows))
	today := time.Now().Format(time.DateOnly)
	for _, m := range rows {
		names := make([]string, 0, len(m.Others))
		others := make([]map[string]any, 0, len(m.Others))
		otherID := accountID
		if len(m.Others) > 0 {
			otherID = m.Others[0].ID
		}
		for _, a := range m.Others {
			names = append(names, a.Name)
			others = append(others, map[string]any{"id": a.ID, "name": a.Name})
		}
		result = append(result, map[string]any{
			"id": m.ID, "post_date": m.Date.Format("02.01.2006"), "post_date_raw": m.Date,
			"description": m.Description, "comment": m.Comment, "tags": strings.Split(m.Tags, ","),
			"plus_balance_changing": m.Income, "balance_changing": m.Expense, "value_change": m.Income - m.Expense,
			"account_balance": m.Balance, "account_name": strings.Join(names, ", "), "account_id": otherID,
			"other_accounts": others, "checked": m.Checked, "future": m.Date.Format(time.DateOnly) > today,
		})
	}
	return result
}

func (h *Handler) APITransactionPage(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	id, err := strconv.ParseInt(r.URL.Query().Get("account_id"), 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Некорректный счёт"))
		return
	}
	f, err := parseAccountPageFilter(r.URL.Query())
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	page, err := h.accountTransactionPage(r.Context(), userID, id, f)
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	var html bytes.Buffer
	if err := h.templates.ExecuteTemplate(&html, "finance_transactions_tbody.html", map[string]any{"Transactions": page.Transactions, "Account": map[string]any{"ID": id}}); err != nil {
		writeFinanceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"html": html.String(), "caption": page.caption(), "total": page.Total, "income": formatAmount(page.Income), "expense": formatAmount(page.Expense), "income_count": page.IncomeCount, "expense_count": page.ExpenseCount, "offset": page.Offset, "has_more": page.HasMore})
}
