package handlers

import (
	"context"
	"database/sql"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"

	"github.com/evbogdanov/finforme/internal/amount"
)

type auditIssue struct {
	TransactionID, SplitID, AccountID int64
	AccountName                       string
	Problem                           string
}

type financeAudit struct {
	Accounts, Transactions, Splits, Mixed int
	Total, Previous, Next                 int
	Issues                                []auditIssue
}

const auditPageSize = 50

func (h *Handler) FinanceAudit(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	report, err := h.auditFinance(r.Context(), userID, page)
	if err != nil {
		http.Error(w, "Не удалось завершить проверку. Попробуйте ещё раз.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	data := h.pageData(userID, "audit")
	data["Title"] = "Целостность данных"
	data["Audit"] = report
	h.renderTemplate(w, "finance_audit.html", data)
}

// Read a single snapshot. Keep only the account index, the current transaction
// and one page of findings, even when an entire import is malformed.
func (h *Handler) auditFinance(ctx context.Context, userID int64, page int) (financeAudit, error) {
	var report financeAudit
	add := func(issue auditIssue) {
		if report.Total/auditPageSize == page-1 {
			report.Issues = append(report.Issues, issue)
		}
		report.Total++
	}
	tx, err := h.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return financeAudit{}, err
	}
	defer tx.Rollback()
	accounts := map[int64]auditAccount{}
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.name,c.mnemonic,c.fraction FROM accounts a
 LEFT JOIN commodities c ON c.id=a.commodity_id
 WHERE a.user_id=? AND a.account_type<>'ROOT' ORDER BY a.id`, userID)
	if err != nil {
		return financeAudit{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		var code sql.NullString
		var fraction sql.NullInt64
		if err := rows.Scan(&id, &name, &code, &fraction); err != nil {
			return financeAudit{}, err
		}
		currency := strings.ToUpper(strings.TrimSpace(code.String))
		if currency == "" {
			add(auditIssue{AccountID: id, AccountName: name, Problem: "У счёта нет валюты"})
		} else if _, err := amount.Digits(fraction.Int64); err != nil {
			add(auditIssue{AccountID: id, AccountName: name, Problem: "Некорректная точность валюты " + currency})
		}
		accounts[id] = auditAccount{name, currency}
	}
	if err := rows.Err(); err != nil {
		return financeAudit{}, err
	}
	report.Accounts = len(accounts)

	// A split may reference an absent transaction or one belonging to another user.
	// Never load or link the other user's transaction.
	rows, err = tx.QueryContext(ctx, `SELECT s.id,s.account_id,s.value_num,s.value_denom FROM splits s LEFT JOIN transactions t
 ON t.id=s.tx_id AND t.user_id=s.user_id WHERE s.user_id=? AND t.id IS NULL ORDER BY s.id`, userID)
	if err != nil {
		return financeAudit{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var split auditSplit
		if err := rows.Scan(&split.id, &split.account, &split.num, &split.denom); err != nil {
			return financeAudit{}, err
		}
		report.Splits++
		add(auditIssue{SplitID: split.id.Int64, Problem: "Проводка не связана с операцией в этой книге"})
		split.validate(0, accounts, add)
	}
	if err := rows.Err(); err != nil {
		return financeAudit{}, err
	}

	rows, err = tx.QueryContext(ctx, `SELECT t.id,s.id,s.account_id,s.value_num,s.value_denom
 FROM transactions t LEFT JOIN splits s ON s.tx_id=t.id AND s.user_id=t.user_id
 WHERE t.user_id=? ORDER BY t.id,s.id`, userID)
	if err != nil {
		return financeAudit{}, err
	}
	defer rows.Close()
	var current auditTransaction
	for rows.Next() {
		var id int64
		var split auditSplit
		if err := rows.Scan(&id, &split.id, &split.account, &split.num, &split.denom); err != nil {
			return financeAudit{}, err
		}
		if id != current.id {
			if current.id != 0 {
				current.finish(&report, add)
			}
			current = auditTransaction{id: id}
			report.Transactions++
		}
		if !split.id.Valid {
			continue
		}
		report.Splits++
		current.count++
		if currency, valid := split.validate(id, accounts, add); !valid {
			current.invalid = true
		} else if !current.invalid {
			current.post(currency, split.num.Int64, split.denom.Int64)
		}
	}
	if err := rows.Err(); err != nil {
		return financeAudit{}, err
	}
	if current.id != 0 {
		current.finish(&report, add)
	}
	if page > 1 {
		report.Previous = page - 1
	}
	if report.Total > 0 && (report.Total-1)/auditPageSize >= page {
		report.Next = page + 1
	}
	return report, nil
}

type auditAccount struct{ name, currency string }
type auditSplit struct{ id, account, num, denom sql.NullInt64 }

func (s auditSplit) validate(txID int64, accounts map[int64]auditAccount, add func(auditIssue)) (string, bool) {
	a, ok := accounts[s.account.Int64]
	issue := auditIssue{TransactionID: txID, SplitID: s.id.Int64}
	if !ok {
		issue.Problem = "Счёт проводки отсутствует или недоступен в этой книге"
		add(issue)
	} else if a.currency == "" {
		issue.AccountID = s.account.Int64
		issue.AccountName = a.name
		issue.Problem = "Не удалось определить валюту проводки"
		add(issue)
	}
	_, err := amount.Digits(s.denom.Int64)
	switch {
	case !s.num.Valid:
		issue.Problem = "Не указана сумма проводки"
	case !s.denom.Valid:
		issue.Problem = "Не указан знаменатель суммы"
	case err != nil:
		issue.Problem = fmt.Sprintf("Недопустимый знаменатель %d", s.denom.Int64)
	default:
		return a.currency, a.currency != ""
	}
	add(issue)
	return "", false
}

type auditTransaction struct {
	id                                 int64
	count                              int
	currency                           string
	mixed, invalid, positive, negative bool
	total                              big.Rat
}

func (a *auditTransaction) post(currency string, num, denom int64) {
	if a.currency == "" {
		a.currency = currency
	}
	a.mixed = a.mixed || currency != a.currency
	a.positive = a.positive || num > 0
	a.negative = a.negative || num < 0
	if !a.mixed {
		a.total.Add(&a.total, big.NewRat(num, denom))
	}
}

func (a *auditTransaction) finish(report *financeAudit, add func(auditIssue)) {
	if a.mixed && !a.invalid {
		report.Mixed++
	}
	var problem string
	switch {
	case a.count < 2:
		problem = fmt.Sprintf("Недостаточно проводок (%d из 2)", a.count)
	case a.invalid:
		return // Never infer an imbalance from a partial set of amounts.
	case !a.positive || !a.negative:
		problem = "Нет списания или зачисления"
	case !a.mixed && a.total.Sign() != 0:
		delta := strings.TrimRight(strings.TrimRight(a.total.FloatString(8), "0"), ".")
		problem = "Сумма проводок " + strings.ReplaceAll(delta, ".", ",") + " " + a.currency + " вместо нуля"
	default:
		return
	}
	add(auditIssue{TransactionID: a.id, Problem: problem})
}
