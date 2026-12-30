package handlers

import (
	"encoding/json"
	"testing"
)

func transferHistoryBackup(t *testing.T, h *Handler, from, to int64) *backupData {
	t.Helper()
	data, err := h.exportBackup(from)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var decoded backupData
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	clearFinanceForTest(t, h, to)
	if _, err := h.restoreBackup(to, &decoded, ""); err != nil {
		t.Fatal(err)
	}
	out, err := h.exportBackup(to)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFinanceBackupDeletedTransactionHistory(t *testing.T) {
	h := financeTestHandler(t)
	in := validFinanceInput()
	names := []string{"Food", "Transport"}
	var ids []int64
	for _, name := range names {
		in.Description = name
		id, err := h.saveTransaction(2, in)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.updateTransactionMetadata(2, id, in.PostDate, name+" edited", "", nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		if err := h.deleteTransaction(2, id); err != nil {
			t.Fatal(err)
		}
	}

	var deletions []transactionHistory
	for pass, from := range []int64{2, 1} {
		data := transferHistoryBackup(t, h, from, 1)
		if len(data.Transactions) != 0 || len(data.History) != 6 {
			t.Fatalf("pass %d: got %d transactions and %d events", pass, len(data.Transactions), len(data.History))
		}
		deletions = data.History[4:]
		for i, name := range names {
			d := deletions[i]
			if d.TransactionID <= 0 || d.RestoredID != 0 {
				t.Fatalf("pass %d: invalid deletion %+v", pass, d)
			}
			events, err := h.transactionHistory(1, d.TransactionID, 0)
			if err != nil || len(events) != 3 || events[0].Action != "delete" || events[1].Action != "update" || events[2].Action != "create" ||
				events[2].After.Description != name || events[0].Before.Description != name+" edited" {
				t.Fatalf("pass %d: wrong history for %s: %+v, %v", pass, name, events, err)
			}
		}
	}

	var restored []int64
	for _, d := range deletions {
		id, err := h.restoreDeletedTransaction(1, d.ID, "ui")
		if err != nil || id <= 0 || id == deletions[0].TransactionID || id == deletions[1].TransactionID {
			t.Fatalf("expected a fresh transaction, got %d, %v", id, err)
		}
		if events, err := h.transactionHistory(1, id, 0); err != nil || len(events) != 1 || events[0].Action != "restore" || events[0].After.Description != d.Before.Description {
			t.Fatalf("wrong restored history: %+v, %v", events, err)
		}
		restored = append(restored, id)
	}

	// A restored transaction can itself be deleted before the next backup.
	if err := h.deleteTransaction(1, restored[0]); err != nil {
		t.Fatal(err)
	}
	data := transferHistoryBackup(t, h, 1, 1)
	if len(data.Transactions) != 1 || len(data.History) != 9 ||
		data.History[4].RestoredID != data.History[8].TransactionID || data.History[5].RestoredID != data.Transactions[0].ID {
		t.Fatalf("lost restoration links: %+v", data.History)
	}
}

func TestFinanceBackupDeletedLegacyHistory(t *testing.T) {
	h := financeTestHandler(t)
	id, err := h.saveTransaction(2, validFinanceInput())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.deleteTransaction(2, id); err != nil {
		t.Fatal(err)
	}
	data, err := h.exportBackup(2)
	if err != nil {
		t.Fatal(err)
	}
	clearFinanceForTest(t, h, 1)
	data.Checked = []int64{id}
	if _, err := h.restoreBackup(1, data, ""); err == nil {
		t.Fatal("accepted a check mark on a deleted transaction")
	}

	// Legacy exports can have no reliable grouping key left.
	data.Checked = nil
	for i := range data.History {
		data.History[i].TransactionID = 0
	}
	if _, err := h.restoreBackup(1, data, ""); err != nil {
		t.Fatal(err)
	}
	events, err := h.transactionHistory(1, 0, 0)
	if err != nil || len(events) != 2 || events[0].TransactionID <= 0 || events[1].TransactionID <= 0 ||
		events[0].TransactionID == events[1].TransactionID || events[0].RestoredID != 0 {
		t.Fatalf("invalid legacy history: %+v, %v", events, err)
	}
	if id, err := h.restoreDeletedTransaction(1, events[0].ID, "ui"); err != nil || id <= 0 {
		t.Fatalf("cannot restore legacy deletion: %d, %v", id, err)
	}
}
