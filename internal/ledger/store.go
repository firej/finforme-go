package ledger

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/evbogdanov/finforme/internal/amount"
)

// Store scopes transaction changes and balance reads to a database.
type Store struct {
	db    *sql.DB
	pages *pageCache
}

func NewStore(db *sql.DB) Store { return Store{db: db, pages: &pageCache{}} }

// SaveInput — данные для создания/обновления транзакции
type SaveInput struct {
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

// ValidationError — ошибка входных данных (API отдаёт её с кодом 400)
type ValidationError string

func (e ValidationError) Error() string { return string(e) }

// Serialize financial writes for one user before reading any validation state.
// Bump the journal revision under the same row lock. Readers in every
// process see the new revision and the changed postings in the same commit.
func (h Store) BeginWrite(userID int64) (*sql.Tx, error) {
	return h.lockUser(userID, `UPDATE users SET ledger_revision = ledger_revision + 1 WHERE id = ?`)
}

// BeginLocked shares the user lock for operations that cannot change the
// order, visibility or amounts of journal entries. Use BeginWrite for edits.
func (h Store) BeginLocked(userID int64) (*sql.Tx, error) {
	return h.lockUser(userID, `UPDATE users SET id = id WHERE id = ?`)
}

func (h Store) lockUser(userID int64, query string) (*sql.Tx, error) {
	tx, err := h.db.Begin()
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(query, userID); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func requireTransaction(tx *sql.Tx, userID, id int64) error {
	if id <= 0 {
		return ValidationError("Транзакция не найдена")
	}
	var found int64
	if err := tx.QueryRow(`SELECT id FROM transactions WHERE id = ? AND user_id = ?`, id, userID).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ValidationError("Транзакция не найдена")
		}
		return err
	}
	return nil
}

// Hash the stored values so equivalent HTTP and MCP amounts and times agree.
func transactionPayloadHash(in SaveInput, transfer Transfer) string {
	comment := ""
	if in.Comment != nil {
		comment = *in.Comment
	}
	payload, _ := json.Marshal([]string{
		in.PostDate.Format(time.DateTime), in.Description, comment, in.Tags,
		strconv.FormatInt(in.CreditAccountID, 10), amount.Decimal(-transfer.Credit.Num, transfer.Credit.Denom),
		strconv.FormatInt(in.DebitAccountID, 10), amount.Decimal(transfer.Debit.Num, transfer.Debit.Denom),
	})
	return fmt.Sprintf("%x", sha256.Sum256(payload))
}

