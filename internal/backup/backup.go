package backup

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
)

// Формат резервной копии: полный слепок данных пользователя (счета + транзакции
// со сплитами) в JSON. ID в файле — исходные ID пользователя, при восстановлении
// они переназначаются, а ссылки (parent_id, account_id) переписываются по карте.
const (
	Format        = "finforme-backup"
	FormatVersion = 4
)

type ImportID struct {
	Kind     string `json:"kind"`
	SourceID string `json:"source_id"`
}

type Data struct {
	History          []ledger.HistoryEntry `json:"transaction_history,omitempty"`
	Checked          []int64               `json:"checked_transactions,omitempty"`
	Reconciliations  []Reconciliation      `json:"reconciliations,omitempty"`
	Commodities      []Commodity           `json:"commodities,omitempty"`
	GnuCashImportIDs []ImportID            `json:"gnucash_import_ids,omitempty"`
	Format           string                `json:"format"`
	Version          int                   `json:"version"`
	ExportedAt       string                `json:"exported_at"`
	Accounts         []Account             `json:"accounts"`
	Transactions     []Transaction         `json:"transactions"`
}

type Account struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	AccountType  string `json:"account_type"`
	Currency     string `json:"currency"`
	CommoditySCU int    `json:"commodity_scu"`
	NonStdSCU    int    `json:"non_std_scu"`
	ParentID     *int64 `json:"parent_id"`
	Code         string `json:"code"`
	Description  string `json:"description"`
	Hidden       int    `json:"hidden"`
	Placeholder  int    `json:"placeholder"`
}

type Transaction struct {
	ID          int64   `json:"id"`
	Num         string  `json:"num"`
	PostDate    string  `json:"post_date"`
	EnterDate   string  `json:"enter_date"`
	Description string  `json:"description"`
	Comment     string  `json:"comment"`
	Tags        string  `json:"tags"`
	Splits      []Split `json:"splits"`
}

type Split struct {
	AccountID  int64 `json:"account_id"`
	ValueNum   int64 `json:"value_num"`
	ValueDenom int64 `json:"value_denom"`
}

// RestoreResult — сводка по восстановленным данным
type RestoreResult struct {
	Accounts     int `json:"accounts"`
	Transactions int `json:"transactions"`
	Splits       int `json:"splits"`
}

