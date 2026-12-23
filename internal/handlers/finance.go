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

	accounts, err := h.getAccountsWithBalance(userID)
	if err != nil {
		http.Error(w, "Не удалось загрузить счета", http.StatusInternalServerError)
		return
	}
	accountsMap := make(map[int64]*models.Account, len(accounts))
	for _, acc := range accounts {
		accountsMap[acc.ID] = acc
	}

	// Если нет счетов, показываем welcome страницу
	if len(accounts) == 0 {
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
	accountTree := h.buildAccountTree(accounts, accountsMap)

	// Получаем валюты
	commodities, _ := h.getCommodities()

	data := h.pageData(userID, "finance")
	data["Title"] = "finfor.me"
	data["AccountTree"] = accountTree
	data["Commodities"] = commodities

	h.renderTemplate(w, "finance.html", data)
}

// buildAccountTree строит древовидную структуру счетов
func (h *Handler) buildAccountTree(accounts []*models.Account, accountsMap map[int64]*models.Account) []*models.Account {
	// Находим корневые счета (без родителя или с ROOT типом)
	rootAccounts := make([]*models.Account, 0)

	for _, acc := range accounts {
		if acc.ParentID == nil || acc.AccountType == models.AccountTypeRoot {
			rootAccounts = append(rootAccounts, acc)
		} else if _, parentExists := accountsMap[*acc.ParentID]; !parentExists {
			// Родитель не в карте (например ROOT был исключён из списка) — считаем корневым
			rootAccounts = append(rootAccounts, acc)
		}
	}

	// Сортируем корневые счета по ID для стабильности
	h.sortAccountsByID(rootAccounts)

	// Рекурсивно строим дерево для каждого корневого счета
	for _, root := range rootAccounts {
		h.buildAccountChildren(root, accountsMap, []string{}, 0)
	}

	return rootAccounts
}

// buildAccountChildren рекурсивно строит дочерние счета и вычисляет TreeLines
func (h *Handler) buildAccountChildren(parent *models.Account, accountsMap map[int64]*models.Account, parentLines []string, level int) {
	parent.Childs = make([]*models.Account, 0)

	for _, acc := range accountsMap {
		if acc.ParentID != nil && *acc.ParentID == parent.ID {
			parent.Childs = append(parent.Childs, acc)
		}
	}

	// Сортируем дочерние счета по ID для стабильности
	h.sortAccountsByID(parent.Childs)

	// Считаем видимые дочерние счета для определения последнего
	visibleChilds := make([]*models.Account, 0)
	for _, child := range parent.Childs {
		if child.AccountType != models.AccountTypeRoot && child.Hidden == 0 {
			visibleChilds = append(visibleChilds, child)
		}
	}

	// Рекурсивно обрабатываем дочерние счета с вычислением TreeLines
	visibleIdx := 0
	for _, child := range parent.Childs {
		isVisible := child.AccountType != models.AccountTypeRoot && child.Hidden == 0
		if isVisible {
			isLast := visibleIdx == len(visibleChilds)-1
			child.IsLast = isLast
			child.Level = level

			// Строим TreeLines для этого дочернего элемента
			child.TreeLines = make([]string, len(parentLines)+1)
			copy(child.TreeLines, parentLines)

			if isLast {
				child.TreeLines[len(parentLines)] = "corner" // └
			} else {
				child.TreeLines[len(parentLines)] = "tee" // ├
			}

			// Для дочерних элементов этого узла: если текущий не последний, рисуем вертикальную линию
			childParentLines := make([]string, len(parentLines)+1)
			copy(childParentLines, parentLines)
			if isLast {
				childParentLines[len(parentLines)] = "blank" // пустое место
			} else {
				childParentLines[len(parentLines)] = "pipe" // │
			}

			h.buildAccountChildren(child, accountsMap, childParentLines, level+1)
			visibleIdx++
		} else {
			// Для скрытых/ROOT счетов тоже строим дерево (на случай если у них есть видимые потомки)
			h.buildAccountChildren(child, accountsMap, parentLines, level)
		}
	}
}

