package accounts

import (
	"reflect"
	"slices"
	"testing"

	"github.com/evbogdanov/finforme/internal/models"
)

func TestAccountOrdersAndTotals(t *testing.T) {
	root, other, parent, child := int64(10), int64(11), int64(6), int64(2)
	rows := []*models.Account{
		{ID: 10, AccountType: "ROOT"}, {ID: 11, AccountType: "ROOT"},
		{ID: 6, Name: "Alpha", ParentID: &root, Currency: "RUB"},
		{ID: 2, Name: "Zulu", ParentID: &parent, Currency: "RUB", Balance: 5},
		{ID: 4, Name: "Beta", ParentID: &parent, Currency: "USD", Balance: 7},
		{ID: 8, Name: "Beta", ParentID: &parent, Currency: "USD", Balance: 4, Hidden: 1},
		{ID: 1, Name: "End", ParentID: &other, Currency: "RUB"},
		{ID: 3, Name: "Nested", ParentID: &child, Currency: "RUB", Balance: 9},
	}
	ids := func(list []*models.Account) []int64 {
		var out []int64
		for _, a := range list {
			out = append(out, a.ID)
		}
		return out
	}
	for range 2 {
		flat := Flatten(rows)
		if !slices.Equal(ids(flat), []int64{6, 4, 8, 2, 3, 1}) || flat[4].Level != 2 || flat[4].DisplayName != "        Nested" {
			t.Fatal(ids(flat))
		}
		if !slices.Equal(ids(ParentChoices(flat, flat[3])), []int64{6, 4, 8, 1}) || !slices.Equal(ids(Path(flat, flat[4])), []int64{6, 2}) {
			t.Fatal("wrong parent choices or path")
		}
		tree := Tree(flat)
		if !slices.Equal(ids(tree), []int64{1, 6}) || !slices.Equal(ids(tree[1].Childs), []int64{2, 4, 8}) {
			t.Fatal(ids(tree))
		}
		if !flat[1].IsLast || flat[3].IsLast || flat[4].Level != 1 || !slices.Equal(flat[4].TreeLines, []string{"pipe", "corner"}) {
			t.Fatal(flat[4])
		}
		if got := tree[1].GetBalances(); !reflect.DeepEqual(got, []models.CurrencyBalance{{Currency: "RUB", Amount: 14}, {Currency: "USD", Amount: 11}}) {
			t.Fatal(got)
		}
		slices.Reverse(rows)
	}
}
