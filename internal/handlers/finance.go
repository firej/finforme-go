package handlers

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/accounts"
	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/gnucash"
	"github.com/evbogdanov/finforme/internal/models"
	"github.com/gorilla/mux"
)

// MortgageCalculator - страница ипотечного калькулятора
func (h *Handler) MortgageCalculator(w http.ResponseWriter, r *http.Request) {
	userID, authenticated := h.getUserID(r)

	var data map[string]interface{}
	if authenticated {
		data = h.pageData(userID, "mortgage")
	} else {
		data = map[string]interface{}{"Authenticated": false}
	}
	data["Title"] = "Ипотечный калькулятор"

	h.renderTemplate(w, "mortgage_calculator.html", data)
}

// FinanceIndex - главная страница финансов
func (h *Handler) FinanceIndex(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)

	list, err := h.getAccountsWithBalance(userID)
	if err != nil {
		http.Error(w, "Не удалось загрузить счета", http.StatusInternalServerError)
		return
	}
	// Если нет счетов, показываем welcome страницу
	if len(list) == 0 {
		hasData, err := hasFinanceData(h.db, userID)
		if err != nil {
			http.Error(w, "Не удалось проверить наличие финансовых данных", http.StatusInternalServerError)
			return
		}
		data := h.pageData(userID, "finance")
		data["HasFinanceData"] = hasData
		data["Title"] = "finfor.me"
		h.renderTemplate(w, "finance_welcome.html", data)
		return
	}

	// Строим дерево счетов
	accountTree := accounts.Tree(list)

	// Получаем валюты
	commodities, _ := h.getCommodities()

	data := h.pageData(userID, "finance")
	data["Title"] = "finfor.me"
	data["AccountTree"] = accountTree
	data["Commodities"] = commodities

	h.renderTemplate(w, "finance.html", data)
}

// FinanceAccountView - просмотр транзакций счета
func (h *Handler) FinanceAccountView(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	vars := mux.Vars(r)
	accountIDStr := vars["id"]

	accountID, err := strconv.ParseInt(accountIDStr, 10, 64)
	if err != nil {
		h.NotFound(w, r)
		return
	}

	// Получаем параметр сортировки из URL
	sortOrder := r.URL.Query().Get("sort")
	if sortOrder != "asc" && sortOrder != "desc" {
		sortOrder = "desc" // По умолчанию - от новых к старым
	}

	account, err := h.getAccountByID(userID, accountID)
	if err != nil {
		fmt.Printf("ERROR loading account %d: %v\n", accountID, err)
		if errors.Is(err, sql.ErrNoRows) {
			h.NotFound(w, r)
		} else {
			http.Error(w, "Не удалось загрузить счёт", http.StatusInternalServerError)
		}
		return
	}

	filter, err := parseAccountPageFilter(r.URL.Query())
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	page, err := h.accountTransactionPage(r.Context(), userID, accountID, filter)
	if err != nil {
		http.Error(w, "Не удалось загрузить операции", 500)
		return
	}
	transactions := page.Transactions
	list, err := h.getAccountsWithBalance(userID)
	if err != nil {
		http.Error(w, "Не удалось загрузить баланс", http.StatusInternalServerError)
		return
	}
	accounts.Tree(list)
	for _, a := range list {
		if a.ID == accountID {
			account = a
			break
		}
	}
	commodities, _ := h.getCommodities()

	// Определяем противоположный порядок сортировки для ссылки
	oppositeSortOrder := "asc"
	if sortOrder == "asc" {
		oppositeSortOrder = "desc"
	}

	// Статистика и список доступных месяцев
	totalIncome, totalExpense := page.Income, page.Expense
	incomeCount, expenseCount, totalCount := page.IncomeCount, page.ExpenseCount, page.Total
	monthsSet := map[string]bool{}
	months, err := h.db.Query(`SELECT DISTINCT SUBSTR(CAST(t.post_date AS CHAR),1,7) FROM transactions t WHERE t.user_id=? AND EXISTS(SELECT 1 FROM splits s WHERE s.tx_id=t.id AND s.user_id=t.user_id AND s.account_id=?)`, userID, accountID)
	if err != nil {
		http.Error(w, "Не удалось загрузить периоды", 500)
		return
	}
	for months.Next() {
		var month string
		if err = months.Scan(&month); err != nil {
			break
		}
		monthsSet[month] = true
	}
	if err == nil {
		err = months.Err()
	}
	months.Close()
	if err != nil {
		http.Error(w, "Не удалось загрузить периоды", 500)
		return
	}

	monthNames := []string{
		"Январь", "Февраль", "Март", "Апрель", "Май", "Июнь",
		"Июль", "Август", "Сентябрь", "Октябрь", "Ноябрь", "Декабрь",
	}
	availableMonths := make([]map[string]string, 0, len(monthsSet))
	for ym := range monthsSet {
		parts := strings.SplitN(ym, "-", 2)
		if len(parts) != 2 {
			continue
		}
		month, _ := strconv.Atoi(parts[1])
		if month < 1 || month > 12 {
			continue
		}
		availableMonths = append(availableMonths, map[string]string{
			"Value": ym,
			"Label": fmt.Sprintf("%s %s", monthNames[month-1], parts[0]),
		})
	}
	// Сортируем месяцы по убыванию
	for i := 0; i < len(availableMonths)-1; i++ {
		for j := i + 1; j < len(availableMonths); j++ {
			if availableMonths[i]["Value"] < availableMonths[j]["Value"] {
				availableMonths[i], availableMonths[j] = availableMonths[j], availableMonths[i]
			}
		}
	}

	data := h.pageData(userID, "transactions")
	data["Title"] = account.Name
	data["Account"] = account
	data["AccountPath"] = accounts.Path(list, account)
	data["Transactions"] = transactions
	data["Accounts"] = list
	data["Commodities"] = commodities
	data["SortOrder"] = sortOrder
	data["OppositeSortOrder"] = oppositeSortOrder
	data["ActiveAccountID"] = accountID
	data["TotalIncome"] = totalIncome
	data["TotalExpense"] = totalExpense
	data["TotalCount"] = totalCount
	data["IncomeCount"] = incomeCount
	data["ExpenseCount"] = expenseCount
	reconciliation, err := h.latestReconciliation(userID, accountID)
	if err != nil {
		http.Error(w, "Не удалось загрузить сверку", 500)
		return
	}
	data["Reconciliation"] = reconciliation
	data["AvailableMonths"] = availableMonths
	data["PageOffset"] = page.Offset
	data["PageHasMore"] = page.HasMore
	data["Search"] = filter.Search

	h.renderTemplate(w, "finance_transactions.html", data)
}

