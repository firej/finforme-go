package reports

import (
	"testing"
	"time"
)

func TestMonthBounds(t *testing.T) {
	now := time.Date(2024, 3, 5, 14, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		month                 time.Month
		previous, first, last string
	}{
		{time.January, "2023-12-01", "2024-01-01", "2024-01-31"},
		{time.February, "2024-01-01", "2024-02-01", "2024-02-29"},
		{time.March, "2024-02-01", "2024-03-01", "2024-03-05"},
	} {
		selected := time.Date(2024, tc.month, 15, 12, 0, 0, 0, time.UTC)
		previous, first, last := monthBounds(selected, now)
		for _, boundary := range []struct {
			got  time.Time
			want string
		}{{previous, tc.previous}, {first, tc.first}, {last, tc.last}} {
			if boundary.got.Format(time.DateTime) != boundary.want+" 00:00:00" {
				t.Errorf("%v: got %v, want %s at midnight", tc.month, boundary.got, boundary.want)
			}
		}
	}
}
