package handlers

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
)

func (h *Handler) ledger() ledger.Store { return ledger.NewStore(h.db) }

// Serialize financial writes for one user before reading any validation state.
// UPDATE takes an InnoDB row lock even if the value does not change. It also
// works with SQLite in tests; RowsAffected is intentionally not used here.
func (h *Handler) beginFinanceWrite(userID int64) (*sql.Tx, error) {
	tx, err := h.db.Begin()
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`UPDATE users SET id = id WHERE id = ?`, userID); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func writeFinanceError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	message := "Не удалось сохранить изменения. Попробуйте ещё раз."
	var invalid validationError
	if errors.As(err, &invalid) {
		status = http.StatusBadRequest
		message = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// Restrict to cents that float64 can represent exactly as integers. Reject
// non-finite, nonpositive, sub-cent and out-of-range amounts before conversion.
func transactionCents(value float64) (int64, error) {
	scaled := value * 100
	rounded := math.Round(scaled)
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 || rounded < 1 || rounded > (1<<53)-1 {
		return 0, validationError("Сумма должна быть положительной, не меньше 0,01 и не больше 90 071 992 547 409,90")
	}
	if value != rounded/100 {
		return 0, validationError("Укажите сумму с точностью до двух знаков после запятой")
	}
	return int64(rounded), nil
}

func requireTransaction(tx *sql.Tx, userID, id int64) error {
	if id <= 0 {
		return validationError("Транзакция не найдена")
	}
	var found int64
	if err := tx.QueryRow(`SELECT id FROM transactions WHERE id = ? AND user_id = ?`, id, userID).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return validationError("Транзакция не найдена")
		}
		return err
	}
	return nil
}

// Hash the stored values so equivalent HTTP and MCP amounts and times agree.
func transactionPayloadHash(in txSaveInput, transfer ledger.Transfer) string {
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

func (h *Handler) saveTransaction(userID int64, in txSaveInput) (int64, error) {
	if in.RequestID != "" && (in.TxID != 0 || strings.TrimSpace(in.RequestID) == "" || utf8.RuneCountInString(in.RequestID) > 128) {
		return 0, validationError("request_id допустим только при создании операции и должен содержать от 1 до 128 символов")
	}
	if err := validateTransactionComment(in.Comment); err != nil {
		return 0, err
	}
	if in.TxID < 0 || in.PostDate.IsZero() {
		return 0, validationError("Укажите корректные ID и дату транзакции")
	}
	tx, err := h.beginFinanceWrite(userID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	from := ledger.Account{ID: in.CreditAccountID}
	to := ledger.Account{ID: in.DebitAccountID}
	for _, account := range []*ledger.Account{&to, &from} {
		var placeholder int
		err := tx.QueryRow(`SELECT a.commodity_id, a.placeholder, c.fraction FROM accounts a JOIN commodities c ON c.id=a.commodity_id WHERE a.id = ? AND a.user_id = ?`, account.ID, userID).Scan(&account.CommodityID, &placeholder, &account.Fraction)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, validationError("Счёт не найден")
		}
		if err != nil {
			return 0, err
		}
		if placeholder != 0 {
			return 0, validationError("Контейнерный счёт не может участвовать в транзакции — выберите конечный счёт")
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
	transfer, err := ledger.NewTransfer(from, to, value, target)
	if err != nil {
		return 0, validationError(err.Error())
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
				return 0, validationError("Этот request_id уже использован для другой операции")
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
			return 0, validationError("У этой операции нестандартное распределение сумм. Можно изменить только описание, комментарий, дату и теги")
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
	for _, split := range []ledger.Posting{transfer.Debit, transfer.Credit} {
		if _, err := tx.Exec(`INSERT INTO splits (user_id,tx_id,account_id,value_num,value_denom) VALUES(?,?,?,?,?)`, userID, id, split.AccountID, split.Num, split.Denom); err != nil {
			return 0, err
		}
	}
	action := "create"
	if in.TxID != 0 {
		action = "update"
	}
	if err := recordTransactionHistory(tx, userID, id, action, in.Source, before); err != nil {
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

func (h *Handler) updateTransactionMetadata(userID, id int64, date time.Time, description, tags string, comment *string, clocks ...*string) error {
	return h.updateTransactionMetadataFrom(userID, id, date, description, tags, comment, "api", clocks...)
}
func (h *Handler) updateTransactionMetadataFrom(userID, id int64, date time.Time, description, tags string, comment *string, source string, clocks ...*string) error {
	if err := validateTransactionComment(comment); err != nil {
		return err
	}
	if date.IsZero() {
		return validationError("Укажите дату транзакции")
	}
	tx, err := h.beginFinanceWrite(userID)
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
	if err := recordTransactionHistory(tx, userID, id, "update", source, before); err != nil {
		return err
	}
	return tx.Commit()
}

func (h *Handler) APITransactionMetadataSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeFinanceError(w, validationError("Не удалось прочитать форму"))
		return
	}
	userID, _ := h.getUserID(r)
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		writeFinanceError(w, validationError("Некорректный ID транзакции"))
		return
	}
	date, err := time.Parse("2006-01-02", r.FormValue("post_date"))
	if err != nil {
		writeFinanceError(w, validationError("Некорректная дата"))
		return
	}
	if err := h.updateTransactionMetadataFrom(userID, id, date, r.FormValue("description"), r.FormValue("tags"), optionalFormComment(r), financeSource(r), optionalFormTime(r)); err != nil {
		writeFinanceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"result": "ok", "id": id})
}

// Omitted fields from older clients preserve comments; an explicit empty value clears them.
func optionalFormComment(r *http.Request) *string {
	if !r.PostForm.Has("comment") {
		return nil
	}
	value := r.PostForm.Get("comment")
	return &value
}

func validateTransactionComment(comment *string) error {
	if comment != nil && (!utf8.ValidString(*comment) || utf8.RuneCountInString(*comment) > 16000) {
		return validationError("Комментарий должен содержать не более 16000 символов UTF-8")
	}
	return nil
}

// Old postings can be more precise than today's currency settings. Keep them
// editable through metadata only rather than forcing a rounded replacement.
func transactionMetadataOnly(debit, credit []map[string]interface{}, currencies map[int64]*models.Commodity) bool {
	if len(debit) != 1 || len(credit) != 1 {
		return true
	}
	for _, split := range []map[string]interface{}{debit[0], credit[0]} {
		id, _ := split["commodity_id"].(int64)
		currency := currencies[id]
		if currency == nil {
			continue
		}
		text, _ := split["value_exact"].(string)
		if text == "" {
			value, _ := split["value"].(float64)
			text = strconv.FormatFloat(value, 'f', -1, 64)
		}
		if _, err := amount.Parse(text, int64(currency.Fraction)); err != nil {
			return true
		}
	}
	return false
}