// exportBackup собирает все счета и транзакции пользователя в структуру резервной копии.
func Export(db *sql.DB, userID int64) (*Data, error) {
	// Share the finance lock so every part belongs to the same snapshot.
	tx, err := ledger.NewStore(db).BeginLocked(userID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	data := &Data{
		Format:       Format,
		Version:      FormatVersion,
		ExportedAt:   time.Now().Format(time.RFC3339),
		Accounts:     []Account{},
		Transactions: []Transaction{},
	}

	accountRows, err := tx.Query(`
		SELECT a.id, a.name, a.account_type, COALESCE(c.mnemonic, ''), a.commodity_scu,
		       a.non_std_scu, a.parent_id, a.code, a.description, a.hidden, a.placeholder
		FROM accounts a
		LEFT JOIN commodities c ON c.id = a.commodity_id
		WHERE a.user_id = ?
		ORDER BY a.id
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query accounts: %w", err)
	}
	defer accountRows.Close()

	exportedAccounts := map[int64]bool{}
	for accountRows.Next() {
		var acc Account
		var parentID sql.NullInt64
		var code, description sql.NullString

		if err := accountRows.Scan(&acc.ID, &acc.Name, &acc.AccountType, &acc.Currency,
			&acc.CommoditySCU, &acc.NonStdSCU, &parentID, &code, &description,
			&acc.Hidden, &acc.Placeholder); err != nil {
			return nil, fmt.Errorf("failed to scan account: %w", err)
		}

		if parentID.Valid {
			pid := parentID.Int64
			acc.ParentID = &pid
		}
		acc.Code = code.String
		acc.Description = description.String

		exportedAccounts[acc.ID] = true
		data.Accounts = append(data.Accounts, acc)
	}
	if err := accountRows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read accounts: %w", err)
	}

	txRows, err := tx.Query(`
		SELECT id, num, post_date, enter_date, description, tags, COALESCE(comment,'')
		FROM transactions
		WHERE user_id = ?
		ORDER BY post_date, id
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query transactions: %w", err)
	}
	defer txRows.Close()

	txIndex := make(map[int64]int)
	for txRows.Next() {
		var t Transaction
		var num, description, tags sql.NullString
		var postDate, enterDate time.Time

		if err := txRows.Scan(&t.ID, &num, &postDate, &enterDate, &description, &tags, &t.Comment); err != nil {
			return nil, fmt.Errorf("failed to scan transaction: %w", err)
		}

		t.Num = num.String
		t.Description = description.String
		t.Tags = tags.String
		t.PostDate = postDate.Format(time.RFC3339)
		t.EnterDate = enterDate.Format(time.RFC3339)
		t.Splits = []Split{}

		txIndex[t.ID] = len(data.Transactions)
		data.Transactions = append(data.Transactions, t)
	}
	if err := txRows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read transactions: %w", err)
	}

	checks, err := loadReconciliations(tx, userID, data)
	if err != nil {
		return nil, err
	}
	// Global ID order preserves each transaction's split order and each
	// account's original reconciliation fingerprint, including backdated edits.
	splitRows, err := tx.Query(`
		SELECT id, tx_id, account_id, value_num, value_denom
		FROM splits
		WHERE user_id = ?
		ORDER BY id
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query splits: %w", err)
	}
	defer splitRows.Close()

	var splitID, txID int64
	for splitRows.Next() {
		var s Split
		if err := splitRows.Scan(&splitID, &txID, &s.AccountID, &s.ValueNum, &s.ValueDenom); err != nil {
			return nil, fmt.Errorf("failed to scan split: %w", err)
		}
		if !exportedAccounts[s.AccountID] {
			return nil, fmt.Errorf("split references an account outside the backup")
		}
		idx, ok := txIndex[txID]
		if !ok {
			return nil, fmt.Errorf("orphan split in backup")
		}
		if series := checks.accounts[s.AccountID]; series != nil {
			posted, err := time.Parse(time.RFC3339, data.Transactions[idx].PostDate)
			if err != nil {
				return nil, err
			}
			if _, err := series.Add(splitID, txID, posted, s.ValueNum, s.ValueDenom); err != nil {
				return nil, err
			}
		}
		data.Transactions[idx].Splits = append(data.Transactions[idx].Splits, s)
	}
	if err := splitRows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read splits: %w", err)
	}

	if err := checks.markStale(data.Reconciliations); err != nil {
		return nil, err
	}
	data.Commodities, err = exportBackupCommodities(tx, userID)
	if err != nil {
		return nil, err
	}
	importRows, err := tx.Query(`SELECT entity_kind,source_id FROM gnucash_import_ids WHERE user_id=? ORDER BY entity_kind,source_id`, userID)
	if err != nil {
		return nil, err
	}
	for importRows.Next() {
		var item ImportID
		if err := importRows.Scan(&item.Kind, &item.SourceID); err != nil {
			importRows.Close()
			return nil, err
		}
		data.GnuCashImportIDs = append(data.GnuCashImportIDs, item)
	}
	err = importRows.Err()
	importRows.Close()
	if err != nil {
		return nil, err
	}
	if err := exportLedgerBackup(tx, userID, data); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return data, nil
}

func NormalizeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "empty", "replace", "merge":
		// Old clients can still upload to an empty book only.
		return "empty"
	default:
		return ""
	}
}

// validAccountTypes — типы счетов, допустимые в резервной копии
var validAccountTypes = map[string]bool{
	models.AccountTypeRoot:      true,
	models.AccountTypeAsset:     true,
	models.AccountTypeCash:      true,
	models.AccountTypeBank:      true,
	models.AccountTypeLiability: true,
	models.AccountTypeIncome:    true,
	models.AccountTypeExpense:   true,
	models.AccountTypeEquity:    true,
}

// restoreBackup записывает данные из резервной копии в БД одной транзакцией.
func Restore(db *sql.DB, userID int64, data *Data, mode string) (*RestoreResult, error) {
	mode = NormalizeMode(mode)
	if mode == "" {
		return nil, ledger.ValidationError("Неизвестный режим восстановления")
	}
	if data == nil {
		return nil, ledger.ValidationError("Пустая резервная копия")
	}
	if data.Format != "" && data.Format != Format {
		return nil, ledger.ValidationError("Это не резервная копия Finforme")
	}
	if data.Version > FormatVersion {
		return nil, ledger.ValidationError(fmt.Sprintf(
			"Версия резервной копии (%d) новее поддерживаемой (%d)", data.Version, FormatVersion))
	}
	if len(data.Accounts) == 0 && len(data.Transactions) == 0 {
		return nil, ledger.ValidationError("В файле нет данных для восстановления")
	}

	for _, item := range data.GnuCashImportIDs {
		if (item.Kind != "account" && item.Kind != "transaction") || len(item.SourceID) == 0 || len(item.SourceID) > 255 {
			return nil, ledger.ValidationError("Некорректная история импорта GnuCash")
		}
	}
	// Предварительная проверка: типы счетов и ссылки внутри файла
	hasRoot := false
	fileAccounts := make(map[int64]*Account, len(data.Accounts))
	for i := range data.Accounts {
		acc := &data.Accounts[i]
		if acc.ID <= 0 {
			return nil, ledger.ValidationError("У счёта в файле отсутствует id")
		}
		if fileAccounts[acc.ID] != nil {
			return nil, ledger.ValidationError(fmt.Sprintf("Дублирующийся id счёта в файле: %d", acc.ID))
		}
		if strings.TrimSpace(acc.Name) == "" {
			return nil, ledger.ValidationError(fmt.Sprintf("У счёта %d пустое название", acc.ID))
		}
		if !validAccountTypes[acc.AccountType] {
			return nil, ledger.ValidationError(fmt.Sprintf("Неизвестный тип счёта «%s» у счёта «%s»", acc.AccountType, acc.Name))
		}
		if acc.AccountType == models.AccountTypeRoot {
			if hasRoot {
				return nil, ledger.ErrMultipleRoots
			}
			if acc.ParentID != nil {
				return nil, ledger.ValidationError("Системный счёт ROOT не может иметь родителя")
			}
			hasRoot = true
		}
		fileAccounts[acc.ID] = acc
	}
	for _, acc := range data.Accounts {
		if acc.ParentID != nil && fileAccounts[*acc.ParentID] == nil {
			return nil, ledger.ValidationError(fmt.Sprintf("Счёт «%s» ссылается на отсутствующий родительский счёт %d", acc.Name, *acc.ParentID))
		}
	}
	seenTransactions := map[int64]bool{}
	for _, t := range data.Transactions {
		if err := ledger.ValidateComment(&t.Comment); err != nil {
			return nil, err
		}
		if t.ID <= 0 || seenTransactions[t.ID] {
			return nil, ledger.ValidationError("Пустой или повторный id операции")
		}
		seenTransactions[t.ID] = true
		if _, err := ParseTime(t.PostDate); err != nil {
			return nil, ledger.ValidationError("Некорректная дата операции")
		}
		if t.EnterDate != "" {
			if _, err := ParseTime(t.EnterDate); err != nil {
				return nil, ledger.ValidationError("Некорректная дата создания операции")
			}
		}
		var balance ledger.Balance
		for _, s := range t.Splits {
			account := fileAccounts[s.AccountID]
			if account == nil {
				return nil, ledger.ValidationError(fmt.Sprintf(
					"Транзакция «%s» ссылается на отсутствующий счёт %d", t.Description, s.AccountID))
			}
			if account.Placeholder != 0 || account.AccountType == models.AccountTypeRoot {
				return nil, ledger.ValidationError(fmt.Sprintf("Операция %d ссылается на корневой или контейнерный счёт %d", t.ID, account.ID))
			}
			if err := balance.AddImported(account.Currency, s.ValueNum, s.ValueDenom); err != nil {
				return nil, ledger.ValidationError(fmt.Sprintf("Операция %d. %s", t.ID, err))
			}
		}
		if err := balance.Validate(); err != nil {
			return nil, ledger.ValidationError(fmt.Sprintf("Операция %d. %s", t.ID, err))
		}
	}

	metadata, err := validateBackupCommodities(data)
	if err != nil {
		return nil, err
	}
	tx, err := ledger.NewStore(db).BeginBookImport(userID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	commodityIDs, defaultCommodityID, err := restoreBackupCommodities(tx, data, metadata)
	if err != nil {
		return nil, err
	}
	// Счета вставляем послойно: сначала без родителя, затем те, чей родитель уже создан
	accountIDs := make(map[int64]int64, len(data.Accounts))
	pending := make([]Account, len(data.Accounts))
	copy(pending, data.Accounts)

	for len(pending) > 0 {
		remaining := pending[:0:0]
		for _, acc := range pending {
			var parentID sql.NullInt64
			if acc.ParentID != nil {
				newParentID, ok := accountIDs[*acc.ParentID]
				if !ok {
					remaining = append(remaining, acc)
					continue
				}
				parentID = sql.NullInt64{Int64: newParentID, Valid: true}
			}

			commodityID := defaultCommodityID
			if id := commodityIDs[strings.ToUpper(strings.TrimSpace(acc.Currency))]; id != 0 {
				commodityID = id
			}
			commoditySCU := acc.CommoditySCU
			if commoditySCU <= 0 {
				commoditySCU = models.DefaultDenom
			}

			res, err := tx.Exec(`
				INSERT INTO accounts (user_id, name, account_type, commodity_id, commodity_scu,
				                      non_std_scu, parent_id, code, description, hidden, placeholder)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, userID, acc.Name, acc.AccountType, commodityID, commoditySCU, acc.NonStdSCU,
				parentID, acc.Code, acc.Description, acc.Hidden, acc.Placeholder)
			if err != nil {
				return nil, fmt.Errorf("failed to insert account %q: %w", acc.Name, err)
			}
			newID, err := res.LastInsertId()
			if err != nil {
				return nil, err
			}
			accountIDs[acc.ID] = newID
		}

		if len(remaining) == len(pending) {
			return nil, ledger.ValidationError("В файле обнаружена циклическая иерархия счетов")
		}
		pending = remaining
	}

	result := &RestoreResult{Accounts: len(accountIDs)}
	transactionIDs := map[int64]int64{}

	for _, t := range data.Transactions {
		postDate, err := ParseTime(t.PostDate)
		if err != nil {
			return nil, ledger.ValidationError(fmt.Sprintf("Некорректная дата «%s» у транзакции «%s»", t.PostDate, t.Description))
		}
		enterDate, err := ParseTime(t.EnterDate)
		if err != nil {
			enterDate = postDate
		}

		res, err := tx.Exec(`
			INSERT INTO transactions (user_id, num, post_date, enter_date, description, tags, comment)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`, userID, t.Num, postDate, enterDate, t.Description, t.Tags, t.Comment)
		if err != nil {
			return nil, fmt.Errorf("failed to insert transaction %q: %w", t.Description, err)
		}
		newTxID, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		transactionIDs[t.ID] = newTxID
		result.Transactions++

		for _, s := range t.Splits {
			valueNum, valueDenom, err := NormalizeSplitValue(s.ValueNum, s.ValueDenom)
			if err != nil {
				return nil, ledger.ValidationError(err.Error())
			}
			if _, err := tx.Exec(`
				INSERT INTO splits (user_id, tx_id, account_id, value_num, value_denom)
				VALUES (?, ?, ?, ?, ?)
			`, userID, newTxID, accountIDs[s.AccountID], valueNum, valueDenom); err != nil {
				return nil, fmt.Errorf("failed to insert split: %w", err)
			}
			result.Splits++
		}
		if len(data.History) == 0 {
			if err := ledger.RecordHistory(tx, userID, newTxID, "create", "import", nil); err != nil {
				return nil, err
			}
		}
	}
	commodityHistoryIDs := map[int64]int64{}
	for _, entry := range data.History {
		for _, snapshot := range []*ledger.Snapshot{entry.Before, entry.After} {
			if snapshot != nil {
				for _, p := range snapshot.Splits {
					commodityHistoryIDs[p.CommodityID] = commodityIDs[strings.ToUpper(p.Currency)]
				}
			}
		}
	}
	if err := restoreLedgerBackup(tx, userID, data, accountIDs, transactionIDs, commodityHistoryIDs); err != nil {
		return nil, err
	}

	// Only the imported book's identity history belongs to this user now.
	for _, item := range data.GnuCashImportIDs {
		if _, err := tx.Exec(`INSERT INTO gnucash_import_ids(user_id,entity_kind,source_id) VALUES(?,?,?)`, userID, item.Kind, item.SourceID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return result, nil
}

// NormalizeSplitValue preserves exact decimals up to eight places.
func NormalizeSplitValue(valueNum, valueDenom int64) (int64, int64, error) {
	return amount.Normalize(valueNum, valueDenom)
}

// ParseTime разбирает дату из резервной копии в одном из поддерживаемых форматов
func ParseTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, fmt.Errorf("empty date")
	}
	layouts := []string{
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, value); err == nil && t.Year() >= 1000 && t.Year() <= 9999 {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported date format: %s", value)
}