func (h *Handler) FinanceAccountEdit(w http.ResponseWriter, r *http.Request) {
	h.accountForm(w, r, mux.Vars(r)["id"], false)
}

func (h *Handler) APIAccountFormGet(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("account_id")
	if id == "0" {
		id = ""
	}
	h.accountForm(w, r, id, true)
}

func (h *Handler) accountForm(w http.ResponseWriter, r *http.Request, raw string, drawer bool) {
	userID, _ := h.getUserID(r)
	var account *models.Account
	if raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			h.NotFound(w, r)
			return
		}
		account, err = h.getAccountByID(userID, id)
		if errors.Is(err, sql.ErrNoRows) {
			h.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Не удалось загрузить счёт", 500)
			return
		}
	}
	list, err := h.getAccounts(userID)
	if err != nil {
		http.Error(w, "Не удалось загрузить счета", 500)
		return
	}
	currencies, err := h.getCommodities()
	if err != nil {
		http.Error(w, "Не удалось загрузить валюты", 500)
		return
	}
	data := map[string]any{}
	template := "finance_account_drawer_form.html"
	if !drawer {
		template = "finance_account.html"
		data = h.pageData(userID, "finance")
		data["Title"] = "Новый счет"
		if account != nil {
			data["Title"] = "Редактирование счета"
		}
	}
	data["Account"] = account
	data["Accounts"] = accounts.ParentChoices(list, account)
	data["Commodities"] = currencies
	h.renderTemplate(w, template, data)
}

// FinanceTransaction - просмотр/редактирование транзакции
func (h *Handler) FinanceTransaction(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	vars := mux.Vars(r)
	accountIDStr := vars["account_id"]
	txIDStr := vars["tx_id"]

	accountID, _ := strconv.ParseInt(accountIDStr, 10, 64)
	if !(accountIDStr == "0" && txIDStr != "") && !h.requirePageAccount(w, r, userID, accountID) {
		return
	}

	var transaction *models.Transaction
	var debit, credit []map[string]interface{}

	if txIDStr != "" {
		txID, _ := strconv.ParseInt(txIDStr, 10, 64)
		transaction, debit, credit = h.getTransaction(userID, txID)
		if transaction == nil {
			h.NotFound(w, r)
			return
		}
	}

	accounts, _ := h.getAccounts(userID)

	data := h.pageData(userID, "transactions")
	data["Title"] = "Транзакция"
	data["Transaction"] = transaction
	data["MetadataOnly"] = transaction != nil && (len(debit) != 1 || len(credit) != 1)
	data["CrossCurrency"] = len(debit) == 1 && len(credit) == 1 && debit[0]["commodity_id"] != credit[0]["commodity_id"]
	data["Debit"] = debit
	data["Credit"] = credit
	data["AccountID"] = accountID
	data["Accounts"] = accounts
	commodities, _ := h.getCommodities()
	commodityMap := map[int64]*models.Commodity{}
	for _, c := range commodities {
		commodityMap[c.ID] = c
	}
	data["CommodityMap"] = commodityMap
	data["MetadataOnly"] = transaction != nil && transactionMetadataOnly(debit, credit, commodityMap)
	if transaction == nil {
		w.Header().Set("Cache-Control", "no-store")
		data["RequestID"] = rand.Text()
	}
	h.renderTemplate(w, "finance_transaction.html", data)
}

// FinanceTransactionsByTag - транзакции по тегу
func (h *Handler) FinanceTransactionsByTag(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	vars := mux.Vars(r)
	tag := vars["tag"]
	if tag == "" {
		tag = r.URL.Query().Get("tag")
	}
	tag = strings.TrimSpace(tag)

	rows, err := h.db.Query(`
		SELECT t.id, t.description, COALESCE(t.comment,''), t.post_date, t.tags,
		       a.id, a.name, a.account_type, a.commodity_id,
		       s.id, s.value_num, s.value_denom
		FROM transactions t
		LEFT JOIN splits s ON t.id = s.tx_id
		LEFT JOIN accounts a ON s.account_id = a.id
		WHERE t.user_id = ? AND INSTR(t.tags, ?) > 0
		ORDER BY t.post_date DESC, t.id DESC
	`, userID, tag)

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	transactionsMap := make(map[int64]map[string]interface{})
	transactions := make([]map[string]interface{}, 0)

	for rows.Next() {
		var txID, accountID, splitID, valueNum, valueDenom int64
		var description, comment, tags, accountName, accountType string
		var postDate time.Time
		var commodityID int64

		rows.Scan(&txID, &description, &comment, &postDate, &tags, &accountID, &accountName,
			&accountType, &commodityID, &splitID, &valueNum, &valueDenom)

		if !hasTransactionTag(tags, tag) {
			continue
		}

		if _, exists := transactionsMap[txID]; !exists {
			transactionsMap[txID] = map[string]interface{}{
				"id":          txID,
				"description": description,
				"comment":     comment,
				"post_date":   postDate.Format("02.01.2006"),
				"tags":        strings.Split(tags, ","),
				"splits":      []map[string]interface{}{},
			}
			transactions = append(transactions, transactionsMap[txID])
		}

		split := map[string]interface{}{
			"account_id":   accountID,
			"account_name": accountName,
			"value":        float64(valueNum) / float64(valueDenom),
		}

		splits := transactionsMap[txID]["splits"].([]map[string]interface{})
		transactionsMap[txID]["splits"] = append(splits, split)
	}

	data := h.pageData(userID, "transactions")
	data["Title"] = fmt.Sprintf("Транзакции с тегом: %s", tag)
	data["Tag"] = tag
	data["Transactions"] = transactions
	h.renderTemplate(w, "finance_transactions_by_tag.html", data)
}

