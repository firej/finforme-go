package handlers

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
)

// FinanceImportCSV - страница импорта транзакций из CSV (GET)
func (h *Handler) FinanceImportCSV(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	accounts, err := h.getAccountsWithBalance(userID)
	if err != nil {
		http.Error(w, "Не удалось загрузить счета", 500)
		return
	}

	data := h.pageData(userID, "import_csv")
	data["Title"] = "Импорт транзакций из CSV"
	data["Accounts"] = accounts
	h.renderTemplate(w, "finance_import_csv.html", data)
}

// csvImportRow - одна строка для превью/сохранения
type csvImportRow struct {
	AmountExact string  `json:"amount_exact,omitempty"`
	Currency    string  `json:"currency,omitempty"`
	Date        string  `json:"date"`   // YYYY-MM-DD
	Amount      float64 `json:"amount"` // знаковая сумма со стороны source_account
	Description string  `json:"description"`
	Account     string  `json:"account,omitempty"`
	OtherID     int64   `json:"other_account_id,omitempty"`
}

// csvImportPreviewReq - запрос для превью
type csvImportPreviewReq struct {
	SourceAccountID int64          `json:"source_account_id"`
	Rows            []csvImportRow `json:"rows"`
}

// csvImportPreviewItem - результат превью одной строки
type csvImportPreviewItem struct {
	AmountExact       string  `json:"amount_exact,omitempty"`
	Currency          string  `json:"currency,omitempty"`
	Index             int     `json:"index"`
	Date              string  `json:"date"`
	Amount            float64 `json:"amount"`
	Description       string  `json:"description"`
	OtherAccountID    int64   `json:"other_account_id"`
	AccountIssue      string  `json:"account_issue,omitempty"`
	OtherAccountName  string  `json:"other_account_name"`
	UseImbalance      bool    `json:"use_imbalance,omitempty"`
	PossibleDuplicate bool    `json:"possible_duplicate,omitempty"`
	IsDuplicate       bool    `json:"is_duplicate"`
	ExistingTxID      int64   `json:"existing_tx_id,omitempty"`
	Error             string  `json:"error,omitempty"`
}

// APIImportCSVPreview - получает строки от клиента, возвращает превью с матчингом
func (h *Handler) APIImportCSVPreview(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	w.Header().Set("Content-Type", "application/json")

	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	var req csvImportPreviewReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "Некорректный JSON: " + err.Error()})
		return
	}

	if len(req.Rows) > 10000 {
		writeFinanceError(w, validationError("Не более 10000 строк за один импорт"))
		return
	}
	book, err := loadCSVAccounts(h.db, userID, req.SourceAccountID)
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	srcAcc := book.source
	history, err := h.csvHistory(r.Context(), userID, srcAcc.ID, req.Rows)
	if err != nil {
		writeFinanceError(w, err)
		return
	}

	accountIDs, paths := book.accountIndex()
	items := make([]csvImportPreviewItem, 0, len(req.Rows))
	for i, row := range req.Rows {
		item := csvImportPreviewItem{
			Index:       i,
			AmountExact: row.AmountExact,
			Date:        row.Date,
			Amount:      row.Amount,
			Description: strings.TrimSpace(row.Description),
			Currency:    row.Currency,
		}

		// Валидируем дату
		if _, err := time.Parse("2006-01-02", row.Date); err != nil {
			item.Error = "Неверный формат даты"
			items = append(items, item)
			continue
		}

		valueNum, err := csvAmountUnits(row.Amount, srcAcc.Fraction, row.AmountExact)
		if err != nil {
			item.Error = err.Error()
			items = append(items, item)
			continue
		}
		if err := validateCSVCurrency(row.Currency, srcAcc.Currency); err != nil {
			item.Error = err.Error()
			items = append(items, item)
			continue
		}
		item.AmountExact = amount.Decimal(valueNum, srcAcc.Fraction)
		item.Amount = float64(valueNum) / float64(srcAcc.Fraction)
		otherID := row.OtherID
		if name := strings.TrimSpace(row.Account); otherID == 0 && name != "" {
			id, found := accountIDs[csvAccountKey(name)]
			if !found {
				item.AccountIssue = fmt.Sprintf("Счёт «%s» не найден в валюте выписки", name)
			} else if id == 0 {
				item.AccountIssue = fmt.Sprintf("Несколько счетов «%s»", name)
			}
			if item.AccountIssue != "" {
				// A movement can still be a possible duplicate. Do not consume an exact match.
				history.match(&item, valueNum, srcAcc.Fraction)
				items = append(items, item)
				continue
			}
			otherID = id
		}
		if otherID == 0 {
			otherID = history.suggestions[item.Description]
			other, ok := book.accounts[otherID]
			if !ok || other.CommodityID != srcAcc.CommodityID || other.Placeholder != 0 || other.ID == srcAcc.ID {
				otherID = book.imbalance.ID
			}
		}
		item.OtherAccountID = otherID
		if otherID == 0 {
			item.UseImbalance = true
			item.OtherAccountName = book.imbalance.Name
		} else if other, ok := book.accounts[otherID]; !ok {
			item.Error = "Второй счёт не найден"
		} else {
			item.OtherAccountName = other.Name
			if other.CommodityID != srcAcc.CommodityID {
				item.Error = "В CSV второй счёт должен быть в валюте исходного счёта"
			}
			if other.Placeholder != 0 || otherID == srcAcc.ID {
				item.Error = "Выберите другой конечный счёт"
			}
		}
		if item.Error == "" {
			history.match(&item, valueNum, srcAcc.Fraction)
		}

		items = append(items, item)
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"items":                items,
		"account_paths":        paths,
		"imbalance_account_id": book.imbalance.ID,
		"imbalance_account_nm": book.imbalance.Name,
		"source_account_id":    req.SourceAccountID,
		"source_account_name":  srcAcc.Name,
		"source_commodity_id":  srcAcc.CommodityID,
		"source_currency":      srcAcc.Currency,
	})
}

