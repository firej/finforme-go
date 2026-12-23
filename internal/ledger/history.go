package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
)

type SnapshotPosting struct {
	AccountID   int64  `json:"account_id"`
	CommodityID int64  `json:"commodity_id"`
	Account     string `json:"account"`
	Currency    string `json:"currency"`
	Num         int64  `json:"numerator"`
	Denom       int64  `json:"denominator"`
	Amount      string `json:"amount"`
}
type Snapshot struct {
	Num         string            `json:"num"`
	Date        time.Time         `json:"date"`
	Entered     time.Time         `json:"entered"`
	Description string            `json:"description"`
	Comment     string            `json:"comment"`
	Tags        string            `json:"tags"`
	Splits      []SnapshotPosting `json:"splits"`
}
type HistoryEntry struct {
	ID            int64     `json:"id"`
	TransactionID int64     `json:"transaction_id"`
	Action        string    `json:"action"`
	Source        string    `json:"source"`
	CreatedAt     time.Time `json:"created_at"`
	Before        *Snapshot `json:"before"`
	After         *Snapshot `json:"after"`
	RestoredID    int64     `json:"restored_id"`
}

func snapshotTransaction(tx *sql.Tx, userID, id int64) (*Snapshot, error) {
	s := &Snapshot{}
	err := tx.QueryRow(`SELECT COALESCE(num,''),post_date,enter_date,COALESCE(description,''),COALESCE(comment,''),COALESCE(tags,'') FROM transactions WHERE user_id=? AND id=?`, userID, id).Scan(&s.Num, &s.Date, &s.Entered, &s.Description, &s.Comment, &s.Tags)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT a.id,a.commodity_id,a.name,c.mnemonic,s.value_num,s.value_denom FROM splits s JOIN accounts a ON a.id=s.account_id AND a.user_id=s.user_id JOIN commodities c ON c.id=a.commodity_id WHERE s.user_id=? AND s.tx_id=? ORDER BY s.id`, userID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	s.Splits = []SnapshotPosting{}
	for rows.Next() {
		var p SnapshotPosting
		if err := rows.Scan(&p.AccountID, &p.CommodityID, &p.Account, &p.Currency, &p.Num, &p.Denom); err != nil {
			return nil, err
		}
		p.Amount = amount.Decimal(p.Num, p.Denom)
		s.Splits = append(s.Splits, p)
	}
	return s, rows.Err()
}
func RecordHistory(tx *sql.Tx, userID, id int64, action, source string, before *Snapshot) error {
	after, err := snapshotTransaction(tx, userID, id)
	if err != nil {
		return err
	}
	if source == "" {
		source = "api"
	}
	b, err := json.Marshal(before)
	if err != nil {
		return err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO transaction_history(user_id,transaction_id,action,source,created_at,before_json,after_json) VALUES(?,?,?,?,?,?,?)`, userID, id, action, source, time.Now().UTC(), string(b), string(a)); err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM transaction_checks WHERE user_id=? AND transaction_id=?`, userID, id)
	return err
}
func (h Store) History(userID, transactionID, beforeID int64) ([]HistoryEntry, error) {
	q := `SELECT id,transaction_id,action,source,created_at,before_json,after_json,restored_id FROM transaction_history WHERE user_id=?`
	args := []any{userID}
	if transactionID > 0 {
		q += ` AND transaction_id=?`
		args = append(args, transactionID)
	}
	if beforeID > 0 {
		q += ` AND id<?`
		args = append(args, beforeID)
	}
	rows, err := h.db.Query(q+` ORDER BY id DESC LIMIT 50`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []HistoryEntry{}
	for rows.Next() {
		var item HistoryEntry
		var b, a string
		if err := rows.Scan(&item.ID, &item.TransactionID, &item.Action, &item.Source, &item.CreatedAt, &b, &a, &item.RestoredID); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(b), &item.Before); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(a), &item.After); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
func (h Store) Restore(userID, historyID int64, source string) (int64, error) {
	tx, err := h.BeginWrite(userID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var action, b string
	var restored int64
	if err = tx.QueryRow(`SELECT action,before_json,restored_id FROM transaction_history WHERE user_id=? AND id=?`, userID, historyID).Scan(&action, &b, &restored); errors.Is(err, sql.ErrNoRows) {
		return 0, ValidationError("Запись истории не найдена")
	} else if err != nil {
		return 0, err
	}
	if action != "delete" {
		return 0, ValidationError("Восстановить можно только удалённую операцию")
	}
	if restored != 0 {
		return restored, nil
	}
	var s Snapshot
	if err = json.Unmarshal([]byte(b), &s); err != nil {
		return 0, err
	}
	// Historical snapshots can come from older or imported backups. Check
	// their postings against the actual accounts before making them live.
	var balance Balance
	for _, p := range s.Splits {
		var commodity int64
		var currency string
		err = tx.QueryRow(`SELECT a.commodity_id,c.mnemonic FROM accounts a JOIN commodities c ON c.id=a.commodity_id
			WHERE a.user_id=? AND a.id=? AND a.placeholder=0 AND a.account_type<>'ROOT'`, userID, p.AccountID).Scan(&commodity, &currency)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		if err != nil || commodity != p.CommodityID {
			return 0, ValidationError("Счёт удалён, стал контейнером или сменил валюту; восстановление отменено")
		}
		if err := balance.AddImported(currency, p.Num, p.Denom); err != nil {
			return 0, ValidationError(err.Error())
		}
	}
	if err := balance.Validate(); err != nil {
		return 0, ValidationError(err.Error())
	}
	res, err := tx.Exec(`INSERT INTO transactions(user_id,num,post_date,enter_date,description,comment,tags) VALUES(?,?,?,?,?,?,?)`, userID, s.Num, s.Date, s.Entered, s.Description, s.Comment, s.Tags)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, p := range s.Splits {
		if _, err = tx.Exec(`INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom) VALUES(?,?,?,?,?)`, userID, id, p.AccountID, p.Num, p.Denom); err != nil {
			return 0, err
		}
	}
	if err = RecordHistory(tx, userID, id, "restore", source, nil); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(`UPDATE transaction_history SET restored_id=? WHERE user_id=? AND id=?`, id, userID, historyID); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}