// FinanceSettings - настройки
func (h *Handler) FinanceSettings(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	hasData, err := hasFinanceData(h.db, userID)
	if err != nil {
		http.Error(w, "Не удалось проверить наличие финансовых данных", http.StatusInternalServerError)
		return
	}
	data := h.pageData(userID, "settings")
	data["HasFinanceData"] = hasData
	if hasData {
		var roots int
		if err := h.db.QueryRow("SELECT COUNT(*) FROM accounts WHERE user_id=? AND account_type='ROOT'", userID).Scan(&roots); err != nil {
			http.Error(w, "Не удалось проверить структуру книги", http.StatusInternalServerError)
			return
		}
		data["MultipleRoots"] = roots > 1
	}
	data["Title"] = "Настройки"
	if tokens, err := h.getAPITokens(userID); err == nil {
		data["Tokens"] = tokens
	}
	h.renderTemplate(w, "finance_settings.html", data)
}

// Вспомогательные функции

func (h *Handler) getAccountsWithBalance(userID int64) ([]*models.Account, error) {
	list, err := h.ledger().Accounts(userID, time.Now())
	if err != nil {
		return nil, err
	}
	return accounts.Flatten(list), nil
}

func (h *Handler) getAccounts(userID int64) ([]*models.Account, error) {
	return accounts.List(h.db, userID)
}

func (h *Handler) getAccountByID(userID, id int64) (*models.Account, error) {
	return accounts.Get(h.db, userID, id)
}

func (h *Handler) getCommodities() ([]*models.Commodity, error) {
	rows, err := h.db.Query(`
		SELECT id, namespace, mnemonic, fullname, cusip, fraction, quote_source, quote_tz, sign
		FROM commodities
	`)

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	commodities := make([]*models.Commodity, 0)

	for rows.Next() {
		var c models.Commodity
		var cusip, quoteSource, quoteTZ sql.NullString

		err := rows.Scan(&c.ID, &c.Namespace, &c.Mnemonic, &c.Fullname, &cusip,
			&c.Fraction, &quoteSource, &quoteTZ, &c.Sign)

		if err != nil {
			fmt.Printf("ERROR scanning commodity: %v\n", err)
			continue
		}

		// Преобразуем NullString в обычные строки
		if cusip.Valid {
			c.Cusip = cusip.String
		}
		if quoteSource.Valid {
			c.QuoteSource = quoteSource.String
		}
		if quoteTZ.Valid {
			c.QuoteTZ = quoteTZ.String
		}

		commodities = append(commodities, &c)
	}

	return commodities, nil
}

// Dashboard — страница дашборда с обзором финансов
// Dashboard — редирект на главную страницу (дашборд перенесён на /)
func (h *Handler) Dashboard(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/", http.StatusFound)
}

// renderDashboard — общая логика рендеринга дашборда (используется Index и Dashboard)
func (h *Handler) renderDashboard(w http.ResponseWriter, r *http.Request, userID int64) {
	now := time.Now()
	month, err := reportMonth(r.URL.Query().Get("month"), now)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	report, err := h.dashboardMonthlyReport(userID, month, now, r.URL.Query())
	if err != nil {
		http.Error(w, "Не удалось загрузить отчёт", http.StatusInternalServerError)
		return
	}
	holdings, err := h.capitalHoldings(r.Context(), userID, now)
	if err != nil {
		http.Error(w, "Не удалось загрузить остатки", http.StatusInternalServerError)
		return
	}
	quotes, err := h.capitalQuotes(r.Context(), now)
	if err != nil {
		http.Error(w, "Не удалось загрузить курсы", http.StatusInternalServerError)
		return
	}
	capital := buildDashboardCapital(holdings, quotes, r.URL.Query().Get("currency"), now, r.URL.Query())
	historyQuery := r.URL.Query()
	for _, choice := range capital.Rates {
		if historyQuery.Get(choice.Name) != "" {
			continue
		}
		for _, option := range choice.Options {
			if option.Selected {
				historyQuery.Set(choice.Name, option.Value)
			}
		}
	}
	history, err := h.dashboardCapitalHistory(r.Context(), userID, now, capital.Currency, month.Format("2006-01"), historyQuery)
	if err != nil {
		http.Error(w, "Не удалось загрузить динамику капитала", http.StatusInternalServerError)
		return
	}
	data := h.pageData(userID, "dashboard")
	data["Title"] = "Дашборд"
	data["News"] = h.latestNews()
	data["MonthReport"] = report
	data["Capital"] = capital
	data["CapitalHistory"] = history

	topAccounts, err := h.ledger().ActiveAccounts(userID, now, 7)
	if err != nil {
		http.Error(w, "Не удалось загрузить активные счета", http.StatusInternalServerError)
		return
	}
	data["TopAccounts"] = topAccounts

	// Последние 8 транзакций пользователя
	recentRows, err := h.db.Query(`
		SELECT DISTINCT t.id, t.description, DATE_FORMAT(t.post_date, '%Y-%m-%d') AS post_date,
		       CAST(s.value_num AS DECIMAL(65,16)) * 1.0 / s.value_denom AS amount,
		       a.name AS account_name, a.account_type, c.mnemonic
		FROM transactions t
		JOIN splits s ON s.tx_id = t.id
		JOIN accounts a ON a.id = s.account_id
		JOIN commodities c ON c.id = a.commodity_id
		WHERE t.user_id = ?
		  AND a.account_type NOT IN ('ROOT','EQUITY')
		  AND s.value_num > 0
		ORDER BY t.post_date DESC, t.id DESC
		LIMIT 8
	`, userID)
	var recentTx []map[string]interface{}
	if err == nil {
		defer recentRows.Close()
		for recentRows.Next() {
			var txID int64
			var description, postDate, accountName, accountType, currency string
			var amount float64
			if err := recentRows.Scan(&txID, &description, &postDate, &amount, &accountName, &accountType, &currency); err != nil {
				continue
			}
			if description == "" {
				description = "—"
			}
			recentTx = append(recentTx, map[string]interface{}{
				"ID":          txID,
				"Description": description,
				"PostDate":    postDate,
				"Amount":      amount,
				"Currency":    currency,
				"AccountName": accountName,
				"AccountType": accountType,
			})
		}
	}
	data["RecentTransactions"] = recentTx

	h.renderTemplate(w, "index.html", data)
}

