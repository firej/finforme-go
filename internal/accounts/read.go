package accounts

import (
	"database/sql"

	"github.com/evbogdanov/finforme/internal/models"
)

const accountFields = `SELECT id,name,account_type,COALESCE(commodity_id,0),commodity_scu,non_std_scu,
 parent_id,COALESCE(code,''),COALESCE(description,''),hidden,placeholder FROM accounts WHERE user_id=?`

func scanAccount(row interface{ Scan(...any) error }) (*models.Account, error) {
	var a models.Account
	err := row.Scan(&a.ID, &a.Name, &a.AccountType, &a.CommodityID, &a.CommoditySCU, &a.NonStdSCU, &a.ParentID, &a.Code, &a.Description, &a.Hidden, &a.Placeholder)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func Get(db *sql.DB, userID, id int64) (*models.Account, error) {
	return scanAccount(db.QueryRow(accountFields+" AND id=?", userID, id))
}

func List(db *sql.DB, userID int64) ([]*models.Account, error) {
	rows, err := db.Query(accountFields, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []*models.Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return Flatten(all), nil
}
