package csvimport

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
)

// SaveRequest and SaveItem are also the persisted batch identity. Preserve
// JSON field order and omission rules when changing the public format.
type SaveRequest struct {
	RequestID       string     `json:"request_id,omitempty"`
	SourceAccountID int64      `json:"source_account_id"`
	Items           []SaveItem `json:"items"`
}

type SaveItem struct {
	AmountExact    string  `json:"amount_exact,omitempty"`
	Currency       string  `json:"currency,omitempty"`
	Date           string  `json:"date"`
	Amount         float64 `json:"amount"`
	Description    string  `json:"description"`
	OtherAccountID int64   `json:"other_account_id"`
	UseImbalance   bool    `json:"use_imbalance,omitempty"`
}

type SaveResult struct {
	Result          string `json:"result"`
	Saved           int    `json:"saved"`
	AlreadyImported bool   `json:"already_imported,omitempty"`
}

// Save commits the entire batch, including any new imbalance account and history.
func Save(db *sql.DB, userID int64, req SaveRequest) (*SaveResult, error) {
	tx, err := ledger.NewStore(db).BeginWrite(userID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Serialize request identity and ledger writes under the same user lock.
	if len(req.Items) > maxRows || len(req.RequestID) > 128 {
		return nil, ledger.ValidationError("Слишком большой импорт")
	}
	identity := req
	identity.RequestID = ""
	payload, err := json.Marshal(identity)
	if err != nil {
		return nil, err
	}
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
			return nil, ledger.ValidationError("Этот ключ импорта уже использован для других данных")
		}
		return &SaveResult{Result: "ok", Saved: existingCount, AlreadyImported: true}, nil
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	if len(req.Items) == 0 {
		return nil, ledger.ValidationError("Нет строк для импорта")
	}

	// Recheck ownership, currency and the fallback account under the user lock.
	book, err := loadAccounts(tx, userID, req.SourceAccountID)
	if err != nil {
		return nil, err
	}
	srcAcc := book.source
	// Get each real ID from the driver. Auto-increment values need not be
	// consecutive, even within a single import transaction.
	insert, err := tx.Prepare(`INSERT INTO transactions (user_id,post_date,enter_date,description,tags)
 VALUES (?,?,?,?,'')`)
	if err != nil {
		return nil, err
	}
	defer insert.Close()
	const batchSize = 90 // ten parameters per pair, below SQLite's legacy limit
	ids := make([]int64, 0, min(batchSize, len(req.Items)))
	postings := make([]any, 0, 10*cap(ids))
	for i, it := range req.Items {
		postDate, err := time.Parse("2006-01-02", it.Date)
		if err != nil {
			return nil, ledger.ValidationError(fmt.Sprintf("Строка %d: неверная дата", i+1))
		}
		if it.UseImbalance {
			if it.OtherAccountID != 0 {
				return nil, ledger.ValidationError(fmt.Sprintf("Строка %d: выберите только один второй счёт", i+1))
			}
			if book.imbalance.ID == 0 {
				if err := book.createImbalance(tx, userID); err != nil {
					return nil, err
				}
			}
			it.OtherAccountID = book.imbalance.ID
		}
		otherAcc, ok := book.accounts[it.OtherAccountID]
		if !ok || it.OtherAccountID == req.SourceAccountID {
			return nil, ledger.ValidationError(fmt.Sprintf("Строка %d: выберите другой счёт", i+1))
		}
		if otherAcc.Placeholder == 1 {
			return nil, ledger.ValidationError(fmt.Sprintf("Строка %d: счёт-контрагент контейнерный", i+1))
		}

		if otherAcc.CommodityID != srcAcc.CommodityID {
			return nil, ledger.ValidationError(fmt.Sprintf("Строка %d: второй счёт должен быть в валюте исходного счёта", i+1))
		}
		if err := validateCurrency(it.Currency, srcAcc.Currency); err != nil {
			return nil, ledger.ValidationError(fmt.Sprintf("Строка %d: %s", i+1, err))
		}
		valueNum, err := amountUnits(it.Amount, srcAcc.Fraction, it.AmountExact)
		if err != nil {
			return nil, ledger.ValidationError(fmt.Sprintf("Строка %d: %s", i+1, err))
		}

		res, err := insert.Exec(userID, postDate, time.Now(), it.Description)
		if err != nil {
			return nil, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
		postings = append(postings,
			userID, id, srcAcc.ID, valueNum, srcAcc.Fraction,
			userID, id, otherAcc.ID, -valueNum, srcAcc.Fraction)
		if len(ids) == batchSize || i+1 == len(req.Items) {
			values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?),", 2*len(ids)), ",")
			if _, err := tx.Exec(`INSERT INTO splits (user_id,tx_id,account_id,value_num,value_denom) VALUES `+values, postings...); err != nil {
				return nil, err
			}
			if err := ledger.RecordImportedCreations(tx, userID, ids); err != nil {
				return nil, err
			}
			ids, postings = ids[:0], postings[:0]
		}
	}
	saved := len(req.Items)
	if _, err := tx.Exec(`INSERT INTO csv_import_batches(user_id,request_key,payload_hash,saved_count,created_at) VALUES(?,?,?,?,?)`, userID, key, payloadHash, saved, time.Now().UTC()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &SaveResult{Result: "ok", Saved: saved}, nil
}
