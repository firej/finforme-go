package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/evbogdanov/finforme/internal/amount"
)

type ReviewAccount struct {
	ID, Fraction         int64
	Name, Currency, Kind string
	Placeholder          bool
}

type Correction struct {
	AccountID int64
	Value     string
}

type Impact struct {
	AccountID             int64
	Name, Currency, Delta string
}

type Review struct {
	postings     []Posting
	Before       *Snapshot
	Options      []ReviewAccount
	Rows         []Correction
	Impacts      []Impact
	Confirmation string
	Invalid      bool
}

func (s Store) Preview(ctx context.Context, user, id int64, remove bool, rows []Correction) (Review, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Review{}, err
	}
	defer tx.Rollback()
	return review(tx, user, id, remove, rows)
}

// Confirm replays the preview under the same per-user lock as ordinary saves.
func (s Store) Confirm(user, id int64, remove bool, rows []Correction, confirmation string) error {
	tx, err := s.BeginWrite(user)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	plan, err := review(tx, user, id, remove, rows)
	if err != nil {
		return err
	}
	if confirmation == "" || confirmation != plan.Confirmation {
		return ValidationError("Данные изменились. Проверьте влияние на остатки заново.")
	}
	if remove {
		if err := deleteInTx(tx, user, id, "ui", plan.Before); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec("DELETE FROM splits WHERE user_id=? AND tx_id=?", user, id); err != nil {
			return err
		}
		for _, p := range plan.postings {
			if _, err := tx.Exec("INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom) VALUES(?,?,?,?,?)", user, id, p.AccountID, p.Num, p.Denom); err != nil {
				return err
			}
		}
		if err := RecordHistory(tx, user, id, "update", "ui", plan.Before); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func review(tx *sql.Tx, user, id int64, remove bool, input []Correction) (Review, error) {
	var plan Review
	// A snapshot joins only this user's accounts. Never silently omit a broken
	// reference, including a split belonging to another user that would cascade.
	var count, unreadable int
	if err := tx.QueryRow(`SELECT COUNT(*),COUNT(CASE WHEN s.value_num IS NULL OR s.value_denom IS NULL THEN 1 END)
 FROM splits s JOIN transactions t ON t.id=s.tx_id WHERE t.id=? AND t.user_id=?`, id, user).Scan(&count, &unreadable); err != nil {
		return plan, err
	}
	if unreadable != 0 {
		return plan, ValidationError("У проводки отсутствует сумма или знаменатель. Нельзя определить влияние на остатки.")
	}
	before, err := snapshotTransaction(tx, user, id)
	if err != nil {
		return plan, err
	}
	if before == nil {
		return plan, ValidationError("Операция не найдена")
	}
	if count != len(before.Splits) {
		return plan, ValidationError("Не все проводки связаны со счетами этой книги. Сначала проверьте ссылки и валюты.")
	}
	plan.Before = before
	rs, err := tx.Query(`SELECT a.id,a.name,a.account_type,a.placeholder,c.mnemonic,c.fraction
 FROM accounts a JOIN commodities c ON c.id=a.commodity_id
 WHERE a.user_id=? AND a.account_type<>'ROOT' ORDER BY a.name,a.id`, user)
	if err != nil {
		return plan, err
	}
	defer rs.Close()
	accounts := map[int64]ReviewAccount{}
	for rs.Next() {
		var a ReviewAccount
		if err := rs.Scan(&a.ID, &a.Name, &a.Kind, &a.Placeholder, &a.Currency, &a.Fraction); err != nil {
			return plan, err
		}
		accounts[a.ID] = a
		if _, err := amount.Digits(a.Fraction); err == nil && !a.Placeholder && strings.TrimSpace(a.Currency) != "" {
			plan.Options = append(plan.Options, a)
		}
	}
	if err := rs.Err(); err != nil {
		return plan, err
	}
	changes := map[int64]*big.Rat{}
	var order []int64
	change := func(account, num, denom int64, subtract bool) {
		if changes[account] == nil {
			changes[account] = new(big.Rat)
			order = append(order, account)
		}
		value := big.NewRat(num, denom)
		if subtract {
			value.Neg(value)
		}
		changes[account].Add(changes[account], value)
	}
	var original Balance
	for _, p := range before.Splits {
		a, ok := accounts[p.AccountID]
		if !ok || strings.TrimSpace(a.Currency) == "" {
			return plan, ValidationError("Не удалось определить счёт или валюту проводки")
		}
		if _, err := amount.Digits(p.Denom); err != nil {
			return plan, ValidationError("Невозможно точно показать изменение остатка. Проверьте знаменатель суммы.")
		}
		if err := original.Add(p.Currency, p.Num, p.Denom); err != nil {
			return plan, err
		}
		change(p.AccountID, p.Num, p.Denom, true)
		plan.Rows = append(plan.Rows, Correction{p.AccountID, p.Amount})
	}
	plan.Invalid = original.Validate() != nil
	if !remove {
		if !plan.Invalid {
			return plan, ValidationError("Проводки уже сбалансированы. Обновите диагностику.")
		}
		if input == nil {
			if len(plan.Rows) == 0 {
				plan.Rows = append(plan.Rows, Correction{})
			}
			var extra Correction
			if delta, _ := original.Difference(); delta != nil && delta.Sign() != 0 {
				extra.Value = decimalDelta(delta.Neg(delta))
			}
			if len(plan.Rows) == 1 && plan.Rows[0].Value == "0" {
				plan.Rows[0].Value = ""
			}
			plan.Rows = append(plan.Rows, extra)
			return plan, nil
		}
		plan.Rows = input
		if len(input) < 2 || len(input) < count || len(input) > max(2, count+1) {
			return plan, ValidationError("Проверьте число проводок")
		}
		var balance Balance
		distinct := map[int64]bool{}
		for i, row := range input {
			if i >= max(count, 2) && row.AccountID == 0 && row.Value == "" {
				continue
			}
			a, ok := accounts[row.AccountID]
			if !ok || a.Placeholder {
				return plan, ValidationError("Выберите доступный счёт для каждой проводки")
			}
			n, err := amount.Parse(strings.ReplaceAll(row.Value, ",", "."), a.Fraction)
			if err != nil {
				return plan, ValidationError(fmt.Sprintf("Проводка %d. %s", i+1, err))
			}
			if n == 0 {
				return plan, ValidationError("Сумма проводки должна отличаться от нуля")
			}
			if err := balance.Add(a.Currency, n, a.Fraction); err != nil {
				return plan, ValidationError(err.Error())
			}
			distinct[a.ID] = true
			plan.postings = append(plan.postings, Posting{a.ID, n, a.Fraction})
			change(a.ID, n, a.Fraction, false)
		}
		if len(distinct) < 2 {
			return plan, ValidationError("Выберите разные счета списания и зачисления")
		}
		if err := balance.Validate(); err != nil {
			return plan, ValidationError(err.Error())
		}
	}
	for _, key := range order {
		a := accounts[key]
		d := changes[key]
		if a.Kind == "INCOME" {
			d.Neg(d)
		}
		delta := decimalDelta(d)
		if d.Sign() > 0 {
			delta = "+" + delta
		}
		plan.Impacts = append(plan.Impacts, Impact{key, a.Name, a.Currency, delta})
	}
	payload, err := json.Marshal([]any{user, id, remove, before, plan.postings, plan.Impacts})
	if err != nil {
		return plan, err
	}
	plan.Confirmation = fmt.Sprintf("%x", sha256.Sum256(payload))
	return plan, nil
}

func decimalDelta(r *big.Rat) string {
	return strings.TrimRight(strings.TrimRight(r.FloatString(8), "0"), ".")
}