func (h *Handler) getTransaction(userID, txID int64) (*models.Transaction, []map[string]interface{}, []map[string]interface{}) {
	var tx models.Transaction
	err := h.db.QueryRow(`
		SELECT id, COALESCE(description,''), post_date, enter_date, COALESCE(tags,''), COALESCE(comment,'')
		FROM transactions WHERE id = ? AND user_id = ?
	`, txID, userID).Scan(&tx.ID, &tx.Description, &tx.PostDate, &tx.EnterDate, &tx.Tags, &tx.Comment)

	if err != nil {
		return nil, nil, nil
	}

	rows, err := h.db.Query(`
		SELECT s.id, s.account_id, s.value_num, s.value_denom, a.name,
		       a.commodity_id, COALESCE(c.sign, ''), COALESCE(c.mnemonic, '')
		FROM splits s
		LEFT JOIN accounts a ON s.account_id = a.id AND s.user_id = a.user_id
		LEFT JOIN commodities c ON a.commodity_id = c.id
		WHERE s.tx_id = ? AND s.user_id = ?
	`, txID, userID)

	if err != nil {
		return &tx, nil, nil
	}
	defer rows.Close()

	debit := []map[string]interface{}{}
	credit := []map[string]interface{}{}

	for rows.Next() {
		var splitID, accountID, valueNum, valueDenom, commodityID int64
		var accountName, commoditySign, commodityMnemonic string

		rows.Scan(&splitID, &accountID, &valueNum, &valueDenom, &accountName,
			&commodityID, &commoditySign, &commodityMnemonic)

		value := float64(valueNum) / float64(valueDenom)
		split := map[string]interface{}{
			"id":           splitID,
			"account_id":   accountID,
			"account_name": accountName,
			"value":        value,
			"value_exact":  amount.Decimal(valueNum, valueDenom),
			"value_num":    valueNum, "value_denom": valueDenom,
			"commodity_id":       commodityID,
			"commodity_sign":     commoditySign,
			"commodity_mnemonic": commodityMnemonic,
		}

		if value < 0 {
			split["value"] = -value
			split["value_exact"] = strings.TrimPrefix(amount.Decimal(valueNum, valueDenom), "-")
			credit = append(credit, split)
		} else {
			debit = append(debit, split)
		}
	}

	return &tx, debit, credit
}

// APIAccountsGet - получение списка счетов (API)
func (h *Handler) APIAccountsGet(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	accounts, err := h.getAccounts(userID)

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(accounts)
}

// APIAccountSave - сохранение счета (создание или обновление)
func (h *Handler) APIAccountSave(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)

	if err := r.ParseForm(); err != nil {
		writeFinanceError(w, validationError("Некорректная форма"))
		return
	}
	var id, parent int64
	var err error
	if raw := r.FormValue("id"); raw != "" {
		id, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeFinanceError(w, validationError("Некорректный ID счёта"))
			return
		}
	}
	if raw := r.FormValue("account_parent"); raw != "" {
		parent, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || parent < 0 {
			writeFinanceError(w, validationError("Некорректный родительский счёт"))
			return
		}
	}
	currency, err := strconv.ParseInt(r.FormValue("commodity_id"), 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Некорректный ID валюты"))
		return
	}
	name, kind, description := r.FormValue("account_name"), r.FormValue("account_type"), r.FormValue("account_description")
	hidden, placeholder := r.FormValue("hidden") == "1", r.FormValue("placeholder") == "1"
	id, err = accounts.Save(h.db, userID, id, accounts.Change{
		Name: &name, AccountType: &kind, Description: &description, CommodityID: &currency,
		ParentID: &parent, Hidden: &hidden, Placeholder: &placeholder,
	})
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"result": "ok", "id": id})
}

