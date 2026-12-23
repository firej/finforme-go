package ledger

import (
	"testing"
)

func TestTransfer(t *testing.T) {
	from := Account{1, 1, 100000000}
	to := Account{2, 1, 100000000}
	transfer, err := NewTransfer(from, to, "90071992.54740991", "")
	if err != nil || transfer.Credit != (Posting{1, -9007199254740991, 100000000}) || transfer.Debit != (Posting{2, 9007199254740991, 100000000}) {
		t.Fatal(transfer, err)
	}
	fx := Account{3, 2, 1}
	transfer, err = NewTransfer(from, fx, "0.00000001", "7")
	if err != nil || transfer.Credit.Num != -1 || transfer.Debit != (Posting{3, 7, 1}) {
		t.Fatal(transfer, err)
	}
	for _, c := range []struct {
		to            Account
		value, target string
	}{
		{from, "1", ""}, {to, "1", "2"}, {to, "0", ""}, {to, "0.000000001", ""}, {fx, "1", ""}, {fx, "1", "0.1"}, {fx, "1", "-2"},
	} {
		if _, err := NewTransfer(from, c.to, c.value, c.target); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestBalance(t *testing.T) {
	var b Balance
	if err := b.AddImported(" RUB ", 1, 4); err != nil {
		t.Fatal(err)
	}
	if b.Validate() != ErrMissingDirection {
		t.Fatal(b.Validate())
	}
	if err := b.AddImported("rub", -25, 100); err != nil || b.Validate() != nil {
		t.Fatal(err, b.Validate())
	}
	if err := b.AddImported("RUB", 1, 3); err == nil {
		t.Fatal("rounded a third")
	}
	if err := b.Add("RUB", 1, 0); err == nil {
		t.Fatal("zero denominator")
	}
	if err := b.Add("RUB", 1, 100000000); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{1 << 62, 1 << 62, -1 << 62, -1 << 62} {
		if err := b.Add("RUB", n, 1); err != nil {
			t.Fatal(err)
		}
	}
	delta, code := b.Difference()
	if b.Validate() != ErrUnbalanced || code != "RUB" || delta.RatString() != "1/100000000" {
		t.Fatal(delta, code, b.Validate())
	}
	if err := b.Add("USD", -1, 100); err != nil || !b.Mixed() || b.Validate() != nil {
		t.Fatal(err, b.Validate())
	}
	if diff, _ := b.Difference(); diff != nil {
		t.Fatal("mixed currencies were summed")
	}
}