// csvImportSaveReq - запрос сохранения
type csvImportSaveReq struct {
	RequestID       string              `json:"request_id,omitempty"`
	SourceAccountID int64               `json:"source_account_id"`
	Items           []csvImportSaveItem `json:"items"`
}

type csvImportSaveItem struct {
	AmountExact    string  `json:"amount_exact,omitempty"`
	Currency       string  `json:"currency,omitempty"`
	Date           string  `json:"date"`
	Amount         float64 `json:"amount"`
	Description    string  `json:"description"`
	OtherAccountID int64   `json:"other_account_id"`
	UseImbalance   bool    `json:"use_imbalance,omitempty"`
}

// APIImportCSVSave - сохраняет импортированные транзакции
func (h *Handler) APIImportCSVSave(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	w.Header().Set("Content-Type", "application/json")

	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	var req csvImportSaveReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "Некорректный JSON: " + err.Error()})
		return
	}

	tx, err := h.beginFinanceWrite(userID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	defer tx.Rollback()

	// Serialize request identity and ledger writes under the same user lock.
	if len(req.Items) > 10000 || len(req.RequestID) > 128 {
		writeFinanceError(w, validationError("Слишком большой импорт"))
		return
	}
	identity := req
	identity.RequestID = ""
	payload, _ := json.Marshal(identity)
	digest := sha256.Sum256(payload)
	payloadHash := hex.EncodeToString(digest[:])
	key := payloadHash
	if req.RequestID != "" {
		sum := sha256.Sum256([]byte(req.RequestID))
		key = hex.EncodeToString(sum[:])
	}
	var existingHash string
	var existingCount int
	err = tx.QueryRow(`SELECT payload_hash,saved_count FROM csv_import_batches WHERE user_id=? AND request_key=?`, userID, key).Scan(&existingHash, &existingCount)
	if err == nil {
		if existingHash != payloadHash {
			writeFinanceError(w, validationError("Этот ключ импорта уже использован для других данных"))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"result": "ok", "saved": existingCount, "already_imported": true})
		return
	}
	if err != sql.ErrNoRows {
		writeFinanceError(w, err)
		return
	}
	if len(req.Items) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "Нет строк для импорта"})
		return
	}

	// Recheck ownership, currency and the fallback account under the user lock.
	book, err := loadCSVAccounts(tx, userID, req.SourceAccountID)
	if err != nil {
		writeFinanceError(w, err)
		return
	}
	srcAcc := book.source
	saved := 0
	for i, it := range req.Items {
		postDate, err := time.Parse("2006-01-02", it.Date)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Строка %d: неверная дата", i+1)})
			return
		}
		if it.UseImbalance {
			if it.OtherAccountID != 0 {
				writeFinanceError(w, validationError(fmt.Sprintf("Строка %d: выберите только один второй счёт", i+1)))
				return
			}
			if book.imbalance.ID == 0 {
				if err := book.createImbalance(tx, userID); err != nil {
					writeFinanceError(w, err)
					return
				}
			}
			it.OtherAccountID = book.imbalance.ID
		}
		otherAcc, ok := book.accounts[it.OtherAccountID]
		if !ok || it.OtherAccountID == req.SourceAccountID {
			writeFinanceError(w, validationError(fmt.Sprintf("Строка %d: выберите другой счёт", i+1)))
			return
		}
		if otherAcc.Placeholder == 1 {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Строка %d: счёт-контрагент контейнерный", i+1)})
			return
		}

		if otherAcc.CommodityID != srcAcc.CommodityID {
			writeFinanceError(w, validationError(fmt.Sprintf("Строка %d: второй счёт должен быть в валюте исходного счёта", i+1)))
			return
		}
		if err := validateCSVCurrency(it.Currency, srcAcc.Currency); err != nil {
			writeFinanceError(w, validationError(fmt.Sprintf("Строка %d: %s", i+1, err)))
			return
		}
		valueNum, err := csvAmountUnits(it.Amount, srcAcc.Fraction, it.AmountExact)
		if err != nil {
			writeFinanceError(w, validationError(fmt.Sprintf("Строка %d: %s", i+1, err)))
			return
		}

		res, err := tx.Exec(`
			INSERT INTO transactions (user_id, post_date, enter_date, description, tags)
			VALUES (?, ?, ?, ?, '')
		`, userID, postDate, time.Now(), it.Description)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		txID, err := res.LastInsertId()
		if err != nil {
			writeFinanceError(w, err)
			return
		}

		// Сплит на исходный счёт (со знаком как в CSV)
		_, err = tx.Exec(`
			INSERT INTO splits (user_id, tx_id, account_id, value_num, value_denom)
			VALUES (?, ?, ?, ?, ?)
		`, userID, txID, req.SourceAccountID, valueNum, srcAcc.Fraction)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Парный сплит
		_, err = tx.Exec(`
			INSERT INTO splits (user_id, tx_id, account_id, value_num, value_denom)
			VALUES (?, ?, ?, ?, ?)
		`, userID, txID, it.OtherAccountID, -valueNum, srcAcc.Fraction)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		if err := ledger.RecordHistory(tx, userID, txID, "create", "import", nil); err != nil {
			writeFinanceError(w, err)
			return
		}
		saved++
	}

	if _, err := tx.Exec(`INSERT INTO csv_import_batches(user_id,request_key,payload_hash,saved_count,created_at) VALUES(?,?,?,?,?)`, userID, key, payloadHash, saved, time.Now().UTC()); err != nil {
		writeFinanceError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"result": "ok",
		"saved":  saved,
	})
}