func (h *Handler) APIAccountDelete(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Некорректный ID счёта"))
		return
	}
	if err := accounts.Delete(h.db, userID, id); err != nil {
		writeFinanceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// APITransactionsGet — JSON-список транзакций с фильтрами.
// Параметры: account_id, from, to (YYYY-MM-DD), tag, search, limit, offset.
func (h *Handler) APITransactionsGet(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)

	q := r.URL.Query()
	f := txListFilter{
		Tag:    q.Get("tag"),
		Search: q.Get("search"),
	}
	if v := q.Get("account_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			http.Error(w, "Invalid account_id", http.StatusBadRequest)
			return
		}
		f.AccountID = id
	}
	if v := q.Get("from"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			http.Error(w, "Invalid 'from' date, expected YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		f.From = t
	}
	if v := q.Get("to"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			http.Error(w, "Invalid 'to' date, expected YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		f.To = t
	}
	if v := q.Get("limit"); v != "" {
		f.Limit, _ = strconv.Atoi(v)
	}
	if v := q.Get("offset"); v != "" {
		f.Offset, _ = strconv.Atoi(v)
	}

	transactions, err := h.listTransactions(userID, f)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(transactions)
}

// txListFilter — фильтры списка транзакций
type txListFilter struct {
	AccountID int64     // 0 — все счета
	From      time.Time // zero — без нижней границы
	To        time.Time // zero — без верхней границы (дата включительно)
	Tag       string
	Search    string
	Limit     int // по умолчанию 50, максимум 500
	Offset    int
}

// listTransactions возвращает транзакции пользователя со сплитами (новые сверху).
// Используется API и MCP-инструментами.
func (h *Handler) listTransactions(userID int64, f txListFilter) ([]map[string]interface{}, error) {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 500 {
		f.Limit = 500
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	// Сначала отбираем ID транзакций по фильтрам
	query := `SELECT DISTINCT t.id, t.post_date FROM transactions t`
	args := []interface{}{}
	if f.AccountID != 0 {
		query += ` JOIN splits fs ON fs.tx_id = t.id AND fs.account_id = ?`
		args = append(args, f.AccountID)
	}
	query += ` WHERE t.user_id = ?`
	args = append(args, userID)
	if !f.From.IsZero() {
		query += ` AND t.post_date >= ?`
		args = append(args, f.From)
	}
	if !f.To.IsZero() {
		query += ` AND t.post_date < ?`
		args = append(args, f.To.AddDate(0, 0, 1))
	}
	if f.Tag != "" {
		query += ` AND t.tags LIKE ?`
		args = append(args, "%"+f.Tag+"%")
	}
	if f.Search != "" {
		query += ` AND t.description LIKE ?`
		args = append(args, "%"+f.Search+"%")
	}
	query += ` ORDER BY t.post_date DESC, t.id DESC LIMIT ? OFFSET ?`
	args = append(args, f.Limit, f.Offset)

	rows, err := h.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	txIDs := make([]int64, 0)
	for rows.Next() {
		var id int64
		var postDate time.Time
		if err := rows.Scan(&id, &postDate); err != nil {
			continue
		}
		txIDs = append(txIDs, id)
	}
	if len(txIDs) == 0 {
		return []map[string]interface{}{}, nil
	}

	// Загружаем отобранные транзакции вместе со сплитами
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(txIDs)), ",")
	splitArgs := make([]interface{}, 0, len(txIDs)+1)
	splitArgs = append(splitArgs, userID)
	for _, id := range txIDs {
		splitArgs = append(splitArgs, id)
	}
	splitRows, err := h.db.Query(fmt.Sprintf(`
		SELECT t.id, t.description, COALESCE(t.comment,''), t.post_date, t.tags,
		       s.account_id, COALESCE(a.name, ''), s.value_num, s.value_denom,
		       COALESCE(c.mnemonic, '')
		FROM transactions t
		JOIN splits s ON s.tx_id = t.id
		LEFT JOIN accounts a ON a.id = s.account_id
		LEFT JOIN commodities c ON c.id = a.commodity_id
		WHERE t.user_id = ? AND t.id IN (%s)
	`, placeholders), splitArgs...)
	if err != nil {
		return nil, err
	}
	defer splitRows.Close()

	txMap := make(map[int64]map[string]interface{}, len(txIDs))
	for splitRows.Next() {
		var txID, accountID, valueNum, valueDenom int64
		var description, comment, tags, accountName, currency string
		var postDate time.Time

		if err := splitRows.Scan(&txID, &description, &comment, &postDate, &tags,
			&accountID, &accountName, &valueNum, &valueDenom, &currency); err != nil {
			continue
		}

		if _, exists := txMap[txID]; !exists {
			tagList := make([]string, 0)
			for _, t := range strings.Split(tags, ",") {
				if t = strings.TrimSpace(t); t != "" {
					tagList = append(tagList, t)
				}
			}
			txMap[txID] = map[string]interface{}{
				"id":          txID,
				"date":        postDate.Format("2006-01-02"),
				"time":        postDate.Format("15:04:05"),
				"description": description,
				"comment":     comment,
				"tags":        tagList,
				"splits":      []map[string]interface{}{},
			}
		}

		split := map[string]interface{}{
			"account_id":   accountID,
			"account_name": accountName,
			"amount":       float64(valueNum) / float64(valueDenom),
			"amount_exact": amount.Decimal(valueNum, valueDenom), "value_num": valueNum, "value_denom": valueDenom,
			"currency": currency,
		}
		txMap[txID]["splits"] = append(txMap[txID]["splits"].([]map[string]interface{}), split)
	}

	// Возвращаем в порядке исходной выборки
	result := make([]map[string]interface{}, 0, len(txIDs))
	for _, id := range txIDs {
		if tx, ok := txMap[id]; ok {
			result = append(result, tx)
		}
	}
	return result, nil
}

