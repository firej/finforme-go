package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/evbogdanov/finforme/internal/amount"
	"github.com/evbogdanov/finforme/internal/ledger"
)

type searchAccount struct {
	ID             int64
	Path, Currency string
}

type searchLine struct {
	searchAccount
	Amount string
}

type searchResult struct {
	ledger.SearchHit
	Lines []searchLine
}

func (h *Handler) FinanceSearch(w http.ResponseWriter, r *http.Request) {
	userID, _ := h.getUserID(r)
	params := r.URL.Query()
	query := strings.TrimSpace(params.Get("q"))
	offset := 0
	if params.Has("offset") {
		var err error
		offset, err = strconv.Atoi(params.Get("offset"))
		if err != nil || offset < 0 || offset%ledger.PageSize != 0 {
			http.Error(w, "Некорректная страница", http.StatusBadRequest)
			return
		}
	}
	needle := strings.ToLower(query)
	if len(query) > 1000 || len(needle) > 1000 {
		http.Error(w, "Слишком длинный запрос", http.StatusBadRequest)
		return
	}
	list, err := h.getAccountsWithBalance(userID)
	if err != nil {
		http.Error(w, "Не удалось загрузить счета", http.StatusInternalServerError)
		return
	}

	// Flatten supplies parents first, so each path can reuse its parent.
	byID := make(map[int64]searchAccount, len(list))
	var accounts []searchAccount
	matched := make(map[int64]bool)
	for _, a := range list {
		path := a.Name
		if a.ParentID != nil {
			if parent, ok := byID[*a.ParentID]; ok {
				path = parent.Path + " / " + a.Name
			}
		}
		entry := searchAccount{ID: a.ID, Path: path, Currency: a.Currency}
		byID[a.ID] = entry
		if needle != "" && strings.Contains(strings.ToLower(path), needle) {
			matched[a.ID] = true
			accounts = append(accounts, entry)
		}
	}
	page, err := h.ledger().Search(r.Context(), userID, query, matched, offset)
	if err != nil {
		http.Error(w, "Не удалось выполнить поиск", http.StatusInternalServerError)
		return
	}
	results := make([]searchResult, 0, len(page.Hits))
	for _, hit := range page.Hits {
		result := searchResult{SearchHit: hit}
		for _, p := range hit.Postings {
			account, ok := byID[p.AccountID]
			if !ok {
				account = searchAccount{ID: p.AccountID, Path: "Счёт № " + strconv.FormatInt(p.AccountID, 10)}
			}
			text := amount.Decimal(p.Num, p.Denom)
			text = strings.Replace(text, ".", ",", 1)
			if p.Num > 0 {
				text = "+" + text
			}
			result.Lines = append(result.Lines, searchLine{account, text})
		}
		results = append(results, result)
	}
	data := h.pageDataWithAccounts(userID, "search", list)
	data["Title"] = "Поиск по всем счетам"
	data["Query"] = query
	data["FoundAccounts"] = accounts
	data["Results"] = results
	if offset > 0 {
		data["Previous"] = offset - ledger.PageSize
		data["HasPrevious"] = true
	}
	if page.HasMore {
		data["Next"] = offset + ledger.PageSize
	}
	data["First"] = offset + 1
	data["Last"] = offset + len(results)
	h.renderTemplate(w, "finance_search.html", data)
}