type csvAccount struct {
	ID, CommodityID, Fraction, ParentID int64
	Placeholder                         int
	Name, Currency                      string
}

type csvAccounts struct {
	source, imbalance csvAccount
	accounts          map[int64]csvAccount
}

func csvAccountKey(name string) string {
	parts := strings.Split(strings.ToLower(name), ":")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ":")
}

// Index eligible names and paths once per preview. Zero marks an ambiguous key.
func (book csvAccounts) accountIndex() (map[string]int64, map[int64]string) {
	ids := make(map[string]int64)
	paths := make(map[int64]string)
	for id, a := range book.accounts {
		if id == book.source.ID || a.Placeholder != 0 || a.CommodityID != book.source.CommodityID {
			continue
		}
		parts := []string{a.Name}
		for parent, ok := book.accounts[a.ParentID]; ok; parent, ok = book.accounts[parent.ParentID] {
			if len(parts) >= len(book.accounts) {
				// Malformed hierarchy with a parent cycle.
				parts = nil
				break
			}
			parts = append(parts, parent.Name)
		}
		if parts == nil {
			continue
		}
		slices.Reverse(parts)
		paths[id] = strings.Join(parts, ":")
		for _, name := range []string{a.Name, paths[id]} {
			key := csvAccountKey(name)
			if prev, exists := ids[key]; exists && prev != id {
				ids[key] = 0
			} else {
				ids[key] = id
			}
		}
	}
	return ids, paths
}

