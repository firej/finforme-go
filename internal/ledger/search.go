package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"
)

type SearchHit struct {
	ID, AccountID              int64
	Date                       time.Time
	Description, Comment, Tags string
	Postings                   []Posting
}

type SearchPage struct {
	Hits    []SearchHit
	HasMore bool
}

var searchNumber = regexp.MustCompile(`^[+-]?(?:[0-9]+|[0-9]{1,3}(?: [0-9]{3})+)(?:[.,][0-9]{1,8})?$`)

type searchAmount struct {
	num, denom int64
	signed     bool
}

// Reduce the query once. A posting matches when its numerator and denominator
// are the same integer multiple of the reduced fraction, without rounding.
func parseSearchAmount(q string) searchAmount {
	q = strings.NewReplacer("−", "-", "\u00a0", " ", "\u202f", " ").Replace(q)
	if !searchNumber.MatchString(q) {
		return searchAmount{}
	}
	text := strings.ReplaceAll(strings.ReplaceAll(q, " ", ""), ",", ".")
	r, ok := new(big.Rat).SetString(text)
	if !ok || !r.Num().IsInt64() {
		return searchAmount{}
	}
	return searchAmount{r.Num().Int64(), r.Denom().Int64(), q[0] == '-' || q[0] == '+'}
}

func (a searchAmount) matches(n, d int64) bool {
	if a.denom == 0 || d <= 0 || d%a.denom != 0 {
		return false
	}
	scale := d / a.denom
	return n%scale == 0 && (n/scale == a.num || !a.signed && n/scale == -a.num)
}

func textMatches(q, description, comment, tags string) bool {
	return strings.Contains(strings.ToLower(description), q) ||
		strings.Contains(strings.ToLower(comment), q) ||
		strings.Contains(strings.ToLower(tags), q)
}

// Text-only queries can page through transaction headers before fetching any
// splits. Go's Unicode matching works with Cyrillic on both supported drivers.
func textPage(ctx context.Context, tx *sql.Tx, userID int64, q string, offset int) ([]int64, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,COALESCE(description,''),COALESCE(comment,''),COALESCE(tags,'')
 FROM transactions WHERE user_id=? ORDER BY post_date DESC,id DESC`, userID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var id int64
	var description, comment, tags string
	var ids []int64
	for rows.Next() {
		if err := rows.Scan(&id, &description, &comment, &tags); err != nil {
			return nil, false, err
		}
		if !textMatches(q, description, comment, tags) {
			continue
		}
		if offset > 0 {
			offset--
			continue
		}
		if len(ids) == PageSize {
			return ids, true, nil
		}
		ids = append(ids, id)
	}
	return ids, false, rows.Err()
}

// Search returns each matching transaction once, with all its postings.
func (s Store) Search(ctx context.Context, userID int64, query string, accountIDs map[int64]bool, offset int) (SearchPage, error) {
	var page SearchPage
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return page, nil
	}
	if offset < 0 || len(q) > 1000 {
		return page, ValidationError("Некорректный запрос поиска")
	}
	value := parseSearchAmount(q)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	args := []any{userID}
	restrict := ""
	if len(accountIDs) == 0 && value.denom == 0 {
		ids, more, err := textPage(ctx, tx, userID, q, offset)
		if err != nil || len(ids) == 0 {
			return page, err
		}
		page.HasMore = more
		offset = 0
		restrict = " AND t.id IN (" + strings.Repeat("?,", len(ids)-1) + "?)"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.post_date,COALESCE(t.description,''),COALESCE(t.comment,''),COALESCE(t.tags,''),
 s.account_id,s.value_num,s.value_denom
 FROM transactions t JOIN splits s ON s.user_id=t.user_id AND s.tx_id=t.id
 JOIN accounts a ON a.user_id=t.user_id AND a.id=s.account_id
 WHERE t.user_id=?`+restrict+` ORDER BY t.post_date DESC,t.id DESC,s.id`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var hit SearchHit
	var textMatch bool
	finish := func() bool {
		if hit.ID == 0 {
			return false
		}
		var source, byAmount, byAccount int64
		for _, p := range hit.Postings {
			if source == 0 || p.Num < 0 {
				source = p.AccountID
			}
			if accountIDs[p.AccountID] {
				byAccount = p.AccountID
			}
			if value.matches(p.Num, p.Denom) && (byAmount == 0 || p.Num < 0) {
				byAmount = p.AccountID
			}
		}
		switch {
		case byAccount != 0:
			hit.AccountID = byAccount
		case byAmount != 0:
			hit.AccountID = byAmount
		case textMatch:
			hit.AccountID = source
		default:
			return false
		}
		if offset > 0 {
			offset--
			return false
		}
		if len(page.Hits) == PageSize {
			page.HasMore = true
			return true
		}
		page.Hits = append(page.Hits, hit)
		hit.Postings = nil
		return false
	}
	var id int64
	var date time.Time
	var description, comment, tags string
	var p Posting
	for rows.Next() {
		if err := rows.Scan(&id, &date, &description, &comment, &tags, &p.AccountID, &p.Num, &p.Denom); err != nil {
			return SearchPage{}, err
		}
		if id != hit.ID {
			if finish() {
				return page, nil
			}
			hit = SearchHit{ID: id, Date: date, Description: description, Comment: comment, Tags: tags, Postings: hit.Postings[:0]}
			textMatch = restrict != "" || textMatches(q, description, comment, tags)
		}
		if p.Denom <= 0 {
			return SearchPage{}, fmt.Errorf("invalid split denominator for transaction %d", id)
		}
		hit.Postings = append(hit.Postings, p)
	}
	if err := rows.Err(); err != nil {
		return SearchPage{}, err
	}
	finish()
	return page, nil
}
