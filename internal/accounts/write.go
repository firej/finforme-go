package accounts

import (
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/evbogdanov/finforme/internal/ledger"
)

// Change preserves omitted fields on update. An explicit ParentID of zero
// detaches the account, while false clears a flag.
type Change struct {
	Name, AccountType, Description *string
	CommodityID, ParentID          *int64
	Hidden, Placeholder            *bool
}

// ValidateParent проверяет, что родительский счёт принадлежит пользователю
// и не создаёт цикл (родитель не является самим счётом или его потомком).
// accountID = 0 при создании нового счёта.
func ValidateParent(q interface {
	QueryRow(string, ...interface{}) *sql.Row
}, userID, accountID, parentID int64) error {
	current := parentID
	seen := make(map[int64]bool)
	for current != 0 {
		if seen[current] {
			return ledger.ValidationError("в иерархии родительского счёта обнаружен цикл")
		}
		seen[current] = true
		if current == accountID {
			return ledger.ValidationError("родительский счёт не может быть самим счётом или его потомком")
		}
		var next sql.NullInt64
		err := q.QueryRow(
			`SELECT parent_id FROM accounts WHERE id = ? AND user_id = ?`,
			current, userID,
		).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return ledger.ValidationError("родительский счёт не найден")
		}
		if err != nil {
			return err
		}
		if !next.Valid {
			return nil
		}
		current = next.Int64
	}
	return nil
}

// Read, merge and validate under the same per-user lock as other finance writes.
func Save(db *sql.DB, userID, id int64, in Change) (int64, error) {
	tx, err := ledger.NewStore(db).BeginWrite(userID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var name, kind, description string
	var currency, oldCurrency int64
	var parent sql.NullInt64
	var hidden, placeholder, oldPlaceholder bool
	if id != 0 {
		old, err := scanAccount(tx.QueryRow(accountFields+" AND id=?", userID, id))
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ledger.ValidationError("Счёт не найден")
		}
		if err != nil {
			return 0, err
		}
		if strings.EqualFold(strings.TrimSpace(old.AccountType), "ROOT") {
			return 0, ledger.ValidationError("Системный ROOT нельзя изменять")
		}
		name, kind, description = old.Name, old.AccountType, old.Description
		currency, oldCurrency = old.CommodityID, old.CommodityID
		hidden, placeholder = old.Hidden != 0, old.Placeholder != 0
		oldPlaceholder = placeholder
		if old.ParentID != nil {
			parent = sql.NullInt64{Int64: *old.ParentID, Valid: true}
		}
	}
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
	}
	if in.AccountType != nil {
		kind = *in.AccountType
	}
	if in.CommodityID != nil {
		currency = *in.CommodityID
	}
	if in.Description != nil {
		description = *in.Description
	}
	if in.Hidden != nil {
		hidden = *in.Hidden
	}
	if in.Placeholder != nil {
		placeholder = *in.Placeholder
	}
	if in.ParentID != nil {
		if *in.ParentID < 0 {
			return 0, ledger.ValidationError("Некорректный родительский счёт")
		}
		parent = sql.NullInt64{Int64: *in.ParentID, Valid: *in.ParentID != 0}
	}
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 255 {
		return 0, ledger.ValidationError("Имя счёта должно содержать от 1 до 255 символов")
	}
	switch kind {
	case "ASSET", "CASH", "BANK", "LIABILITY", "INCOME", "EXPENSE", "EQUITY":
	default:
		return 0, ledger.ValidationError("Недопустимый тип счёта")
	}
	var fraction int
	if err = tx.QueryRow(`SELECT fraction FROM commodities WHERE id=?`, currency).Scan(&fraction); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ledger.ValidationError("Валюта не найдена")
		}
		return 0, err
	}
	if parent.Valid {
		if err = ValidateParent(tx, userID, id, parent.Int64); err != nil {
			return 0, err
		}
	}
	if id != 0 {
		var used, children bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM splits WHERE account_id=?), EXISTS(SELECT 1 FROM accounts WHERE parent_id=?)`, id, id).Scan(&used, &children); err != nil {
			return 0, err
		}
		if used && currency != oldCurrency {
			return 0, ledger.ValidationError("Нельзя менять валюту счёта с операциями")
		}
		if used && placeholder {
			return 0, ledger.ValidationError("Счёт с операциями нельзя сделать контейнером")
		}
		if children && oldPlaceholder && !placeholder {
			return 0, ledger.ValidationError("У счёта с дочерними счетами нельзя убрать признак контейнера")
		}
		_, err = tx.Exec(`UPDATE accounts SET name=?,account_type=?,
  commodity_scu=CASE WHEN non_std_scu=0 AND commodity_id<>? THEN ? ELSE commodity_scu END,
  commodity_id=?,parent_id=?,description=?,hidden=?,placeholder=? WHERE id=? AND user_id=?`,
			name, kind, currency, fraction, currency, parent, description, hidden, placeholder, id, userID)
	} else {
		var result sql.Result
		result, err = tx.Exec(`INSERT INTO accounts(user_id,name,account_type,commodity_id,commodity_scu,non_std_scu,parent_id,description,hidden,placeholder) VALUES(?,?,?,?,?,0,?,?,?,?)`, userID, name, kind, currency, fraction, parent, description, hidden, placeholder)
		if err == nil {
			id, err = result.LastInsertId()
		}
	}
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func Delete(db *sql.DB, userID, id int64) error {
	if id <= 0 {
		return ledger.ValidationError("Некорректный ID счёта")
	}
	tx, err := ledger.NewStore(db).BeginWrite(userID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var kind string
	if err = tx.QueryRow(`SELECT account_type FROM accounts WHERE id=? AND user_id=?`, id, userID).Scan(&kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ledger.ValidationError("Счёт не найден")
		}
		return err
	}
	if strings.EqualFold(strings.TrimSpace(kind), "ROOT") {
		return ledger.ValidationError("Системный ROOT нельзя удалить")
	}
	var used, children, root bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM splits WHERE account_id=?), EXISTS(SELECT 1 FROM accounts WHERE parent_id=?), EXISTS(SELECT 1 FROM books WHERE root_account_id=?)`, id, id, id).Scan(&used, &children, &root); err != nil {
		return err
	}
	switch {
	case used:
		return ledger.ValidationError("Нельзя удалить счёт с операциями. Скройте его в настройках счёта.")
	case children:
		return ledger.ValidationError("Сначала удалите или перенесите дочерние счета")
	case root:
		return ledger.ValidationError("Нельзя удалить корневой счёт книги")
	}
	if _, err = tx.Exec(`DELETE FROM accounts WHERE id=? AND user_id=?`, id, userID); err != nil {
		return err
	}
	return tx.Commit()
}
