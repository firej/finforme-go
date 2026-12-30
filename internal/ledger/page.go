package ledger

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/evbogdanov/finforme/internal/amount"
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
	where := "1=1"
	var args []any
	if !f.From.IsZero() {
		where += " AND post_date>=?"
		args = append(args, f.From)
	}
	if !f.To.IsZero() {
		where += " AND post_date<?"
		args = append(args, f.To)
	}
	if f.Search != "" {
		where += ` AND (LOWER(COALESCE(t.description,'')) LIKE LOWER(?) ESCAPE '!' OR LOWER(COALESCE(t.comment,'')) LIKE LOWER(?) ESCAPE '!' OR LOWER(COALESCE(t.tags,'')) LIKE LOWER(?) ESCAPE '!')`
		pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(f.Search) + "%"
		args = append(args, pattern, pattern, pattern)
	}
	// Accumulate in chronological order before applying visibility. Fetch text
	// and counterparties only for the selected page, in the same read snapshot.
	rows, err := tx.QueryContext(ctx, `SELECT t.id,a.account_type,s.value_num,s.value_denom,(`+where+`)
 FROM splits s JOIN transactions t ON t.id=s.tx_id AND t.user_id=s.user_id
 JOIN accounts a ON a.id=s.account_id AND a.user_id=s.user_id
 WHERE s.user_id=? AND s.account_id=? ORDER BY t.post_date,t.id,s.id`, append(args, userID, accountID)...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	type summary struct {
		id                       int64
		income, expense, balance amount.Value
	}
	var matches []summary
	var balance, income, expense, totalIn, totalOut amount.Value
	var last int64
	var visible bool
	finish := func() {
		if visible {
			matches = append(matches, summary{last, income, expense, balance})
			totalIn = totalIn.Add(income)
			totalOut = totalOut.Add(expense)
			if income.Sign() > 0 {
				page.IncomeCount++
			}
			if expense.Sign() > 0 {
				page.ExpenseCount++
			}
		}
		income, expense = amount.Value{}, amount.Value{}
	}
	for rows.Next() {
		var id, n, d int64
		var kind string
		var include bool
		if err := rows.Scan(&id, &kind, &n, &d, &include); err != nil {
			return Page{}, err
		}
		if id != last {
			finish()
			last = id
			visible = include
		}
		v, err := amount.Fraction(n, d)
		if err != nil {
			return Page{}, err
		}
		if kind == "INCOME" {
			v = v.Neg()
		}
		balance = balance.Add(v)
		if v.Sign() > 0 {
			income = income.Add(v)
		} else if v.Sign() < 0 {
			expense = expense.Sub(v)
		}
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	finish()
	page.Total = len(matches)
	page.Income, page.Expense = totalIn.Float64(), totalOut.Float64()
	if f.Sort != "asc" {
		slices.Reverse(matches)
	}
	if limit > 0 {
		if f.Focus > 0 {
			position := slices.IndexFunc(matches, func(m summary) bool { return m.id == f.Focus })
			if position < 0 {
				return Page{}, ValidationError("Операция не найдена на этом счёте")
			}
			page.Offset = position / limit * limit
		}
		if page.Offset >= page.Total && page.Total > 0 {
			page.Offset = (page.Total - 1) / limit * limit
		}
		if page.Total > 0 {
			matches = matches[page.Offset:min(page.Total, page.Offset+limit)]
		}
	}
	for chunk := range slices.Chunk(matches, 500) {
		byID := make(map[int64]*Movement, len(chunk))
		args := []any{accountID, userID}
		batch := make([]Movement, len(chunk))
		for i, m := range chunk {
			batch[i] = Movement{ID: m.id, Income: m.income.Float64(), Expense: m.expense.Float64(), Balance: m.balance.Float64()}
			byID[m.id] = &batch[i]
			args = append(args, m.id)
		}
		query := `SELECT t.id,t.post_date,COALESCE(t.description,''),COALESCE(t.comment,''),COALESCE(t.tags,''),
 c.transaction_id IS NOT NULL,a.id,a.name FROM transactions t
 LEFT JOIN transaction_checks c ON c.user_id=t.user_id AND c.transaction_id=t.id
 LEFT JOIN splits s ON s.tx_id=t.id AND s.user_id=t.user_id AND s.account_id<>?
 LEFT JOIN accounts a ON a.id=s.account_id AND a.user_id=s.user_id
 WHERE t.user_id=? AND t.id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + `) ORDER BY t.id,a.id`
		if err := loadPageDetails(ctx, tx, query, args, byID); err != nil {
			return Page{}, err
		}
		page.Rows = append(page.Rows, batch...)
	}
	page.HasMore = page.Offset+len(page.Rows) < page.Total
	if err := tx.Commit(); err != nil {
		return Page{}, err
	}
	return page, nil
}

func loadPageDetails(ctx context.Context, tx *sql.Tx, query string, args []any, byID map[int64]*Movement) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m Movement
		var otherID sql.NullInt64
		var name sql.NullString
		if err := rows.Scan(&m.ID, &m.Date, &m.Description, &m.Comment, &m.Tags, &m.Checked, &otherID, &name); err != nil {
			return err
		}
		entry := byID[m.ID]
		entry.Date, entry.Description, entry.Comment, entry.Tags, entry.Checked = m.Date, m.Description, m.Comment, m.Tags, m.Checked
		n := len(entry.Others)
		if otherID.Valid && (n == 0 || entry.Others[n-1].ID != otherID.Int64) {
			entry.Others = append(entry.Others, Counterparty{ID: otherID.Int64, Name: name.String})
		}
	}
	return rows.Err()
}