func (h *Handler) APITransactionSave(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)

	// Парсим форму
	if err := r.ParseForm(); err != nil {
		writeFinanceError(w, validationError("Invalid form data"))
		return
	}

	// Получаем данные из формы
	idStr := r.FormValue("id")
	description := r.FormValue("description")
	postDateStr := r.FormValue("post_date")
	tags := r.FormValue("tags")
	valueStr := r.FormValue("value")
	valueTargetStr := r.FormValue("value_target") // сумма в валюте счёта зачисления (для кросс-валютных)
	debitAccountStr := r.FormValue("debit_account")
	creditAccountStr := r.FormValue("credit_account")

	if description == "" || postDateStr == "" || valueStr == "" || debitAccountStr == "" || creditAccountStr == "" {
		writeFinanceError(w, validationError("Missing required fields"))
		return
	}

	// Парсим дату
	postDate, err := time.Parse("2006-01-02", postDateStr)
	if err != nil {
		writeFinanceError(w, validationError("Invalid date format"))
		return
	}

	// Парсим суммы
	value, err := strconv.ParseFloat(valueStr, 64)
	if err != nil {
		writeFinanceError(w, validationError("Invalid value"))
		return
	}

	// value_target опциональный: если пусто — считаем что валюта одинакова и сумма та же
	var valueTarget *float64
	if valueTargetStr != "" {
		var parsed float64
		parsed, err = strconv.ParseFloat(valueTargetStr, 64)
		valueTarget = &parsed
		if err != nil {
			writeFinanceError(w, validationError("Invalid target value"))
			return
		}
	}

	// Парсим ID счетов
	debitAccountID, err := strconv.ParseInt(debitAccountStr, 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Invalid debit account ID"))
		return
	}

	creditAccountID, err := strconv.ParseInt(creditAccountStr, 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Invalid credit account ID"))
		return
	}

	w.Header().Set("Content-Type", "application/json")

	// Проверяем, это обновление или создание
	var txID int64
	if idStr != "" && idStr != "0" {
		txID, err = strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			writeFinanceError(w, validationError("Invalid transaction ID"))
			return
		}
	}

	savedID, err := h.saveTransaction(userID, txSaveInput{
		RequestID: r.PostForm.Get("request_id"),
		TxID:      txID,
		ValueText: valueStr, TargetText: valueTargetStr, Source: financeSource(r),
		Description:     description,
		Comment:         optionalFormComment(r),
		PostDate:        postDate,
		PostTime:        optionalFormTime(r),
		Tags:            tags,
		Value:           value,
		ValueTarget:     valueTarget,
		DebitAccountID:  debitAccountID,
		CreditAccountID: creditAccountID,
	})
	if err != nil {
		writeFinanceError(w, err)
		return
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"result": "ok",
		"id":     savedID,
	})
}

