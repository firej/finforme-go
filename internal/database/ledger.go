package database

import (
	"database/sql"
	"fmt"
	"log"
)

// InitLedgerDB also runs against the isolated SQLite databases used by tests.
func InitLedgerDB(db *sql.DB, sqlite bool) error {
	id := "BIGINT PRIMARY KEY AUTO_INCREMENT"
	if sqlite {
		id = "INTEGER PRIMARY KEY AUTOINCREMENT"
	}
	// SQLite lacks ADD COLUMN IF NOT EXISTS.
	revision := `ALTER TABLE users ADD COLUMN IF NOT EXISTS ledger_revision BIGINT NOT NULL DEFAULT 0`
	if sqlite {
		var exists bool
		if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('users') WHERE name='ledger_revision')`).Scan(&exists); err != nil {
			return err
		}
		revision = `ALTER TABLE users ADD COLUMN ledger_revision INTEGER NOT NULL DEFAULT 0`
		if exists {
			revision = ""
		}
	}
	if revision != "" {
		if _, err := db.Exec(revision); err != nil {
			return fmt.Errorf("ledger revision migration: %w", err)
		}
	}
	tables := []string{
		`CREATE TABLE IF NOT EXISTS transaction_history (
   id ` + id + `, user_id BIGINT NOT NULL, transaction_id BIGINT NOT NULL,
   action VARCHAR(16) NOT NULL, source VARCHAR(16) NOT NULL, created_at DATETIME NOT NULL,
   before_json MEDIUMTEXT NOT NULL, after_json MEDIUMTEXT NOT NULL, restored_id BIGINT NOT NULL DEFAULT 0,
   FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE)`,
		`CREATE TABLE IF NOT EXISTS transaction_requests (
   user_id BIGINT NOT NULL, request_key VARCHAR(64) NOT NULL, payload_hash VARCHAR(64) NOT NULL,
   transaction_id BIGINT NOT NULL,
   PRIMARY KEY(user_id,request_key), FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE)`,
		`CREATE TABLE IF NOT EXISTS csv_import_batches (
   user_id BIGINT NOT NULL, request_key VARCHAR(64) NOT NULL, payload_hash VARCHAR(64) NOT NULL,
   saved_count INTEGER NOT NULL, created_at DATETIME NOT NULL,
   PRIMARY KEY(user_id,request_key), FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE)`,
		`CREATE TABLE IF NOT EXISTS transaction_checks (
   user_id BIGINT NOT NULL, transaction_id BIGINT NOT NULL, checked_at DATETIME NOT NULL,
   PRIMARY KEY(user_id,transaction_id), FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE,
   FOREIGN KEY(transaction_id) REFERENCES transactions(id) ON DELETE CASCADE)`,
		`CREATE TABLE IF NOT EXISTS account_reconciliations (
   id ` + id + `, user_id BIGINT NOT NULL, account_id BIGINT NOT NULL, as_of DATE NOT NULL,
   expected_num BIGINT NOT NULL, expected_denom BIGINT NOT NULL, ledger_hash VARCHAR(64) NOT NULL,
   created_at DATETIME NOT NULL,
   FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE,
   FOREIGN KEY(account_id) REFERENCES accounts(id) ON DELETE CASCADE)`,
	}
	for _, q := range tables {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("ledger migration: %w", err)
		}
	}
	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_history_user_id ON transaction_history(user_id,id)`,
		`CREATE INDEX IF NOT EXISTS idx_history_transaction ON transaction_history(user_id,transaction_id,id)`,
		`CREATE INDEX IF NOT EXISTS idx_reconciliation_account ON account_reconciliations(user_id,account_id,id)`,
	}
	for _, q := range indexes {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return ensureSingleRoot(db, sqlite)
}

func ensureSingleRoot(db *sql.DB, sqlite bool) error {
	// Older merges could leave duplicate roots. Keep those books accessible
	// for export and manual cleanup. Retry the index on the next startup.
	var duplicates bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM accounts WHERE account_type='ROOT'
		GROUP BY user_id HAVING COUNT(*) > 1)`).Scan(&duplicates); err != nil {
		return err
	}
	if duplicates {
		log.Print("Existing accounts contain multiple ROOTs per user. Deferring the unique ROOT index until cleanup.")
		return nil
	}
	if sqlite {
		_, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_one_root ON accounts(user_id) WHERE account_type='ROOT'`)
		return err
	}
	// MariaDB allows multiple NULLs in a unique key.
	if _, err := db.Exec(`ALTER TABLE accounts ADD COLUMN IF NOT EXISTS root_marker TINYINT
		GENERATED ALWAYS AS (CASE WHEN account_type='ROOT' THEN 1 ELSE NULL END) VIRTUAL`); err != nil {
		return fmt.Errorf("add ROOT marker: %w", err)
	}
	_, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_one_root ON accounts(user_id,root_marker)`)
	return err
}