// sortAccountsByID сортирует счета по ID
func (h *Handler) sortAccountsByID(accounts []*models.Account) {
	for i := 0; i < len(accounts)-1; i++ {
		for j := i + 1; j < len(accounts); j++ {
			if accounts[i].ID > accounts[j].ID {
				accounts[i], accounts[j] = accounts[j], accounts[i]
			}
		}
	}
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

	// Получаем информацию о счете
	var account models.Account
	var parentID sql.NullInt64
	var code, description sql.NullString
	err = h.db.QueryRow(`
		SELECT id, name, account_type, commodity_id, commodity_scu, non_std_scu,
		       parent_id, code, description, hidden, placeholder
		FROM accounts WHERE id = ? AND user_id = ?
	`, accountID, userID).Scan(&account.ID, &account.Name, &account.AccountType,
		&account.CommodityID, &account.CommoditySCU, &account.NonStdSCU,
		&parentID, &code, &description, &account.Hidden, &account.Placeholder)

	if err != nil {
		fmt.Printf("ERROR loading account %d: %v\n", accountID, err)
		if errors.Is(err, sql.ErrNoRows) {
			h.NotFound(w, r)
		} else {
			http.Error(w, "Не удалось загрузить счёт", http.StatusInternalServerError)
		}
		return
	}

	if parentID.Valid {
		account.ParentID = &parentID.Int64
	}
	if code.Valid {
		account.Code = code.String
	}
	if description.Valid {
		account.Description = description.String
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
	accounts, err := h.getAccountsWithBalance(userID)
	if err != nil {
		http.Error(w, "Не удалось загрузить баланс", http.StatusInternalServerError)
		return
	}
	accountsByID := make(map[int64]*models.Account, len(accounts))
	for _, a := range accounts {
		accountsByID[a.ID] = a
	}
	h.buildAccountTree(accounts, accountsByID)
	for _, a := range accounts {
		if a.ID == accountID {
			account = *a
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
	data["Account"] = &account
	var accountPath []*models.Account
	seenParents := map[int64]bool{account.ID: true}
	for parentID := account.ParentID; parentID != nil; {
		parent := accountsByID[*parentID]
		if parent == nil || seenParents[parent.ID] {
			break
		}
		seenParents[parent.ID] = true
		if parent.AccountType != models.AccountTypeRoot {
			accountPath = append(accountPath, parent)
		}
		parentID = parent.ParentID
	}
	for i, j := 0, len(accountPath)-1; i < j; i, j = i+1, j-1 {
		accountPath[i], accountPath[j] = accountPath[j], accountPath[i]
	}
	data["AccountPath"] = accountPath
	data["Transactions"] = transactions
	data["Accounts"] = accounts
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

// FinanceAccountEdit - создание/редактирование счета
func (h *Handler) FinanceAccountEdit(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	vars := mux.Vars(r)
	accountIDStr := vars["id"]

	accounts, err := h.getAccounts(userID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get accounts: %v", err), http.StatusInternalServerError)
		return
	}

	commodities, err := h.getCommodities()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get commodities: %v", err), http.StatusInternalServerError)
		return
	}

	if accountIDStr == "" {
		// Создание нового счета
		data := h.pageData(userID, "finance")
		data["Title"] = "Новый счет"
		data["Accounts"] = accountParentChoices(accounts, nil)
		data["Commodities"] = commodities
		h.renderTemplate(w, "finance_account.html", data)
		return
	}

	// Редактирование существующего счета
	accountID, err := strconv.ParseInt(accountIDStr, 10, 64)
	if err != nil {
		h.NotFound(w, r)
		return
	}

	var account models.Account
	var parentID sql.NullInt64
	var code, description sql.NullString
	err = h.db.QueryRow(`
		SELECT id, name, account_type, commodity_id, commodity_scu, non_std_scu,
		       parent_id, code, description, hidden, placeholder
		FROM accounts WHERE id = ? AND user_id = ?
	`, accountID, userID).Scan(&account.ID, &account.Name, &account.AccountType,
		&account.CommodityID, &account.CommoditySCU, &account.NonStdSCU,
		&parentID, &code, &description, &account.Hidden, &account.Placeholder)

	if err != nil {
		fmt.Printf("ERROR loading account for edit %d: %v\n", accountID, err)
		if errors.Is(err, sql.ErrNoRows) {
			h.NotFound(w, r)
		} else {
			http.Error(w, "Не удалось загрузить счёт", http.StatusInternalServerError)
		}
		return
	}

	if parentID.Valid {
		account.ParentID = &parentID.Int64
	}
	if code.Valid {
		account.Code = code.String
	}
	if description.Valid {
		account.Description = description.String
	}

	data := h.pageData(userID, "finance")
	data["Title"] = "Редактирование счета"
	data["Account"] = account
	data["Accounts"] = accountParentChoices(accounts, &account)
	data["Commodities"] = commodities
	h.renderTemplate(w, "finance_account.html", data)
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

// getAccountsWithBalance загружает счета пользователя вместе с балансом (для сайдбара).
func (h *Handler) getAccountsWithBalance(userID int64) ([]*models.Account, error) {
	rows, err := h.db.Query(`
		SELECT a.id, a.name, a.account_type, a.commodity_id, a.commodity_scu,
		       a.non_std_scu, a.parent_id, a.code, a.description, a.hidden, a.placeholder,
		       COALESCE(SUM(CAST(s.value_num AS DECIMAL(65,16)) * 100.0 / s.value_denom), 0) AS balance, c.mnemonic
		FROM accounts a
		LEFT JOIN splits s ON a.id = s.account_id AND s.user_id = a.user_id
		JOIN commodities c ON c.id = a.commodity_id
		WHERE a.user_id = ?
		GROUP BY a.id, a.name, a.account_type, a.commodity_id, a.commodity_scu, a.non_std_scu, a.parent_id, a.code, a.description, a.hidden, a.placeholder, c.mnemonic
		ORDER BY a.name
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	allAccounts := make([]*models.Account, 0)
	accountsMap := make(map[int64]*models.Account)

	for rows.Next() {
		var acc models.Account
		var parentID sql.NullInt64
		var code, description sql.NullString
		var balanceRaw float64

		err := rows.Scan(&acc.ID, &acc.Name, &acc.AccountType, &acc.CommodityID,
			&acc.CommoditySCU, &acc.NonStdSCU, &parentID, &code, &description,
			&acc.Hidden, &acc.Placeholder, &balanceRaw, &acc.Currency)
		if err != nil {
			return nil, err
		}

		if parentID.Valid {
			acc.ParentID = &parentID.Int64
		}
		if code.Valid {
			acc.Code = code.String
		}
		if description.Valid {
			acc.Description = description.String
		}

		// Keep the ledger sign. DisplayBalances handles income in the UI.
		acc.Balance = balanceRaw / 100.0

		allAccounts = append(allAccounts, &acc)
		accountsMap[acc.ID] = &acc
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := h.flattenAccountsHierarchy(allAccounts, accountsMap)
	return result, nil
}

func (h *Handler) getAccounts(userID int64) ([]*models.Account, error) {
	rows, err := h.db.Query(`
		SELECT id, name, account_type, commodity_id, commodity_scu, non_std_scu,
		       parent_id, code, description, hidden, placeholder
		FROM accounts WHERE user_id = ?
		ORDER BY name
	`, userID)

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	allAccounts := make([]*models.Account, 0)
	accountsMap := make(map[int64]*models.Account)

	for rows.Next() {
		var acc models.Account
		var parentID sql.NullInt64
		var code, description sql.NullString

		err := rows.Scan(&acc.ID, &acc.Name, &acc.AccountType, &acc.CommodityID,
			&acc.CommoditySCU, &acc.NonStdSCU, &parentID, &code, &description,
			&acc.Hidden, &acc.Placeholder)

		if err != nil {
			fmt.Printf("ERROR scanning account in getAccounts: %v\n", err)
			continue
		}

		if parentID.Valid {
			acc.ParentID = &parentID.Int64
		}
		if code.Valid {
			acc.Code = code.String
		}
		if description.Valid {
			acc.Description = description.String
		}

		allAccounts = append(allAccounts, &acc)
		accountsMap[acc.ID] = &acc
	}

	// Строим дерево и получаем плоский список в правильном порядке
	result := h.flattenAccountsHierarchy(allAccounts, accountsMap)

	return result, nil
}

// flattenAccountsHierarchy возвращает плоский список счетов с правильной иерархией
func (h *Handler) flattenAccountsHierarchy(accounts []*models.Account, accountsMap map[int64]*models.Account) []*models.Account {
	// Находим счета верхнего уровня (дочерние ROOT или без родителя, исключая сам ROOT)
	topLevelAccounts := make([]*models.Account, 0)
	for _, acc := range accounts {
		// Пропускаем ROOT счет
		if acc.AccountType == models.AccountTypeRoot {
			continue
		}
		// В старых объединённых книгах может быть несколько ROOT.
		if acc.ParentID != nil {
			parent := accountsMap[*acc.ParentID]
			if parent == nil || parent.AccountType != models.AccountTypeRoot {
				continue
			}
		}
		topLevelAccounts = append(topLevelAccounts, acc)
	}

	// Сортируем счета верхнего уровня по имени
	h.sortAccountsByName(topLevelAccounts)

	// Рекурсивно добавляем счета в плоский список
	result := make([]*models.Account, 0, len(accounts))
	var addAccountWithChildren func(acc *models.Account, level int)
	addAccountWithChildren = func(acc *models.Account, level int) {
		// Пропускаем ROOT счета
		if acc.AccountType == models.AccountTypeRoot {
			return
		}

		acc.Level = level
		// Создаем отступы с помощью неразрывных пробелов (4 пробела на уровень)
		indent := strings.Repeat("    ", level)
		acc.DisplayName = indent + acc.Name
		result = append(result, acc)

		// Находим дочерние счета
		children := make([]*models.Account, 0)
		for _, child := range accounts {
			if child.ParentID != nil && *child.ParentID == acc.ID && child.AccountType != models.AccountTypeRoot {
				children = append(children, child)
			}
		}

		// Сортируем дочерние счета по имени
		h.sortAccountsByName(children)

		// Рекурсивно добавляем дочерние счета
		for _, child := range children {
			addAccountWithChildren(child, level+1)
		}
	}

	for _, topLevel := range topLevelAccounts {
		addAccountWithChildren(topLevel, 0)
	}

	return result
}

// sortAccountsByName сортирует счета по имени
func (h *Handler) sortAccountsByName(accounts []*models.Account) {
	for i := 0; i < len(accounts)-1; i++ {
		for j := i + 1; j < len(accounts); j++ {
			if accounts[i].Name > accounts[j].Name {
				accounts[i], accounts[j] = accounts[j], accounts[i]
			}
		}
	}
}

// validateParentAccount проверяет, что родительский счёт принадлежит пользователю
// и не создаёт цикл (родитель не является самим счётом или его потомком).
// accountID = 0 при создании нового счёта.
func validateParentAccount(q interface {
	QueryRow(string, ...interface{}) *sql.Row
}, userID, accountID, parentID int64) error {
	current := parentID
	seen := make(map[int64]bool)
	for current != 0 {
		if seen[current] {
			return fmt.Errorf("в иерархии родительского счёта обнаружен цикл")
		}
		seen[current] = true
		if current == accountID {
			return fmt.Errorf("родительский счёт не может быть самим счётом или его потомком")
		}
		var next sql.NullInt64
		err := q.QueryRow(
			`SELECT parent_id FROM accounts WHERE id = ? AND user_id = ?`,
			current, userID,
		).Scan(&next)
		if err != nil {
			return fmt.Errorf("родительский счёт не найден")
		}
		if !next.Valid {
			return nil
		}
		current = next.Int64
	}
	return nil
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

	// 7 счетов-активов с самой свежей транзакционной активностью
	topRows, err := h.db.Query(`
		SELECT a.id, a.name, a.account_type,
		       COALESCE(SUM(CAST(s.value_num AS DECIMAL(65,16)) * 100.0 / s.value_denom), 0) / 100.0 AS balance,
		       MAX(t.post_date) AS last_tx, c.mnemonic
		FROM accounts a
		JOIN splits s ON s.account_id = a.id
		JOIN transactions t ON t.id = s.tx_id
		JOIN commodities c ON c.id = a.commodity_id
		WHERE a.user_id = ?
		  AND a.account_type IN ('ASSET','BANK','CASH')
		  AND a.hidden = 0
		GROUP BY a.id, a.name, a.account_type, c.mnemonic
		ORDER BY last_tx DESC
		LIMIT 7
	`, userID)
	var topAccounts []map[string]interface{}
	if err != nil {
		fmt.Printf("ERROR querying top accounts: %v\n", err)
	} else {
		defer topRows.Close()
		for topRows.Next() {
			var id int64
			var name, accountType, currency string
			var balance float64
			var lastTx sql.NullTime
			if err := topRows.Scan(&id, &name, &accountType, &balance, &lastTx, &currency); err != nil {
				fmt.Printf("ERROR scanning top account row: %v\n", err)
				continue
			}
			topAccounts = append(topAccounts, map[string]interface{}{
				"ID":          id,
				"Name":        name,
				"AccountType": accountType,
				"Balance":     balance,
				"Currency":    currency,
			})
		}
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

func (h *Handler) getAccountTransactions(userID, accountID int64, sortOrder string) []map[string]interface{} {
	// Всегда получаем транзакции в хронологическом порядке для расчета баланса
	// Используем JOIN вместо IN (SELECT ...) для лучшей производительности
	rows, err := h.db.Query(`
		SELECT t.id, t.description, COALESCE(t.comment,''), t.post_date, t.tags,
		       s.id, s.account_id, s.value_num, s.value_denom,
		       a.name, current_account.account_type
		FROM transactions t
		JOIN accounts current_filter ON current_filter.id = ? AND current_filter.user_id = ?
		JOIN accounts current_account ON current_account.id = current_filter.id
		JOIN splits s ON t.id = s.tx_id
		LEFT JOIN accounts a ON s.account_id = a.id
		WHERE t.user_id = ? AND EXISTS (SELECT 1 FROM splits own WHERE own.tx_id=t.id AND own.account_id=current_filter.id AND own.user_id=t.user_id)
		ORDER BY t.post_date ASC, t.id ASC, s.id ASC
	`, accountID, userID, userID)

	if err != nil {
		return []map[string]interface{}{}
	}
	defer rows.Close()

	transactionsMap := make(map[int64]map[string]interface{})
	transactionOrder := make([]int64, 0) // Сохраняем порядок транзакций

	for rows.Next() {
		var txID, splitID, splitAccountID, valueNum, valueDenom int64
		var description, comment, tags, accountName, accountType string
		var postDate time.Time

		rows.Scan(&txID, &description, &comment, &postDate, &tags, &splitID, &splitAccountID,
			&valueNum, &valueDenom, &accountName, &accountType)

		if _, exists := transactionsMap[txID]; !exists {
			transactionsMap[txID] = map[string]interface{}{
				"id":            txID,
				"description":   description,
				"comment":       comment,
				"post_date":     postDate.Format("02.01.2006"),
				"post_date_raw": postDate,
				"tags":          strings.Split(tags, ","),
			}
			transactionOrder = append(transactionOrder, txID)
		}

		if splitAccountID == accountID {
			value := float64(valueNum) / float64(valueDenom)
			if accountType == models.AccountTypeIncome {
				value = -value
			}
			// Разделяем на приход (положительное) и расход (отрицательное)
			if value > 0 {
				previous, _ := transactionsMap[txID]["plus_balance_changing"].(float64)
				transactionsMap[txID]["plus_balance_changing"] = previous + value
			} else {
				previous, _ := transactionsMap[txID]["balance_changing"].(float64)
				transactionsMap[txID]["balance_changing"] = previous - value // Показываем расход как положительное число
			}
			previous, _ := transactionsMap[txID]["value_change"].(float64)
			transactionsMap[txID]["value_change"] = previous + value // Знак для экранного накопительного баланса; проводки не меняются
		} else {
			transactionsMap[txID]["account_name"] = accountName
			transactionsMap[txID]["account_id"] = splitAccountID
		}
	}

	// Рассчитываем накопительный баланс (в хронологическом порядке)
	var runningBalance float64 = 0
	for _, txID := range transactionOrder {
		if valueChange, ok := transactionsMap[txID]["value_change"].(float64); ok {
			runningBalance += valueChange
		}
		transactionsMap[txID]["account_balance"] = runningBalance
	}

	// Формируем результат в нужном порядке
	transactions := make([]map[string]interface{}, 0, len(transactionOrder))
	if sortOrder == "desc" {
		// Обратный порядок (от новых к старым)
		for i := len(transactionOrder) - 1; i >= 0; i-- {
			transactions = append(transactions, transactionsMap[transactionOrder[i]])
		}
	} else {
		// Прямой порядок (от старых к новым)
		for _, txID := range transactionOrder {
			transactions = append(transactions, transactionsMap[txID])
		}
	}

	return transactions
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

	// Парсим форму
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	// Получаем данные из формы
	idStr := r.FormValue("id")
	name := r.FormValue("account_name")
	description := r.FormValue("account_description")
	accountType := r.FormValue("account_type")
	commodityIDStr := r.FormValue("commodity_id")
	parentIDStr := r.FormValue("account_parent")
	hidden := 0
	if r.FormValue("hidden") == "1" {
		hidden = 1
	}
	placeholder := 0
	if r.FormValue("placeholder") == "1" {
		placeholder = 1
	}

	if name == "" || accountType == "" || commodityIDStr == "" {
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}

	if strings.EqualFold(strings.TrimSpace(accountType), models.AccountTypeRoot) {
		writeFinanceError(w, validationError("Нельзя назначить системный тип ROOT"))
		return
	}

	commodityID, err := strconv.ParseInt(commodityIDStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid commodity ID", http.StatusBadRequest)
		return
	}

	var parentID sql.NullInt64
	if parentIDStr != "" {
		pid, err := strconv.ParseInt(parentIDStr, 10, 64)
		if err != nil || pid <= 0 {
			writeFinanceError(w, validationError("Некорректный родительский счёт"))
			return
		}
		parentID = sql.NullInt64{Int64: pid, Valid: true}
	}

	w.Header().Set("Content-Type", "application/json")

	tx, err := h.beginFinanceWrite(userID)
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	defer tx.Rollback()

	// Проверяем родителя: принадлежность пользователю и отсутствие циклов
	if parentID.Valid {
		var selfID int64
		if idStr != "" {
			selfID, _ = strconv.ParseInt(idStr, 10, 64)
		}
		if err := validateParentAccount(tx, userID, selfID, parentID.Int64); err != nil {
			writeFinanceError(w, validationError(err.Error()))
			return
		}
	}

	if idStr == "" {
		// Создание нового счета
		result, err := tx.Exec(`
			INSERT INTO accounts (user_id, name, account_type, commodity_id, commodity_scu,
			                      non_std_scu, parent_id, description, hidden, placeholder)
			VALUES (?, ?, ?, ?, 100, 0, ?, ?, ?, ?)
		`, userID, name, accountType, commodityID, parentID, description, hidden, placeholder)

		if err != nil {
			fmt.Printf("ERROR creating account: %v\n", err)
			writeFinanceError(w, err)
			return
		}

		accountID, _ := result.LastInsertId()
		if err := tx.Commit(); err != nil {
			writeFinanceError(w, err)
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"result": "ok",
			"id":     accountID,
		})
	} else {
		// Обновление существующего счета
		accountID, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			http.Error(w, "Invalid account ID", http.StatusBadRequest)
			return
		}

		var oldCurrency int64
		var oldPlaceholder int
		var oldType string
		if err := tx.QueryRow(`SELECT commodity_id, placeholder, account_type FROM accounts WHERE id = ? AND user_id = ?`, accountID, userID).Scan(&oldCurrency, &oldPlaceholder, &oldType); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeFinanceError(w, validationError("Счёт не найден"))
			} else {
				writeFinanceError(w, err)
			}
			return
		}
		if oldType == models.AccountTypeRoot {
			writeFinanceError(w, validationError("Системный ROOT нельзя изменять"))
			return
		}
		if oldCurrency != commodityID {
			var used int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM splits WHERE account_id = ?`, accountID).Scan(&used); err != nil {
				writeFinanceError(w, err)
				return
			}
			if used != 0 {
				writeFinanceError(w, validationError("Нельзя менять валюту счёта с операциями. Создайте отдельный счёт в нужной валюте."))
				return
			}
		}
		// Защита от противоречивых состояний placeholder
		if placeholder == 1 {
			var splits int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM splits WHERE account_id = ? AND user_id = ?`,
				accountID, userID).Scan(&splits); err != nil {
				writeFinanceError(w, err)
				return
			}
			if splits > 0 {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "Нельзя сделать счёт контейнерным: к нему уже привязаны транзакции",
				})
				return
			}
		} else if oldPlaceholder == 1 {
			var kids int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM accounts WHERE parent_id = ? AND user_id = ?`,
				accountID, userID).Scan(&kids); err != nil {
				writeFinanceError(w, err)
				return
			}
			if kids > 0 {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "Нельзя убрать признак контейнера: у счёта есть дочерние счета",
				})
				return
			}
		}

		_, err = tx.Exec(`
			UPDATE accounts
			SET name = ?, account_type = ?, commodity_id = ?, parent_id = ?, description = ?,
			    hidden = ?, placeholder = ?
			WHERE id = ? AND user_id = ?
		`, name, accountType, commodityID, parentID, description, hidden, placeholder, accountID, userID)

		if err != nil {
			fmt.Printf("ERROR updating account: %v\n", err)
			writeFinanceError(w, err)
			return
		}

		if err := tx.Commit(); err != nil {
			writeFinanceError(w, err)
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"result": "ok",
			"id":     accountID,
		})
	}
}

