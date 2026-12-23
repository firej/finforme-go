package handlers

import (
	"net/http"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
)

// Use the wall-clock calendar date, just like stored DATETIME values. A string
// boundary avoids converting the application server's midnight to another zone.
func nextDayBoundary(day time.Time) string {
	return ledger.EndOfDay(day)
}

func optionalFormTime(r *http.Request) *string {
	if !r.PostForm.Has("post_time") {
		return nil
	}
	value := r.PostForm.Get("post_time")
	return &value
}
