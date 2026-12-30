package ledger

import "time"

// ListFilter — фильтры списка транзакций
type ListFilter struct {
	ID        int64
	AccountID int64     // 0 — все счета
	From      time.Time // zero — без нижней границы
	To        time.Time // zero — без верхней границы (дата включительно)
	Tag       string
	Search    string
	Limit     int // по умолчанию 50, максимум 500
	Offset    int
}