func (h *Handler) APIAccountDelete(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	accountID, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || accountID <= 0 {
		writeFinanceError(w, validationError("Некорректный ID счёта"))
		return
	}
	tx, err := h.beginFinanceWrite(userID)
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	defer tx.Rollback()
	var id int64
	if err := tx.QueryRow(`SELECT id FROM accounts WHERE id = ? AND user_id = ?`, accountID, userID).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeFinanceError(w, validationError("Счёт не найден"))
		} else {
			writeFinanceError(w, err)
		}
		return
	}
	var splits, kids int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM splits WHERE account_id = ?`, accountID).Scan(&splits); err != nil {
		writeFinanceError(w, err)
		return
	}
	if splits != 0 {
		writeFinanceError(w, validationError("Нельзя удалить счёт с операциями. Скройте его в настройках счёта."))
		return
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM accounts WHERE parent_id = ?`, accountID).Scan(&kids); err != nil {
		writeFinanceError(w, err)
		return
	}
	if kids != 0 {
		writeFinanceError(w, validationError("Сначала удалите или перенесите дочерние счета"))
		return
	}
	if _, err := tx.Exec(`DELETE FROM accounts WHERE id = ? AND user_id = ?`, accountID, userID); err != nil {
		writeFinanceError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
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

// txSaveInput — данные для создания/обновления транзакции
type txSaveInput struct {
	RequestID             string
	ValueText, TargetText string // exact HTTP decimal input; older numeric clients remain supported
	Source                string
	TxID                  int64 // 0 — создать новую
	Description           string
	Comment               *string // nil preserves the current comment on update
	PostDate              time.Time
	PostTime              *string // nil preserves existing time
	Tags                  string
	Value                 float64  // сумма списания (в валюте счёта списания)
	ValueTarget           *float64 // сумма зачисления (в валюте счёта зачисления)
	DebitAccountID        int64    // счёт зачисления
	CreditAccountID       int64    // счёт списания
}

// validationError — ошибка входных данных (API отдаёт её с кодом 400)
type validationError string

func (e validationError) Error() string { return string(e) }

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

// deleteTransaction удаляет транзакцию пользователя вместе со сплитами.
// Используется API и MCP-инструментами.
func (h *Handler) deleteTransaction(userID, txID int64, sources ...string) error {
	tx, err := h.beginFinanceWrite(userID)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	before, err := snapshotTransaction(tx, userID, txID)
	if err != nil {
		return err
	}
	if before == nil {
		return validationError("Транзакция не найдена")
	}
	// Сначала удаляем все splits, связанные с транзакцией
	if _, err := tx.Exec("DELETE FROM splits WHERE tx_id = ? AND user_id = ?", txID, userID); err != nil {
		return err
	}

	// Затем удаляем саму транзакцию
	result, err := tx.Exec("DELETE FROM transactions WHERE id = ? AND user_id = ?", txID, userID)
	if err != nil {
		return err
	}
	if rowsAffected, _ := result.RowsAffected(); rowsAffected == 0 {
		return validationError("Транзакция не найдена")
	}

	source := "api"
	if len(sources) > 0 {
		source = sources[0]
	}
	if err := recordTransactionHistory(tx, userID, txID, "delete", source, before); err != nil {
		return err
	}
	return tx.Commit()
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

	transactions := h.getAccountTransactions(userID, accountID, sortOrder)

	data := map[string]interface{}{
		"Transactions": transactions,
		"Account":      map[string]interface{}{"ID": accountID},
	}

	h.renderTemplate(w, "finance_transactions_tbody.html", data)
}

// APIAccountFormGet - возвращает HTML-фрагмент формы для drawer-а редактирования/создания счёта
func (h *Handler) APIAccountFormGet(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)

	accountIDStr := r.URL.Query().Get("account_id")

	var account *models.Account

	if accountIDStr != "" && accountIDStr != "0" {
		accountID, err := strconv.ParseInt(accountIDStr, 10, 64)
		if err != nil || accountID <= 0 {
			h.NotFound(w, r)
			return
		}
		if err == nil {
			var acc models.Account
			var parentID sql.NullInt64
			var code, description sql.NullString
			err = h.db.QueryRow(`
				SELECT id, name, account_type, commodity_id, commodity_scu, non_std_scu,
				       parent_id, code, description, hidden, placeholder
				FROM accounts WHERE id = ? AND user_id = ?
			`, accountID, userID).Scan(&acc.ID, &acc.Name, &acc.AccountType,
				&acc.CommodityID, &acc.CommoditySCU, &acc.NonStdSCU,
				&parentID, &code, &description, &acc.Hidden, &acc.Placeholder)

			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					h.NotFound(w, r)
				} else {
					http.Error(w, "Не удалось загрузить счёт", http.StatusInternalServerError)
				}
				return
			}
			if err == nil {
				if parentID.Valid {
					acc.ParentID = &parentID.Int64
				}
				if code.Valid {
					acc.Code = code.String
				}
				if description.Valid {
					acc.Description = description.String
				}
				account = &acc
			}
		}
	}

	accounts, _ := h.getAccounts(userID)
	commodities, _ := h.getCommodities()

	data := map[string]interface{}{
		"Account":     account,
		"Accounts":    accountParentChoices(accounts, account),
		"Commodities": commodities,
	}

	h.renderTemplate(w, "finance_account_drawer_form.html", data)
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

// accountParentChoices excludes the edited account and its entire subtree.
func accountParentChoices(accounts []*models.Account, account *models.Account) []*models.Account {
	children := make(map[int64][]int64)
	for _, candidate := range accounts {
		if candidate.ParentID != nil {
			children[*candidate.ParentID] = append(children[*candidate.ParentID], candidate.ID)
		}
	}
	excluded := make(map[int64]bool)
	if account != nil {
		pending := []int64{account.ID}
		for len(pending) > 0 {
			id := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if excluded[id] {
				continue
			}
			excluded[id] = true
			pending = append(pending, children[id]...)
		}
	}
	result := make([]*models.Account, 0, len(accounts))
	for _, candidate := range accounts {
		if candidate.AccountType != models.AccountTypeRoot && !excluded[candidate.ID] {
			result = append(result, candidate)
		}
	}
	return result
}
