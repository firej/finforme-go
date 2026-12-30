package ledger

import (
	"context"
	"database/sql"
	"fmt"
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
	var kind string
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT a.account_type,u.ledger_revision FROM accounts a
 JOIN users u ON u.id=a.user_id WHERE a.user_id=? AND a.id=?`, userID, accountID).Scan(&kind, &revision); err == sql.ErrNoRows {
		return page, ValidationError("Счёт не найден")
	} else if err != nil {
		return page, err
	}
	var window pageWindow
	if limit == PageSize {
		key := pageKey{user: userID, account: accountID, revision: revision}
		window = h.pages.window(key, f, &page.PageStats)
	}
	matches, closing, err := readMovements(ctx, tx, userID, accountID, f, limit, window, &page.PageStats)
	if err != nil {
		return Page{}, err
	}
	desc := f.Sort != "asc"
	if kind == "INCOME" {
		page.Income, page.Expense = page.Expense, page.Income
		page.IncomeCount, page.ExpenseCount = page.ExpenseCount, page.IncomeCount
	}
	for chunk := range slices.Chunk(matches, 500) {
		byID := make(map[int64]*Movement, len(chunk))
		args := []any{accountID, userID}
		batch := make([]Movement, len(chunk))
		for i, m := range chunk {
			balance := m.balance.Value()
			if desc {
				// In reverse order the snapshot contains only later postings.
				balance = closing.Sub(balance)
			}
			income, expense := m.positive.Value(), m.negative.Value().Neg()
			if kind == "INCOME" {
				income, expense, balance = expense, income, balance.Neg()
			}
			batch[i] = Movement{ID: m.id, Income: income.Float64(), Expense: expense.Float64(), Balance: balance.Float64()}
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
	if window.build != nil {
		h.pages.put(window.build)
	}
	return page, nil
}

func readMovements(ctx context.Context, tx *sql.Tx, userID, accountID int64, f PageFilter, limit int, window pageWindow, stats *PageStats) ([]movementSummary, amount.Value, error) {
	// Read in display order. On a hit the IDs already encode visibility.
	desc := f.Sort != "asc"
	order := "t.post_date,t.id,s.id"
	if desc {
		order = "t.post_date DESC,t.id DESC,s.id"
	}
	var args []any
	where, restrict := "1=1", ""
	if window.cached == nil {
		where, args = pageVisibility(f)
	}
	args = append(args, userID, accountID)
	if window.cached != nil {
		restrict = " AND s.tx_id IN (" + strings.Repeat("?,", window.end-window.start-1) + "?)"
		for pos := window.start; pos < window.end; pos++ {
			block := window.cached.blocks[pos/PageSize]
			args = append(args, block.ids[pos%PageSize])
		}
		f.Offset = stats.Offset - window.start
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,s.value_num,s.value_denom,(`+where+`)
 FROM splits s JOIN transactions t ON t.id=s.tx_id AND t.user_id=s.user_id
 WHERE s.user_id=? AND s.account_id=?`+restrict+` ORDER BY `+order, args...)
	if err != nil {
		return nil, amount.Value{}, err
	}
	defer rows.Close()
	local := PageStats{Offset: f.Offset}
	matches, closing, err := scanMovements(rows, &local, f, limit, desc, window)
	if err != nil {
		return nil, amount.Value{}, err
	}
	if window.cached != nil {
		if local.Total != window.end-window.start {
			return nil, amount.Value{}, fmt.Errorf("incomplete journal page")
		}
		return matches, window.cached.closing, nil
	}
	*stats = local
	if window.build != nil {
		window.build.stats, window.build.closing = local, closing
	}
	return matches, closing, nil
}

func pageVisibility(f PageFilter) (string, []any) {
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
	return where, args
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

type movementSummary struct {
	id                          int64
	positive, negative, balance amount.Sum
}

// scanMovements keeps one page of visible transactions. Totals cover all
// matches, while the running balance includes even filtered-out postings.
func scanMovements(rows *sql.Rows, stats *PageStats, f PageFilter, limit int, desc bool, window pageWindow) ([]movementSummary, amount.Value, error) {
	matches := make([]movementSummary, 0, limit)
	var running, positive, negative amount.Sum
	var current movementSummary
	var started, visible, hasPositive, hasNegative bool
	selected := limit == 0
	finish := func() {
		if !visible {
			return
		}
		if hasPositive {
			stats.IncomeCount++
		}
		if hasNegative {
			stats.ExpenseCount++
		}
		if !desc {
			current.balance = running
		}
		if !selected {
			// Until the target is reached keep the latest aligned page as
			// fallback for an offset past the end, or for a focus within it.
			atOffset := f.Focus <= 0 && stats.Total == f.Offset
			if stats.Total%limit == 0 || atOffset {
				matches = matches[:0]
				stats.Offset = stats.Total
			}
			selected = atOffset || (f.Focus > 0 && current.id == f.Focus)
		}
		if limit == 0 || len(matches) < limit {
			matches = append(matches, current)
		}
		stats.Total++
	}
	var id, n, d int64
	var include bool
	for rows.Next() {
		if err := rows.Scan(&id, &n, &d, &include); err != nil {
			return nil, amount.Value{}, err
		}
		if !started || id != current.id {
			started = true
			finish()
			if err := window.checkpoint(stats.Total, id, include, &running); err != nil {
				return nil, amount.Value{}, err
			}
			current = movementSummary{id: id, balance: running}
			visible, hasPositive, hasNegative = include, false, false
		}
		if err := running.AddFraction(n, d); err != nil {
			return nil, amount.Value{}, err
		}
		if !visible {
			continue
		}
		// The denominator has already been validated by running.AddFraction.
		if n > 0 {
			hasPositive = true
			positive.AddFraction(n, d)
			current.positive.AddFraction(n, d)
		} else if n < 0 {
			hasNegative = true
			negative.AddFraction(n, d)
			current.negative.AddFraction(n, d)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, amount.Value{}, err
	}
	finish()
	if !selected && f.Focus > 0 {
		return nil, amount.Value{}, ValidationError("Операция не найдена на этом счёте")
	}
	stats.Income, stats.Expense = positive.Value().Float64(), negative.Value().Neg().Float64()
	return matches, running.Value(), nil
}