// An ID of zero denotes the prospective fallback in the preview only.
// Saving requires an explicit use_imbalance flag so missing IDs still fail.
func loadCSVAccounts(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, userID, sourceID int64) (csvAccounts, error) {
	book := csvAccounts{accounts: make(map[int64]csvAccount)}
	rows, err := q.Query(`SELECT a.id,a.name,a.commodity_id,a.placeholder,c.mnemonic,c.fraction,a.account_type,COALESCE(a.parent_id,0)
		FROM accounts a JOIN commodities c ON c.id=a.commodity_id
		WHERE a.user_id=? AND a.account_type<>'ROOT' ORDER BY a.id`, userID)
	if err != nil {
		return book, err
	}
	defer rows.Close()
	var imbalances []csvAccount
	for rows.Next() {
		var a csvAccount
		var kind string
		if err := rows.Scan(&a.ID, &a.Name, &a.CommodityID, &a.Placeholder, &a.Currency, &a.Fraction, &kind, &a.ParentID); err != nil {
			return book, err
		}
		book.accounts[a.ID] = a
		if a.ID == sourceID {
			book.source = a
		}
		if kind == models.AccountTypeEquity && a.ID != sourceID && a.Placeholder == 0 &&
			(a.Name == "Дисбаланс" || strings.HasPrefix(a.Name, "Дисбаланс-") || a.Name == "Imbalance" || strings.HasPrefix(a.Name, "Imbalance-")) {
			imbalances = append(imbalances, a)
		}
	}
	if err := rows.Err(); err != nil {
		return book, err
	}
	if book.source.ID == 0 {
		return book, validationError("Исходный счёт не найден")
	}
	if book.source.Placeholder != 0 {
		return book, validationError("Исходный счёт — контейнерный, выберите конечный счёт")
	}
	book.imbalance = csvAccount{Name: "Дисбаланс-" + book.source.Currency, CommodityID: book.source.CommodityID, Currency: book.source.Currency, Fraction: book.source.Fraction}
	for _, a := range imbalances {
		if a.CommodityID == book.source.CommodityID {
			book.imbalance = a
			break
		}
	}
	return book, nil
}

func (book *csvAccounts) createImbalance(tx *sql.Tx, userID int64) error {
	a := &book.imbalance
	res, err := tx.Exec(`INSERT INTO accounts(user_id,name,account_type,commodity_id,commodity_scu,non_std_scu,description,hidden,placeholder)
		VALUES(?,?,'EQUITY',?,?,0,'Счёт для несбалансированных импортированных транзакций',0,0)`, userID, a.Name, a.CommodityID, a.Fraction)
	if err != nil {
		return err
	}
	a.ID, err = res.LastInsertId()
	if err != nil {
		return err
	}
	book.accounts[a.ID] = *a
	return nil
}

func csvAmountCents(amount float64) (int64, error) {
	cents, err := transactionCents(math.Abs(amount))
	if err != nil {
		return 0, err
	}
	if amount < 0 {
		cents = -cents
	}
	return cents, nil
}

func validateCSVCurrency(currency, source string) error {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency != "" && currency != strings.ToUpper(source) {
		return validationError("Валюта строки CSV не совпадает с валютой исходного счёта")
	}
	return nil
}

// getAccountByID - возвращает счёт пользователя по ID
func (h *Handler) getAccountByID(userID, accountID int64) (*models.Account, error) {
	return getAccountByIDFrom(h.db, userID, accountID)
}

func getAccountByIDFrom(q interface {
	QueryRow(string, ...interface{}) *sql.Row
}, userID, accountID int64) (*models.Account, error) {
	var acc models.Account
	var parentID sql.NullInt64
	var code, description sql.NullString
	err := q.QueryRow(`
		SELECT id, name, account_type, commodity_id, commodity_scu, non_std_scu,
		       parent_id, code, description, hidden, placeholder
		FROM accounts WHERE id = ? AND user_id = ?
	`, accountID, userID).Scan(&acc.ID, &acc.Name, &acc.AccountType,
		&acc.CommodityID, &acc.CommoditySCU, &acc.NonStdSCU,
		&parentID, &code, &description, &acc.Hidden, &acc.Placeholder)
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
	return &acc, nil
}

func csvAmountUnits(value float64, fraction int64, exact ...string) (int64, error) {
	n, err := amount.Float(value, fraction)
	if len(exact) > 0 && exact[0] != "" {
		n, err = amount.Parse(exact[0], fraction)
	}
	if err != nil {
		return 0, validationError(err.Error())
	}
	if n == 0 {
		return 0, validationError("Сумма должна отличаться от нуля")
	}
	return n, nil
}
