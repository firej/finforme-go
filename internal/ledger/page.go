package ledger

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

const PageSize = 50

type PageFilter struct {
	From, To     time.Time
	Search, Sort string
	Offset       int
	Focus        int64
}

type PageStats struct {
	Total, IncomeCount, ExpenseCount int
	Income, Expense                  float64
	Offset                           int
	HasMore                          bool
}

type Page struct {
	PageStats
	Rows []Movement
}

type Counterparty struct {
	ID   int64
	Name string
}

type Movement struct {
	ID                         int64
	Date                       time.Time
	Description, Comment, Tags string
	Income, Expense, Balance   float64
	Checked                    bool
	Others                     []Counterparty
}

// Window balances are computed before applying search/period/pagination, so each
// visible row retains its actual historical balance, including hidden older rows.
const accountLedgerCTE = `WITH movements AS (
 SELECT t.id,t.post_date,COALESCE(t.description,'') AS description,COALESCE(t.comment,'') AS comment,COALESCE(t.tags,'') AS tags,
 SUM(CAST(s.value_num AS DECIMAL(65,16))*1.0/s.value_denom * CASE WHEN a.account_type='INCOME' THEN -1 ELSE 1 END) AS movement,
 SUM(CASE WHEN s.value_num * CASE WHEN a.account_type='INCOME' THEN -1 ELSE 1 END>0 THEN CAST(s.value_num AS DECIMAL(65,16))*1.0/s.value_denom * CASE WHEN a.account_type='INCOME' THEN -1 ELSE 1 END ELSE 0 END) AS income,
 SUM(CASE WHEN s.value_num * CASE WHEN a.account_type='INCOME' THEN -1 ELSE 1 END<0 THEN -CAST(s.value_num AS DECIMAL(65,16))*1.0/s.value_denom * CASE WHEN a.account_type='INCOME' THEN -1 ELSE 1 END ELSE 0 END) AS expense
 FROM transactions t JOIN splits s ON s.tx_id=t.id AND s.user_id=t.user_id JOIN accounts a ON a.id=s.account_id AND a.user_id=s.user_id
 WHERE t.user_id=? AND s.account_id=? GROUP BY t.id,t.post_date,t.description,t.comment,t.tags
), ledger AS (SELECT movements.*,SUM(movement) OVER (ORDER BY post_date,id ROWS UNBOUNDED PRECEDING) AS balance FROM movements) `

func (h Store) AccountPage(ctx context.Context, userID, accountID int64, f PageFilter) (Page, error) {
	return h.movements(ctx, userID, accountID, f, PageSize)
}

// AccountMovements serves the legacy full table with the same running balances.
func (h Store) AccountMovements(ctx context.Context, userID, accountID int64, order string) ([]Movement, error) {
	p, err := h.movements(ctx, userID, accountID, PageFilter{Sort: order}, 0)
	if err != nil {
		return nil, err
	}
	return p.Rows, nil
}

func (h Store) movements(ctx context.Context, userID, accountID int64, f PageFilter, limit int) (Page, error) {
	var page Page
	if f.Offset < 0 {
		return page, ValidationError("Некорректная страница")
	}
	page.Offset = f.Offset
	// One read transaction keeps count, opening/running balances and rows consistent.
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	var owned int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE user_id=? AND id=?`, userID, accountID).Scan(&owned); err != nil {
		return page, err
	}
	if owned != 1 {
		return page, ValidationError("Счёт не найден")
	}
	where := " WHERE 1=1"
	args := []any{userID, accountID}
	if !f.From.IsZero() {
		where += " AND post_date>=?"
		args = append(args, f.From)
	}
	if !f.To.IsZero() {
		where += " AND post_date<?"
		args = append(args, f.To)
	}
	if f.Search != "" {
		where += ` AND (LOWER(description) LIKE LOWER(?) ESCAPE '!' OR LOWER(comment) LIKE LOWER(?) ESCAPE '!' OR LOWER(tags) LIKE LOWER(?) ESCAPE '!')`
		pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(f.Search) + "%"
		args = append(args, pattern, pattern, pattern)
	}
	if limit > 0 {
		err = tx.QueryRowContext(ctx, accountLedgerCTE+`SELECT COUNT(*),COALESCE(SUM(income),0),COALESCE(SUM(expense),0),COALESCE(SUM(CASE WHEN income>0 THEN 1 ELSE 0 END),0),COALESCE(SUM(CASE WHEN expense>0 THEN 1 ELSE 0 END),0) FROM ledger`+where, args...).Scan(&page.Total, &page.Income, &page.Expense, &page.IncomeCount, &page.ExpenseCount)
		if err != nil {
			return page, err
		}
	}
	order := "DESC"
	if f.Sort == "asc" {
		order = "ASC"
	}
	if limit > 0 && f.Focus > 0 {
		var position int
		err = tx.QueryRowContext(ctx, accountLedgerCTE+`SELECT position FROM (SELECT id,ROW_NUMBER() OVER (ORDER BY post_date `+order+`,id `+order+`) - 1 AS position FROM ledger) ranked WHERE id=?`, userID, accountID, f.Focus).Scan(&position)
		if err != nil {
			if err != sql.ErrNoRows {
				return page, err
			}
			return page, ValidationError("Операция не найдена на этом счёте")
		}
		page.Offset = position / limit * limit
	}
	if limit > 0 && page.Offset >= page.Total && page.Total > 0 {
		page.Offset = (page.Total - 1) / limit * limit
	}

	// Select the page before joining the other postings, so a transaction with
	// many counterparties still occupies exactly one position in the result.
	query := accountLedgerCTE + `, visible AS (SELECT id,post_date,description,comment,tags,income,expense,balance
 FROM ledger` + where + " ORDER BY post_date " + order + ",id " + order
	if limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, page.Offset)
	}
	query += `)
 SELECT v.id,v.post_date,v.description,v.comment,v.tags,v.income,v.expense,v.balance,
        c.transaction_id IS NOT NULL,a.id,a.name
 FROM visible v
 LEFT JOIN transaction_checks c ON c.user_id=? AND c.transaction_id=v.id
 LEFT JOIN splits s ON s.tx_id=v.id AND s.user_id=? AND s.account_id<>?
 LEFT JOIN accounts a ON a.id=s.account_id AND a.user_id=s.user_id
 ORDER BY v.post_date ` + order + ",v.id " + order + ",a.id"
	rows, err := tx.QueryContext(ctx, query, append(args, userID, userID, accountID)...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Movement
		var otherID sql.NullInt64
		var name sql.NullString
		if err := rows.Scan(&m.ID, &m.Date, &m.Description, &m.Comment, &m.Tags, &m.Income, &m.Expense, &m.Balance, &m.Checked, &otherID, &name); err != nil {
			return Page{}, err
		}
		if len(page.Rows) == 0 || page.Rows[len(page.Rows)-1].ID != m.ID {
			page.Rows = append(page.Rows, m)
		}
		entry := &page.Rows[len(page.Rows)-1]
		n := len(entry.Others)
		if otherID.Valid && (n == 0 || entry.Others[n-1].ID != otherID.Int64) {
			entry.Others = append(entry.Others, Counterparty{ID: otherID.Int64, Name: name.String})
		}
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	page.HasMore = page.Offset+len(page.Rows) < page.Total
	if err := tx.Commit(); err != nil {
		return Page{}, err
	}
	return page, nil
}
