package csvimport

import (
	"context"
	"database/sql"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
)

type movementKey struct {
	date, amount string
}

type matchKey struct {
	movementKey
	description string
	otherID     int64
}

type matchHistory struct {
	suggestions map[string]int64
	movements   map[movementKey]bool
	matches     map[matchKey][]int64
}

// A statement row can consume at most one matching transaction. Date and
// amount alone are evidence for review, never a reason to skip a purchase.
func (h *matchHistory) match(item *PreviewItem, units, fraction int64) {
	movement := movementKey{item.Date, big.NewRat(units, fraction).RatString()}
	key := matchKey{movement, item.Description, item.OtherAccountID}
	if ids := h.matches[key]; len(ids) > 0 {
		item.IsDuplicate = true
		item.ExistingTxID = ids[0]
		h.matches[key] = ids[1:]
	} else {
		item.PossibleDuplicate = h.movements[movement]
	}
}

// Read the statement period and previous uses of its descriptions together.
// Order newest first for category suggestions and group postings by transaction.
func loadHistory(ctx context.Context, db *sql.DB, userID, sourceID int64, input []Row) (matchHistory, error) {
	history := matchHistory{make(map[string]int64), make(map[movementKey]bool), make(map[matchKey][]int64)}
	var first, last time.Time
	descriptions := map[string]bool{}
	for _, r := range input {
		date, err := time.Parse(time.DateOnly, r.Date)
		if err != nil {
			continue
		}
		if first.IsZero() || date.Before(first) {
			first = date
		}
		if date.After(last) {
			last = date
		}
		if desc := strings.TrimSpace(r.Description); desc != "" {
			descriptions[desc] = true
		}
	}
	if first.IsZero() {
		return history, nil
	}

	query := `SELECT t.id,t.post_date,COALESCE(t.description,''),s.account_id,s.value_num,s.value_denom
		FROM transactions t JOIN splits s ON s.tx_id=t.id AND s.user_id=t.user_id
		WHERE t.user_id=? AND EXISTS (SELECT 1 FROM splits own
			WHERE own.user_id=t.user_id AND own.tx_id=t.id AND own.account_id=?)
		AND ((t.post_date>=? AND t.post_date<?)`
	args := []any{userID, sourceID, first.Format(time.DateOnly), ledger.EndOfDay(last)}
	if len(descriptions) > 0 {
		query += " OR t.description IN (" + strings.TrimSuffix(strings.Repeat("?,", len(descriptions)), ",") + ")"
		for desc := range descriptions {
			args = append(args, desc)
		}
	}
	query += ") ORDER BY t.post_date DESC,t.id DESC,s.id"
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return history, err
	}
	defer rows.Close()

	var id, otherID int64
	var date, description string
	var total big.Rat
	record := func() {
		if id == 0 {
			return
		}
		movement := movementKey{date, total.RatString()}
		history.movements[movement] = true
		if description == "" || otherID <= 0 {
			return
		}
		if _, ok := history.suggestions[description]; !ok {
			history.suggestions[description] = otherID
		}
		key := matchKey{movement, description, otherID}
		history.matches[key] = append(history.matches[key], id)
	}
	for rows.Next() {
		var txID, accountID, num, denom int64
		var posted time.Time
		var desc string
		if err := rows.Scan(&txID, &posted, &desc, &accountID, &num, &denom); err != nil {
			return history, err
		}
		if txID != id {
			record()
			id, otherID, date, description = txID, 0, posted.Format(time.DateOnly), strings.TrimSpace(desc)
			total.SetInt64(0)
		}
		if denom <= 0 {
			return history, fmt.Errorf("invalid split denominator for transaction %d", id)
		}
		if accountID == sourceID {
			total.Add(&total, big.NewRat(num, denom))
		} else if otherID == 0 {
			otherID = accountID
		} else if otherID != accountID {
			// A split across categories cannot safely suggest a single account.
			otherID = -1
		}
	}
	if err := rows.Err(); err != nil {
		return history, err
	}
	record()
	return history, nil
}
