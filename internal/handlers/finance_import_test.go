package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/evbogdanov/finforme/internal/database"
)

func clearFinanceForTest(t *testing.T, h *Handler, userID int64) {
	t.Helper()
	w := httptest.NewRecorder()
	h.APIDataDelete(w, authRequest("DELETE", "/api/v1/finance/delete", nil, authCookie(t, h, userID)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"result":"ok"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestFinanceBookImportRequiresManualClear(t *testing.T) {
	h := financeTestHandler(t)
	cookie := authCookie(t, h, 2)
	data, err := h.exportBackup(2)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	settings := func(blocked bool) {
		t.Helper()
		w := httptest.NewRecorder()
		h.FinanceSettings(w, authRequest("GET", "/finance/settings", nil, cookie))
		body := w.Body.String()
		if w.Code != 200 || strings.Contains(body, "restoreMode") || strings.Contains(body, `id="restoreForm"`) == blocked || strings.Contains(body, `id="importForm"`) == blocked || strings.Contains(body, `hx-delete="/api/v1/finance/delete"`) != blocked || !strings.Contains(body, "/finance/import/csv") {
			t.Fatalf("unexpected settings state, blocked=%t: %d", blocked, w.Code)
		}
	}
	settings(true)
	for _, mode := range []string{"", "merge", "replace", "empty"} {
		if _, err := h.restoreBackup(2, data, mode); err != errFinanceNotEmpty {
			t.Fatalf("mode %q: %v", mode, err)
		}
	}
	if err := h.importFromGnuCashXML(2, importFixture()); err != errFinanceNotEmpty {
		t.Fatal(err)
	}
	for path, handler := range map[string]http.HandlerFunc{
		"/finance/import/json?mode=replace":      h.APIImportJSON,
		"/finance/welcome/importjson?mode=merge": h.APIImportJSON,
		"/finance/welcome/import":                h.APIImportGnuCash,
		"/finance/welcome/importxml":             h.APIImportGnuCashXML,
	} {
		r := httptest.NewRequest("POST", "/api/v1"+path, strings.NewReader(string(raw)))
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != 409 || !strings.Contains(w.Body.String(), errFinanceNotEmpty.Error()) {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	if _, err := h.saveTransaction(2, validFinanceInput()); err != nil {
		t.Fatal("original accounts changed", err)
	}
	clearFinanceForTest(t, h, 2)
	settings(false)
	if err := h.importFromGnuCashXML(2, importFixture()); err != nil {
		t.Fatal(err)
	}
	clearFinanceForTest(t, h, 2)
	if err := h.importFromGnuCashXML(2, importFixture()); err != nil {
		t.Fatal("same book after manual deletion", err)
	}
	clearFinanceForTest(t, h, 2)
	r := httptest.NewRequest("POST", "/api/v1/finance/import/json", strings.NewReader(string(raw)))
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.APIImportJSON(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	settings(true)
	if _, err := h.getAccountByID(1, 5); err != nil {
		t.Fatal("another user's account changed", err)
	}
}

func TestFinanceBookImportConcurrentFormats(t *testing.T) {
	h := financeTestHandler(t)
	data, err := h.exportBackup(2)
	if err != nil {
		t.Fatal(err)
	}
	clearFinanceForTest(t, h, 2)
	start := make(chan struct{})
	done := make(chan error, 2)
	go func() { <-start; _, err := h.restoreBackup(2, data, "replace"); done <- err }()
	go func() { <-start; done <- h.importFromGnuCashXML(2, importFixture()) }()
	close(start)
	a, b := <-done, <-done
	if !(a == nil && b == errFinanceNotEmpty || b == nil && a == errFinanceNotEmpty) {
		t.Fatal(a, b)
	}
}

func TestFinanceSingleRoot(t *testing.T) {
	h := financeTestHandler(t)
	clearFinanceForTest(t, h, 2)
	data := importFixture()
	root := data.Accounts[2]
	root.GUID = "second"
	data.Accounts = append(data.Accounts, root)
	if err := h.importFromGnuCashXML(2, data); err != errMultipleRoots {
		t.Fatal(err)
	}
	b := &backupData{Accounts: []backupAccount{
		{ID: 1, Name: "Root", AccountType: "ROOT", Currency: "RUB"},
		{ID: 2, Name: "Root 2", AccountType: "ROOT", Currency: "RUB"},
	}}
	if _, err := h.restoreBackup(2, b, ""); err != errMultipleRoots {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.APIAccountSave(w, authRequest("POST", "/api/v1/finance/account/save", url.Values{"account_name": {"Root"}, "account_type": {"ROOT"}, "commodity_id": {"1"}}, authCookie(t, h, 2)))
	if w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := h.importFromGnuCashXML(2, importFixture()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec(`INSERT INTO accounts(user_id,name,account_type,commodity_id,commodity_scu,non_std_scu) VALUES(2,'Second','ROOT',1,100,0)`); err == nil {
		t.Fatal("database accepted a second ROOT")
	}
}

func TestFinanceLegacyRoots(t *testing.T) {
	h := financeTestHandler(t)
	sqlite := os.Getenv("FINFORME_TEST_MYSQL_DSN") == ""
	drop := "DROP INDEX idx_accounts_one_root"
	if !sqlite {
		drop += " ON accounts"
	}
	// Reproduce a pre-migration merged book on the disposable test database.
	for _, q := range []string{
		drop,
		"UPDATE accounts SET account_type='ROOT' WHERE id IN (1, 3)",
		"UPDATE accounts SET parent_id=1 WHERE id=2",
		"UPDATE accounts SET parent_id=3 WHERE id=4",
	} {
		if _, err := h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.InitLedgerDB(h.db, sqlite); err != nil {
		t.Fatal(err)
	}
	accounts, err := h.accountsWithBalances(2)
	if err != nil || len(accounts) != 3 {
		t.Fatalf("legacy branches: %+v, %v", accounts, err)
	}
	w := httptest.NewRecorder()
	h.FinanceSettings(w, authRequest("GET", "/finance/settings", nil, authCookie(t, h, 2)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Копию с несколькими ROOT нельзя восстановить") {
		t.Fatal("missing legacy backup warning")
	}
	clearFinanceForTest(t, h, 2)
	if err := database.InitLedgerDB(h.db, sqlite); err != nil {
		t.Fatal(err)
	}
	if err := h.importFromGnuCashXML(2, importFixture()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec(`INSERT INTO accounts(user_id,name,account_type,commodity_id,commodity_scu,non_std_scu) VALUES(2,'Second','ROOT',1,100,0)`); err == nil {
		t.Fatal("index missing after cleanup")
	}
}

func TestFinanceResidualImportHistory(t *testing.T) {
	h := financeTestHandler(t)
	clearFinanceForTest(t, h, 2)
	if _, err := h.db.Exec(`INSERT INTO gnucash_import_ids(user_id,entity_kind,source_id) VALUES(2,'account','prior')`); err != nil {
		t.Fatal(err)
	}
	if err := h.importFromGnuCashXML(2, importFixture()); err != errFinanceNotEmpty {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.FinanceIndex(w, authRequest("GET", "/finance/", nil, authCookie(t, h, 2)))
	if w.Code != 200 || strings.Contains(w.Body.String(), `id="gnucashFile"`) || !strings.Contains(w.Body.String(), "/finance/settings#backup") {
		t.Fatal("welcome page offered import despite residual history", w.Code)
	}
	clearFinanceForTest(t, h, 2)
	if err := h.importFromGnuCashXML(2, importFixture()); err != nil {
		t.Fatal(err)
	}
}