func (h Store) Save(userID int64, in SaveInput) (int64, error) {
	if in.RequestID != "" && (in.TxID != 0 || strings.TrimSpace(in.RequestID) == "" || utf8.RuneCountInString(in.RequestID) > 128) {
		return 0, ValidationError("request_id допустим только при создании операции и должен содержать от 1 до 128 символов")
	}
	if err := ValidateComment(in.Comment); err != nil {
		return 0, err
	}
	if in.TxID < 0 || in.PostDate.IsZero() {
		return 0, ValidationError("Укажите корректные ID и дату транзакции")
	}
	tx, err := h.BeginWrite(userID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	from := Account{ID: in.CreditAccountID}
	to := Account{ID: in.DebitAccountID}
	for _, account := range []*Account{&to, &from} {
		var placeholder int
		err := tx.QueryRow(`SELECT a.commodity_id, a.placeholder, c.fraction FROM accounts a JOIN commodities c ON c.id=a.commodity_id WHERE a.id = ? AND a.user_id = ?`, account.ID, userID).Scan(&account.CommodityID, &placeholder, &account.Fraction)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ValidationError("Счёт не найден")
		}
		if err != nil {
			return 0, err
		}
		if placeholder != 0 {
			return 0, ValidationError("Контейнерный счёт не может участвовать в транзакции — выберите конечный счёт")
		}
	}
	// Only legacy numeric clients need conversion. Exact text takes precedence.
	value, target := in.ValueText, in.TargetText
	if value == "" {
		value = strconv.FormatFloat(in.Value, 'f', -1, 64)
	}
	if target == "" && in.ValueTarget != nil {
		target = strconv.FormatFloat(*in.ValueTarget, 'f', -1, 64)
	}
	transfer, err := NewTransfer(from, to, value, target)
	if err != nil {
		return 0, ValidationError(err.Error())
	}
	before, err := snapshotTransaction(tx, userID, in.TxID)
	if err != nil {
		return 0, err
	}
	id := in.TxID
	in.PostDate, err = transactionDate(tx, userID, id, in.PostDate, in.PostTime)
	if err != nil {
		return 0, err
	}
	// The user lock serializes lookup and insertion, including concurrent retries.
	var requestKey, payloadHash string
	if in.RequestID != "" {
		requestKey = fmt.Sprintf("%x", sha256.Sum256([]byte(in.RequestID)))
		payloadHash = transactionPayloadHash(in, transfer)
		var previousHash string
		var previousID int64
		err := tx.QueryRow("SELECT payload_hash,transaction_id FROM transaction_requests WHERE user_id=? AND request_key=?", userID, requestKey).Scan(&previousHash, &previousID)
		if err == nil {
			if previousHash != payloadHash {
				return 0, ValidationError("Этот request_id уже использован для другой операции")
			}
			return previousID, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	if id != 0 {
		if err := requireTransaction(tx, userID, id); err != nil {
			return 0, err
		}
		var count, positive, negative int
		if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN value_num > 0 THEN 1 ELSE 0 END),0),
   COALESCE(SUM(CASE WHEN value_num < 0 THEN 1 ELSE 0 END),0) FROM splits WHERE tx_id = ?`, id).Scan(&count, &positive, &negative); err != nil {
			return 0, err
		}
		if count != 2 || positive != 1 || negative != 1 {
			return 0, ValidationError("У этой операции нестандартное распределение сумм. Можно изменить только описание, комментарий, дату и теги")
		}
		if _, err := tx.Exec(`UPDATE transactions SET description = ?, post_date = ?, tags = ?, comment = COALESCE(?,comment) WHERE id = ? AND user_id = ?`, in.Description, in.PostDate, in.Tags, in.Comment, id, userID); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`DELETE FROM splits WHERE tx_id = ? AND user_id = ?`, id, userID); err != nil {
			return 0, err
		}
	} else {
		res, err := tx.Exec(`INSERT INTO transactions (user_id,post_date,enter_date,description,tags,comment) VALUES(?,?,?,?,?,COALESCE(?,''))`, userID, in.PostDate, time.Now(), in.Description, in.Tags, in.Comment)
		if err != nil {
			return 0, err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return 0, err
		}
	}
	for _, split := range []Posting{transfer.Debit, transfer.Credit} {
		if _, err := tx.Exec(`INSERT INTO splits (user_id,tx_id,account_id,value_num,value_denom) VALUES(?,?,?,?,?)`, userID, id, split.AccountID, split.Num, split.Denom); err != nil {
			return 0, err
		}
	}
	action := "create"
	if in.TxID != 0 {
		action = "update"
	}
	if err := RecordHistory(tx, userID, id, action, in.Source, before); err != nil {
		return 0, err
	}
	if requestKey != "" {
		if _, err := tx.Exec("INSERT INTO transaction_requests(user_id,request_key,payload_hash,transaction_id) VALUES(?,?,?,?)", userID, requestKey, payloadHash, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (h Store) UpdateMetadata(userID, id int64, date time.Time, description, tags string, comment *string, source string, clocks ...*string) error {
	if err := ValidateComment(comment); err != nil {
		return err
	}
	if date.IsZero() {
		return ValidationError("Укажите дату транзакции")
	}
	tx, err := h.BeginWrite(userID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireTransaction(tx, userID, id); err != nil {
		return err
	}
	before, err := snapshotTransaction(tx, userID, id)
	if err != nil {
		return err
	}
	var clock *string
	if len(clocks) > 0 {
		clock = clocks[0]
	}
	date, err = transactionDate(tx, userID, id, date, clock)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE transactions SET post_date = ?, description = ?, tags = ?, comment = COALESCE(?,comment) WHERE id = ? AND user_id = ?`, date, description, tags, comment, id, userID); err != nil {
		return err
	}
	if err := RecordHistory(tx, userID, id, "update", source, before); err != nil {
		return err
	}
	return tx.Commit()
}

// Delete удаляет транзакцию пользователя вместе со сплитами.
// Используется API и MCP-инструментами.
func (h Store) Delete(userID, txID int64, sources ...string) error {
	tx, err := h.BeginWrite(userID)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	before, err := snapshotTransaction(tx, userID, txID)
	if err != nil {
		return err
	}
	if before == nil {
		return ValidationError("Транзакция не найдена")
	}
	source := "api"
	if len(sources) > 0 {
		source = sources[0]
	}
	if err := deleteInTx(tx, userID, txID, source, before); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteInTx(tx *sql.Tx, userID, txID int64, source string, before *Snapshot) error {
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
		return ValidationError("Транзакция не найдена")
	}

	return RecordHistory(tx, userID, txID, "delete", source, before)
}

// transactionDate preserves the stored wall-clock time when older clients omit it.
// This runs under the same finance write lock as the subsequent save.
func transactionDate(tx *sql.Tx, userID, id int64, date time.Time, clock *string) (time.Time, error) {
	if clock != nil {
		var parsed time.Time
		var err error
		switch len(*clock) {
		case 5:
			parsed, err = time.Parse("15:04", *clock)
		case 8:
			parsed, err = time.Parse("15:04:05", *clock)
		default:
			return time.Time{}, ValidationError("Укажите время в формате HH:MM или HH:MM:SS")
		}
		if err != nil {
			return time.Time{}, ValidationError("Некорректное время транзакции")
		}
		return time.Date(date.Year(), date.Month(), date.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), 0, date.Location()), nil
	}
	if id != 0 {
		var old time.Time
		if err := tx.QueryRow(`SELECT post_date FROM transactions WHERE id=? AND user_id=?`, id, userID).Scan(&old); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return time.Time{}, ValidationError("Транзакция не найдена")
			}
			return time.Time{}, err
		}
		return time.Date(date.Year(), date.Month(), date.Day(), old.Hour(), old.Minute(), old.Second(), old.Nanosecond(), date.Location()), nil
	}
	return date, nil
}

func ValidateComment(comment *string) error {
	if comment != nil && (!utf8.ValidString(*comment) || utf8.RuneCountInString(*comment) > 16000) {
		return ValidationError("Комментарий должен содержать не более 16000 символов UTF-8")
	}
	return nil
}
