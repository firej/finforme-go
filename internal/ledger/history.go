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
