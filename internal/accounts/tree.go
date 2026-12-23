// Package accounts owns the account hierarchy and the rules for editing a book.
package accounts

import (
	"cmp"
	"slices"
	"strings"

	"github.com/evbogdanov/finforme/internal/models"
)

type index struct {
	byID     map[int64]*models.Account
	children map[int64][]*models.Account
}

func group(rows []*models.Account) index {
	x := index{make(map[int64]*models.Account, len(rows)), make(map[int64][]*models.Account)}
	for _, a := range rows {
		x.byID[a.ID] = a
		if a.ParentID != nil && a.AccountType != models.AccountTypeRoot {
			x.children[*a.ParentID] = append(x.children[*a.ParentID], a)
		}
	}
	return x
}

// Flatten orders siblings by name for selectors and list APIs. System roots
// are omitted, including in old books containing more than one ROOT.
func Flatten(rows []*models.Account) []*models.Account {
	x := group(rows)
	var roots []*models.Account
	for _, a := range rows {
		if a.AccountType == models.AccountTypeRoot {
			continue
		}
		if a.ParentID != nil {
			parent := x.byID[*a.ParentID]
			if parent == nil || parent.AccountType != models.AccountTypeRoot {
				continue
			}
		}
		roots = append(roots, a)
	}
	out := make([]*models.Account, 0, len(rows))
	var walk func([]*models.Account, int)
	walk = func(siblings []*models.Account, level int) {
		if len(siblings) == 0 {
			return
		}
		slices.SortFunc(siblings, func(a, b *models.Account) int {
			if c := strings.Compare(a.Name, b.Name); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
		indent := strings.Repeat("    ", level)
		for _, a := range siblings {
			a.Level = level
			a.DisplayName = indent + a.Name
			out = append(out, a)
			walk(x.children[a.ID], level+1)
		}
	}
	walk(roots, 0)
	return out
}

// Tree links the supplied accounts in ID order. Hidden children participate
// in totals but never determine the last visible branch.
func Tree(rows []*models.Account) []*models.Account {
	x := group(rows)
	roots := make([]*models.Account, 0)
	for _, a := range rows {
		a.Childs = nil
		a.TreeLines = nil
		a.IsLast = false
		if a.ParentID == nil || a.AccountType == models.AccountTypeRoot || x.byID[*a.ParentID] == nil {
			roots = append(roots, a)
		}
	}
	byID := func(a, b *models.Account) int { return cmp.Compare(a.ID, b.ID) }
	slices.SortFunc(roots, byID)
	var link func(*models.Account, []string)
	link = func(parent *models.Account, lines []string) {
		children := x.children[parent.ID]
		slices.SortFunc(children, byID)
		parent.Childs = children
		last := -1
		for i, c := range children {
			if c.Hidden == 0 {
				last = i
			}
		}
		for i, c := range children {
			if c.Hidden != 0 {
				link(c, lines)
				continue
			}
			c.Level = len(lines)
			c.IsLast = i == last
			branch, continuation := "tee", "pipe"
			if c.IsLast {
				branch, continuation = "corner", "blank"
			}
			c.TreeLines = append(slices.Clone(lines), branch)
			link(c, append(lines, continuation))
		}
	}
	for _, root := range roots {
		link(root, nil)
	}
	return roots
}

// Path lists ancestors from the top of the book, excluding the account itself.
func Path(rows []*models.Account, a *models.Account) []*models.Account {
	x := group(rows)
	seen := map[int64]bool{a.ID: true}
	var path []*models.Account
	for a.ParentID != nil {
		a = x.byID[*a.ParentID]
		if a == nil || seen[a.ID] || a.AccountType == models.AccountTypeRoot {
			break
		}
		seen[a.ID] = true
		path = append(path, a)
	}
	slices.Reverse(path)
	return path
}

func ParentChoices(rows []*models.Account, edited *models.Account) []*models.Account {
	excluded := map[int64]bool{}
	var stack []*models.Account
	var x index
	if edited != nil {
		stack = append(stack, edited)
		x = group(rows)
	}
	for len(stack) > 0 {
		a := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if excluded[a.ID] {
			continue
		}
		excluded[a.ID] = true
		stack = append(stack, x.children[a.ID]...)
	}
	out := make([]*models.Account, 0, len(rows))
	for _, a := range rows {
		if a.AccountType != models.AccountTypeRoot && !excluded[a.ID] {
			out = append(out, a)
		}
	}
	return out
}
