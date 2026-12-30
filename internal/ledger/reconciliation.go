package ledger

import (
	"database/sql"
	"slices"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
)

type Reconciliation struct {
	ID         int64  `json:"id"`
	AccountID  int64  `json:"account_id"`
	Date       string `json:"date"`
	Currency   string `json:"currency"`
	Actual     string `json:"actual"`
	Expected   string `json:"expected"`
	Difference string `json:"difference"`
	Matches    bool   `json:"matches"`
	Stale      bool   `json:"stale"`
	hash       string
	fraction   int64
}

// ReconciliationPoint describes a saved check at its original currency precision.
type ReconciliationPoint struct {
	AccountID int64
	Date      time.Time
	Expected  string
	Fraction  int64
}

// ReconciliationStates returns results in input order, including repeated dates.
// Each account is read once through its last cutoff in the caller's snapshot.
func ReconciliationStates(tx *sql.Tx, userID int64, points []ReconciliationPoint) ([]Reconciliation, error) {
	byAccount := make(map[int64][]int)
	for i, p := range points {
		byAccount[p.AccountID] = append(byAccount[p.AccountID], i)
	}
	out := make([]Reconciliation, len(points))
	for id, indices := range byAccount {
		slices.SortFunc(indices, func(i, j int) int { return points[i].Date.Compare(points[j].Date) })
		if err := readReconciliations(tx, userID, id, points, indices, out, true); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func ReconciliationState(tx *sql.Tx, userID, accountID int64, date time.Time, expected string, historicalFraction ...int64) (Reconciliation, error) {
	point := ReconciliationPoint{AccountID: accountID, Date: date, Expected: expected}
	if len(historicalFraction) > 0 {
		point.Fraction = historicalFraction[0]
	}
	var out [1]Reconciliation
	err := readReconciliations(tx, userID, accountID, []ReconciliationPoint{point}, []int{0}, out[:], len(historicalFraction) > 0)
	return out[0], err
}

func readReconciliations(tx *sql.Tx, userID, accountID int64, points []ReconciliationPoint, indices []int, out []Reconciliation, historical bool) error {
	var kind, currency string
	var placeholder int
	var fraction int64
	err := tx.QueryRow(`SELECT a.account_type,a.placeholder,c.mnemonic,c.fraction FROM accounts a JOIN commodities c ON c.id=a.commodity_id WHERE a.user_id=? AND a.id=?`, userID, accountID).Scan(&kind, &placeholder, &currency, &fraction)
	if err == sql.ErrNoRows {
		return ValidationError("Счёт не найден")
	}
	if err != nil {
		return err
	}
	if placeholder != 0 && !historical {
		return ValidationError("Сверка доступна только для конечного счёта")
	}

	dates := make([]time.Time, len(indices))
	targets := make([]amount.Value, len(indices))
	for j, i := range indices {
		p := points[i]
		dates[j] = p.Date
		denom := fraction
		if historical {
			denom = p.Fraction
		}
		n, err := amount.Parse(p.Expected, denom)
		if err != nil {
			return ValidationError(err.Error())
		}
		targets[j], err = amount.Fraction(n, denom)
		if err != nil {
			return err
		}
	}
	fingerprints := NewReconciliationFingerprints(accountID, kind, currency, placeholder, dates)
	rows, err := tx.Query(`SELECT s.id,s.tx_id,t.post_date,s.value_num,s.value_denom
 FROM splits s JOIN transactions t ON t.id=s.tx_id AND t.user_id=s.user_id
 WHERE s.user_id=? AND s.account_id=? AND t.post_date<? ORDER BY s.id`, userID, accountID, fingerprints.cutoffs[len(indices)-1])
	if err != nil {
		return err
	}
	defer rows.Close()
	changes := make([]amount.Value, len(indices))
	var id, tid, num, denom int64
	var posted time.Time
	for rows.Next() {
		if err := rows.Scan(&id, &tid, &posted, &num, &denom); err != nil {
			return err
		}
		first, err := fingerprints.Add(id, tid, posted, num, denom)
		if err != nil {
			return err
		}
		if first == len(indices) {
			continue
		}
		posting, err := amount.Fraction(num, denom)
		if err != nil {
			return err
		}
		// Add once to the first affected period. The running sum below includes
		// this posting in all later checks, even for a backdated transaction.
		changes[first] = changes[first].Add(posting)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var total amount.Value
	for j, i := range indices {
		if kind == "INCOME" {
			total = total.Sub(changes[j])
		} else {
			total = total.Add(changes[j])
		}
		delta := total.Sub(targets[j])
		out[i] = Reconciliation{
			AccountID:  accountID,
			Date:       points[i].Date.Format(time.DateOnly),
			Currency:   currency,
			Actual:     total.Rat().FloatString(8),
			Expected:   targets[j].Rat().FloatString(8),
			Difference: delta.Rat().FloatString(8),
			Matches:    delta.Sign() == 0,
			hash:       fingerprints.groups.at(j),
			fraction:   fraction,
		}
	}
	return nil
}

func (h Store) Reconcile(userID, accountID int64, date time.Time, expected string, save bool) (Reconciliation, error) {
	if date.IsZero() || date.Year() < 1000 || date.Year() > 9999 {
		return Reconciliation{}, ValidationError("Некорректная дата")
	}
	tx, err := h.BeginLocked(userID)
	if err != nil {
		return Reconciliation{}, err
	}
	defer tx.Rollback()
	out, err := ReconciliationState(tx, userID, accountID, date, expected)
	if err != nil {
		return out, err
	}
	if save {
		if !out.Matches {
			return out, ValidationError("Остатки не совпадают. Проверьте пропущенные или повторные операции")
		}
		n, _ := amount.Parse(expected, out.fraction)
		res, err := tx.Exec(`INSERT INTO account_reconciliations(user_id,account_id,as_of,expected_num,expected_denom,ledger_hash,created_at) VALUES(?,?,?,?,?,?,?)`, userID, accountID, date, n, out.fraction, out.hash, time.Now().UTC())
		if err != nil {
			return out, err
		}
		out.ID, err = res.LastInsertId()
		if err != nil {
			return out, err
		}
		// Checking a transaction is explicit and independent; reconciling a closing
		// balance does not silently mark individual transactions as reviewed.
	}
	return out, tx.Commit()
}

func (h Store) LatestReconciliation(userID, accountID int64) (*Reconciliation, error) {
	tx, err := h.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id, num, denom int64
	var date time.Time
	var hash string
	err = tx.QueryRow(`SELECT id,as_of,expected_num,expected_denom,ledger_hash FROM account_reconciliations WHERE user_id=? AND account_id=? ORDER BY as_of DESC,id DESC LIMIT 1`, userID, accountID).Scan(&id, &date, &num, &denom, &hash)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Existing precision may be higher than the currency's current input setting.
	out, err := ReconciliationState(tx, userID, accountID, date, amount.Decimal(num, denom), denom)
	if err != nil {
		return nil, err
	}
	out.ID = id
	out.Stale = out.hash != hash
	return &out, tx.Commit()
}

func (h Store) SetChecked(userID, id int64, checked bool) error {
	tx, err := h.BeginLocked(userID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireTransaction(tx, userID, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM transaction_checks WHERE user_id=? AND transaction_id=?`, userID, id); err != nil {
		return err
	}
	if checked {
		if _, err := tx.Exec(`INSERT INTO transaction_checks(user_id,transaction_id,checked_at) VALUES(?,?,?)`, userID, id, time.Now().UTC()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Fingerprint lets backup import/export compare the postings without exposing the hash in JSON.
func (r Reconciliation) Fingerprint() string { return r.hash }