func (h *Handler) APITransactionDelete(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)

	// Получаем ID транзакции из параметров запроса
	txIDStr := r.URL.Query().Get("id")
	if txIDStr == "" {
		http.Error(w, "Missing transaction ID", http.StatusBadRequest)
		return
	}

	txID, err := strconv.ParseInt(txIDStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid transaction ID", http.StatusBadRequest)
		return
	}

	if err := h.deleteTransaction(userID, txID, financeSource(r)); err != nil {
		var vErr validationError
		if errors.As(err, &vErr) {
			http.Error(w, "Transaction not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Возвращаем пустой ответ для HTMX
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) APIDataDelete(w http.ResponseWriter, r *http.Request) {
	userID, authenticated := h.getUserID(r)
	if !authenticated {
		writeBackupError(w, http.StatusUnauthorized, "Not authenticated")
		return
	}
	tx, err := h.beginFinanceWrite(userID)
	if err == nil {
		defer tx.Rollback()
		err = deleteUserFinanceData(tx, userID)
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		log.Printf("Error deleting financial data for user %d: %v", userID, err)
		writeBackupError(w, http.StatusInternalServerError, "Не удалось удалить финансовые данные")
		return
	}
	log.Printf("User %d deleted their financial data", userID)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
}

func (h *Handler) APIWelcomeCreateEmpty(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
}

// APIWelcomeCreateBase создает базовый набор счетов как в GnuCash
func (h *Handler) APIWelcomeCreateBase(w http.ResponseWriter, r *http.Request) {
	userID, authenticated := h.getUserID(r)
	if !authenticated {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Not authenticated"})
		return
	}

	// Создаем базовый набор счетов
	if err := h.createBaseAccounts(userID); err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
}

// createBaseAccounts создает базовый набор счетов для пользователя
func (h *Handler) createBaseAccounts(userID int64) error {
	// Начинаем транзакцию
	tx, err := h.beginFinanceWrite(userID)
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}
	defer tx.Rollback()

	var hasAccounts bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM accounts WHERE user_id=?)", userID).Scan(&hasAccounts); err != nil {
		return err
	}
	if hasAccounts {
		return validationError("У вас уже есть счета")
	}

	// Получаем ID валюты RUB (по умолчанию 1)
	commodityID := int64(1)

	// Структура для описания счета
	type accountDef struct {
		name        string
		accountType string
		description string
		placeholder int
		children    []accountDef
	}

	// Базовая структура счетов как в GnuCash
	baseAccounts := []accountDef{
		{
			name:        "Активы",
			accountType: models.AccountTypeAsset,
			description: "Все активы",
			placeholder: 1,
			children: []accountDef{
				{
					name:        "Текущие активы",
					accountType: models.AccountTypeAsset,
					description: "Текущие активы",
					placeholder: 1,
					children: []accountDef{
						{
							name:        "Наличные",
							accountType: models.AccountTypeCash,
							description: "Наличные деньги",
							placeholder: 0,
						},
						{
							name:        "Расчетный счет",
							accountType: models.AccountTypeBank,
							description: "Основной банковский счет",
							placeholder: 0,
						},
						{
							name:        "Сберегательный счет",
							accountType: models.AccountTypeBank,
							description: "Сберегательный счет",
							placeholder: 0,
						},
					},
				},
			},
		},
		{
			name:        "Обязательства",
			accountType: models.AccountTypeLiability,
			description: "Все обязательства",
			placeholder: 1,
			children: []accountDef{
				{
					name:        "Кредитная карта",
					accountType: models.AccountTypeLiability,
					description: "Задолженность по кредитной карте",
					placeholder: 0,
				},
				{
					name:        "Займы",
					accountType: models.AccountTypeLiability,
					description: "Займы и кредиты",
					placeholder: 0,
				},
			},
		},
		{
			name:        "Доходы",
			accountType: models.AccountTypeIncome,
			description: "Все доходы",
			placeholder: 1,
			children: []accountDef{
				{
					name:        "Зарплата",
					accountType: models.AccountTypeIncome,
					description: "Заработная плата",
					placeholder: 0,
				},
				{
					name:        "Проценты",
					accountType: models.AccountTypeIncome,
					description: "Процентные доходы",
					placeholder: 0,
				},
				{
					name:        "Прочие доходы",
					accountType: models.AccountTypeIncome,
					description: "Прочие доходы",
					placeholder: 0,
				},
			},
		},
		{
			name:        "Расходы",
			accountType: models.AccountTypeExpense,
			description: "Все расходы",
			placeholder: 1,
			children: []accountDef{
				{
					name:        "Продукты",
					accountType: models.AccountTypeExpense,
					description: "Продукты питания",
					placeholder: 0,
				},
				{
					name:        "Транспорт",
					accountType: models.AccountTypeExpense,
					description: "Транспортные расходы",
					placeholder: 0,
				},
				{
					name:        "Коммунальные услуги",
					accountType: models.AccountTypeExpense,
					description: "Коммунальные платежи",
					placeholder: 1,
					children: []accountDef{
						{
							name:        "Электричество",
							accountType: models.AccountTypeExpense,
							description: "Оплата электроэнергии",
							placeholder: 0,
						},
						{
							name:        "Газ",
							accountType: models.AccountTypeExpense,
							description: "Оплата газа",
							placeholder: 0,
						},
						{
							name:        "Вода",
							accountType: models.AccountTypeExpense,
							description: "Оплата воды",
							placeholder: 0,
						},
						{
							name:        "Интернет",
							accountType: models.AccountTypeExpense,
							description: "Оплата интернета",
							placeholder: 0,
						},
						{
							name:        "Телефон",
							accountType: models.AccountTypeExpense,
							description: "Оплата телефона",
							placeholder: 0,
						},
					},
				},
				{
					name:        "Развлечения",
					accountType: models.AccountTypeExpense,
					description: "Развлечения и отдых",
					placeholder: 0,
				},
				{
					name:        "Одежда",
					accountType: models.AccountTypeExpense,
					description: "Одежда и обувь",
					placeholder: 0,
				},
				{
					name:        "Здоровье",
					accountType: models.AccountTypeExpense,
					description: "Медицина и здоровье",
					placeholder: 0,
				},
				{
					name:        "Образование",
					accountType: models.AccountTypeExpense,
					description: "Образование и обучение",
					placeholder: 0,
				},
				{
					name:        "Подарки",
					accountType: models.AccountTypeExpense,
					description: "Подарки",
					placeholder: 0,
				},
				{
					name:        "Прочие расходы",
					accountType: models.AccountTypeExpense,
					description: "Прочие расходы",
					placeholder: 0,
				},
			},
		},
		{
			name:        "Капитал",
			accountType: models.AccountTypeEquity,
			description: "Собственный капитал",
			placeholder: 1,
			children: []accountDef{
				{
					name:        "Начальный баланс",
					accountType: models.AccountTypeEquity,
					description: "Начальные остатки",
					placeholder: 0,
				},
			},
		},
	}

	// Рекурсивная функция для создания счетов
	var createAccount func(acc accountDef, parentID *int64) error
	createAccount = func(acc accountDef, parentID *int64) error {
		result, err := tx.Exec(`
			INSERT INTO accounts (user_id, name, account_type, commodity_id, commodity_scu,
			                      non_std_scu, parent_id, description, hidden, placeholder)
			VALUES (?, ?, ?, ?, 100, 0, ?, ?, 0, ?)
		`, userID, acc.name, acc.accountType, commodityID, parentID, acc.description, acc.placeholder)

		if err != nil {
			return fmt.Errorf("failed to create account %s: %w", acc.name, err)
		}

		accountID, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("failed to get account ID for %s: %w", acc.name, err)
		}

		// Создаем дочерние счета
		for _, child := range acc.children {
			if err := createAccount(child, &accountID); err != nil {
				return err
			}
		}

		return nil
	}

	// Создаем все счета
	for _, acc := range baseAccounts {
		if err := createAccount(acc, nil); err != nil {
			return err
		}
	}

	// Коммитим транзакцию
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// APIImportGnuCash handles GnuCash SQLite database import
func (h *Handler) APIImportGnuCash(w http.ResponseWriter, r *http.Request) {
	userID, authenticated := h.getUserID(r)
	if !authenticated {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Not authenticated"})
		return
	}

	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Method not allowed"})
		return
	}

	if !h.allowBookUpload(w, userID) {
		return
	}
	// Limit both memory use and the entire upload.
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Failed to parse form"})
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Failed to get file"})
		return
	}
	defer file.Close()

	dst, err := os.CreateTemp("", "finforme-gnucash-*.sqlite")
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Failed to create temp file"})
		return
	}
	tempFile := dst.Name()
	defer dst.Close()
	defer os.Remove(tempFile)

	if _, err := io.Copy(dst, file); err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Failed to save file"})
		return
	}

	if err := dst.Close(); err != nil {
		http.Error(w, "Failed to save file", http.StatusInternalServerError)
		return
	}

	// Import from GnuCash database
	if err := h.importFromGnuCash(userID, tempFile); err != nil {
		log.Printf("Error importing GnuCash data: %v", err)
		writeBookImportError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"result": "ok"})
}

