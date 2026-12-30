package ledger

import (
	"crypto/sha256"
	"fmt"
	"testing"
	"time"
)

// Independent reference for databases created before batch reconciliation.
// Even when posting dates go backwards, old hashes follow split IDs.
func TestReconciliationFingerprintsMatchLegacy(t *testing.T) {
	day := time.Date(2024, 2, 28, 0, 0, 0, 0, time.UTC)
	dates := []time.Time{day.AddDate(0, 0, 2), day.AddDate(0, 0, -1), day, day.AddDate(0, 0, 1), day, day.AddDate(0, 0, 4)}
	entries := []struct {
		when     time.Time
		num, den int64
	}{
		{day.Add(48 * time.Hour), 17, 100},
		{day.Add(24*time.Hour - time.Second), -1, 100000000},
		{day.Add(24 * time.Hour), -12, 4},
		{day.Add(120 * time.Hour), 1, 1},
		{day, 1, 100000000},
	}
	batch := NewReconciliationFingerprints(7, "BANK", "RUB", 0, dates)
	for i, p := range entries {
		if _, err := batch.Add(int64(11+i), int64(30-i), p.when, p.num, p.den); err != nil {
			t.Fatal(err)
		}
	}
	for _, date := range dates {
		old := sha256.New()
		fmt.Fprint(old, "7|BANK|RUB|0|")
		for i, p := range entries {
			if p.when.Before(date.AddDate(0, 0, 1)) {
				fmt.Fprintf(old, "%d/%d/%s/%d/%d;", 11+i, 30-i, p.when.Format("2006-01-02T15:04:05"), p.num, p.den)
			}
		}
		got, err := batch.At(date)
		if err != nil || got != fmt.Sprintf("%x", old.Sum(nil)) {
			t.Fatalf("changed fingerprint at %s: %s (%v)", date, got, err)
		}
	}
}
