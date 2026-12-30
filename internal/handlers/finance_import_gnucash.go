package handlers

import "github.com/evbogdanov/finforme/internal/gnucash"

func (h *Handler) importFromGnuCashXML(userID int64, data *gnucash.ParsedData) error {
	return gnucash.Import(h.db, userID, data)
}