// importFromGnuCash imports data from GnuCash SQLite database
func (h *Handler) importFromGnuCash(userID int64, filename string) error {
	data, err := gnucash.ParseSQLite(filename)
	if err != nil {
		return err
	}
	return h.importFromGnuCashXML(userID, data)
}

// APIImportGnuCashXML handles GnuCash XML file import (compressed gzip)
func (h *Handler) APIImportGnuCashXML(w http.ResponseWriter, r *http.Request) {
	userID, authenticated := h.getUserID(r)
	if !authenticated {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Not authenticated"})
		return
	}

	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Method not allowed"})
		return
	}

	if !h.allowBookUpload(w, userID) {
		return
	}
	// Limit both memory use and the entire upload.
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Failed to parse form"})
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Failed to get file"})
		return
	}
	defer file.Close()

	log.Printf("Importing GnuCash XML file: %s", header.Filename)

	// Read file content
	fileData, err := io.ReadAll(file)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": "Failed to read file"})
		return
	}

	// Parse GnuCash XML
	parsedData, err := gnucash.ParseReaderWithFallback(fileData)
	if err != nil {
		log.Printf("Error parsing GnuCash XML: %v", err)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"result": "error", "message": fmt.Sprintf("Failed to parse GnuCash file: %v", err)})
		return
	}

	// Import parsed data
	if err := h.importFromGnuCashXML(userID, parsedData); err != nil {
		log.Printf("Error importing GnuCash XML data: %v", err)
		writeBookImportError(w, err)
		return
	}

	log.Printf("Successfully imported GnuCash XML: %d accounts, %d transactions",
		len(parsedData.Accounts), len(parsedData.Transactions))

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"result":       "ok",
		"accounts":     len(parsedData.Accounts),
		"transactions": len(parsedData.Transactions),
	})
}

// APITransactionFormGet - возвращает HTML-фрагмент формы для модального окна редактирования/создания транзакции
func (h *Handler) APITransactionFormGet(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)

	txIDStr := r.URL.Query().Get("tx_id")
	accountIDStr := r.URL.Query().Get("account_id")

	accountID, _ := strconv.ParseInt(accountIDStr, 10, 64)
	if accountIDStr != "" && accountIDStr != "0" && !h.requirePageAccount(w, r, userID, accountID) {
		return
	}

	var transaction *models.Transaction
	var debit, credit []map[string]interface{}

	if txIDStr != "" && txIDStr != "0" {
		txID, _ := strconv.ParseInt(txIDStr, 10, 64)
		transaction, debit, credit = h.getTransaction(userID, txID)
		if transaction == nil {
			h.NotFound(w, r)
			return
		}
	}

	accounts, _ := h.getAccounts(userID)
	commodities, _ := h.getCommodities()

	// Карта id → знак/мнемоника, чтобы шаблон мог разметить <option> data-атрибутами
	commodityMap := make(map[int64]*models.Commodity, len(commodities))
	for _, c := range commodities {
		commodityMap[c.ID] = c
	}

	data := map[string]interface{}{
		"Transaction":  transaction,
		"MetadataOnly": transaction != nil && transactionMetadataOnly(debit, credit, commodityMap),
		"Debit":        debit,
		"Credit":       credit,
		"AccountID":    accountID,
		"Accounts":     accounts,
		"CommodityMap": commodityMap,
		"Today":        time.Now().Format("2006-01-02"),
	}

	if transaction == nil {
		w.Header().Set("Cache-Control", "no-store")
		data["RequestID"] = rand.Text()
	}
	h.renderTemplate(w, "finance_transaction_modal_form.html", data)
}

// APITransactionTableGet - возвращает HTML-фрагмент тела таблицы транзакций для обновления без перезагрузки
func (h *Handler) APITransactionTableGet(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)

	accountIDStr := r.URL.Query().Get("account_id")
	sortOrder := r.URL.Query().Get("sort")

	accountID, err := strconv.ParseInt(accountIDStr, 10, 64)
	if err != nil {
		h.NotFound(w, r)
		return
	}

	if !h.requirePageAccount(w, r, userID, accountID) {
		return
	}
	if sortOrder != "asc" && sortOrder != "desc" {
		sortOrder = "desc"
	}

	movements, err := h.ledger().AccountMovements(r.Context(), userID, accountID, sortOrder)
	transactions := transactionRows(accountID, movements)
	if err != nil {
		http.Error(w, "Не удалось загрузить операции", http.StatusInternalServerError)
		return
	}

	data := map[string]interface{}{
		"Transactions": transactions,
		"Account":      map[string]interface{}{"ID": accountID},
	}

	h.renderTemplate(w, "finance_transactions_tbody.html", data)
}

// hasTransactionTag matches a complete comma-separated tag, not a substring.
func hasTransactionTag(tags, wanted string) bool {
	if wanted == "" {
		return false
	}
	for _, tag := range strings.Split(tags, ",") {
		if strings.TrimSpace(tag) == wanted {
			return true
		}
	}
	return false
}
