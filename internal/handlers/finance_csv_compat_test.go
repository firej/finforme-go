package handlers

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// This is the serialized payload used by the original handler, independent of
// the current Go struct definitions. A retry must reuse its saved batch.
func TestCSVLegacyBatchRetry(t *testing.T) {
	h := financeTestHandler(t)
	const payload = `{"source_account_id":1,"items":[{"amount_exact":"-1.25","currency":"RUB","date":"2026-09-05","amount":-1.25,"description":"Food","other_account_id":2}]}`
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	for _, requestID := range []string{"", "old-client"} {
		key, body := hash, payload
		if requestID != "" {
			key = fmt.Sprintf("%x", sha256.Sum256([]byte(requestID)))
			body = `{"request_id":"old-client",` + payload[1:]
		}
		if _, err := h.db.Exec(`INSERT INTO csv_import_batches(user_id,request_key,payload_hash,saved_count,created_at) VALUES(2,?,?,1,?)`, key, hash, time.Now()); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/api/v1/finance/import/csv/save", strings.NewReader(body))
		r.AddCookie(authCookie(t, h, 2))
		w := httptest.NewRecorder()
		h.APIImportCSVSave(w, r)
		var result struct {
			Result          string `json:"result"`
			Saved           int    `json:"saved"`
			AlreadyImported bool   `json:"already_imported"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Result != "ok" || result.Saved != 1 || !result.AlreadyImported {
			t.Fatalf("request_id=%q: %d %s", requestID, w.Code, w.Body.String())
		}
	}
	var count int
	if err := h.db.QueryRow("SELECT COUNT(*) FROM transactions WHERE user_id=2").Scan(&count); err != nil || count != 0 {
		t.Fatalf("replayed batch: count=%d, err=%v", count, err)
	}
}
