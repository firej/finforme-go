package ledger

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
)

// RecordImportedCreations snapshots a batch of newly inserted CSV transactions.
// Read back database timestamps and split order just like RecordHistory.
// New IDs have no prior checks to clear.
func RecordImportedCreations(tx *sql.Tx, userID int64, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	args := make([]any, 1, len(ids)+1)
	args[0] = userID
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.Query(`SELECT /*! STRAIGHT_JOIN */ t.id,COALESCE(t.num,''),t.post_date,t.enter_date,COALESCE(t.description,''),COALESCE(t.comment,''),COALESCE(t.tags,''),
 a.id,a.commodity_id,a.name,c.mnemonic,s.value_num,s.value_denom
 FROM transactions t JOIN splits s /*! FORCE INDEX (idx_splits_tx_id) */ ON s.tx_id=t.id AND s.user_id=t.user_id
 JOIN accounts a ON a.id=s.account_id AND a.user_id=s.user_id
 JOIN commodities c ON c.id=a.commodity_id
 WHERE t.user_id=? AND t.id IN (`+strings.Repeat("?,", len(ids)-1)+`?) ORDER BY t.id,s.id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	snapshots := make(map[int64]*Snapshot, len(ids))
	for rows.Next() {
		var id int64
		var s Snapshot
		var p SnapshotPosting
		if err := rows.Scan(&id, &s.Num, &s.Date, &s.Entered, &s.Description, &s.Comment, &s.Tags,
			&p.AccountID, &p.CommodityID, &p.Account, &p.Currency, &p.Num, &p.Denom); err != nil {
			return err
		}
		if snapshots[id] == nil {
			snapshots[id] = &s
		}
		p.Amount = amount.Decimal(p.Num, p.Denom)
		snapshots[id].Splits = append(snapshots[id].Splits, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	values := make([]any, 0, len(ids)*4)
	now := time.Now().UTC()
	for _, id := range ids {
		snap := snapshots[id]
		if snap == nil || len(snap.Splits) != 2 {
			return fmt.Errorf("incomplete CSV transaction %d", id)
		}
		body, err := json.Marshal(snap)
		if err != nil {
			return err
		}
		values = append(values, userID, id, now, string(body))
	}
	const row = "(?,?,'create','import',?,'null',?),"
	_, err = tx.Exec(`INSERT INTO transaction_history(user_id,transaction_id,action,source,created_at,before_json,after_json)
 VALUES `+strings.TrimSuffix(strings.Repeat(row, len(ids)), ","), values...)
	return err
}
