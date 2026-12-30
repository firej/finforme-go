package csvimport

import (
	"database/sql"
	"slices"
	"strings"

	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
)

type account struct {
	ID, CommodityID, Fraction, ParentID int64
	Placeholder                         int
	Name, Currency                      string
}

type accountBook struct {
	source, imbalance account
	accounts          map[int64]account
}

func accountKey(name string) string {
	parts := strings.Split(strings.ToLower(name), ":")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ":")
}

// Index eligible names and paths once per preview. Zero marks an ambiguous key.
func (book accountBook) accountIndex() (map[string]int64, map[int64]string) {
	ids := make(map[string]int64)
	paths := make(map[int64]string)
	for id, a := range book.accounts {
		if id == book.source.ID || a.Placeholder != 0 || a.CommodityID != book.source.CommodityID {
			continue
		}
		parts := []string{a.Name}
		for parent, ok := book.accounts[a.ParentID]; ok; parent, ok = book.accounts[parent.ParentID] {
			if len(parts) >= len(book.accounts) {
				// Malformed hierarchy with a parent cycle.
				parts = nil
				break
			}
			parts = append(parts, parent.Name)
		}
		if parts == nil {
			continue
		}
		slices.Reverse(parts)
		paths[id] = strings.Join(parts, ":")
		for _, name := range []string{a.Name, paths[id]} {
			key := accountKey(name)
			if prev, exists := ids[key]; exists && prev != id {
				ids[key] = 0
			} else {
				ids[key] = id
			}
		}
	}
	return ids, paths
}

// An ID of zero denotes the prospective fallback in the preview only.
// Saving requires an explicit use_imbalance flag so missing IDs still fail.
func loadAccounts(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, userID, sourceID int64) (accountBook, error) {
	book := accountBook{accounts: make(map[int64]account)}
	rows, err := q.Query(`SELECT a.id,a.name,a.commodity_id,a.placeholder,c.mnemonic,c.fraction,a.account_type,COALESCE(a.parent_id,0)
		FROM accounts a JOIN commodities c ON c.id=a.commodity_id
		WHERE a.user_id=? AND a.account_type<>'ROOT' ORDER BY a.id`, userID)
	if err != nil {
		return book, err
	}
	defer rows.Close()
	var imbalances []account
	for rows.Next() {
		var a account
		var kind string
		if err := rows.Scan(&a.ID, &a.Name, &a.CommodityID, &a.Placeholder, &a.Currency, &a.Fraction, &kind, &a.ParentID); err != nil {
			return book, err
		}
		book.accounts[a.ID] = a
		if a.ID == sourceID {
			book.source = a
		}
		if kind == models.AccountTypeEquity && a.ID != sourceID && a.Placeholder == 0 &&
			(a.Name == "Дисбаланс" || strings.HasPrefix(a.Name, "Дисбаланс-") || a.Name == "Imbalance" || strings.HasPrefix(a.Name, "Imbalance-")) {
			imbalances = append(imbalances, a)
		}
	}
	if err := rows.Err(); err != nil {
		return book, err
	}
	if book.source.ID == 0 {
		return book, ledger.ValidationError("Исходный счёт не найден")
	}
	if book.source.Placeholder != 0 {
		return book, ledger.ValidationError("Исходный счёт — контейнерный, выберите конечный счёт")
	}
	book.imbalance = account{Name: "Дисбаланс-" + book.source.Currency, CommodityID: book.source.CommodityID, Currency: book.source.Currency, Fraction: book.source.Fraction}
	for _, a := range imbalances {
		if a.CommodityID == book.source.CommodityID {
			book.imbalance = a
			break
		}
	}
	return book, nil
}

func (book *accountBook) createImbalance(tx *sql.Tx, userID int64) error {
	a := &book.imbalance
	res, err := tx.Exec(`INSERT INTO accounts(user_id,name,account_type,commodity_id,commodity_scu,non_std_scu,description,hidden,placeholder)
		VALUES(?,?,'EQUITY',?,?,0,'Счёт для несбалансированных импортированных транзакций',0,0)`, userID, a.Name, a.CommodityID, a.Fraction)
	if err != nil {
		return err
	}
	a.ID, err = res.LastInsertId()
	if err != nil {
		return err
	}
	book.accounts[a.ID] = *a
	return nil
}
