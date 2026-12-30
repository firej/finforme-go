package handlers

import (
	"bytes"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/evbogdanov/finforme/internal/accounts"
	"github.com/evbogdanov/finforme/internal/backup"
	"github.com/evbogdanov/finforme/internal/csvimport"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/reports"
	"github.com/gorilla/mux"
)

// Use MariaDB's virtual sequence tables in the disposable test database.
// One bank account sees every posting pair. The dates span 36 full months.
func seedLargeBook(b *testing.B, db *sql.DB) {
	b.Helper()
	exec := func(q string, args ...any) {
		if _, err := db.Exec(q, args...); err != nil {
			b.Fatal(err)
		}
	}
	exec(`INSERT INTO accounts(id,user_id,name,account_type,commodity_id,commodity_scu,non_std_scu)
 VALUES(1,2,'Bank','BANK',1,100,0)`)
	var parent any
	for id := 2; id <= 33; id++ {
		exec(`INSERT INTO accounts(id,user_id,name,account_type,commodity_id,commodity_scu,non_std_scu,parent_id,placeholder)
 VALUES (?,2,?,'EXPENSE',1,100,0,?,1)`, id, fmt.Sprintf("Group %02d", id), parent)
		parent = id
	}
	exec(`INSERT INTO accounts(id,user_id,name,account_type,commodity_id,commodity_scu,non_std_scu,parent_id)
 SELECT 33+seq,2,CONCAT('Category ',seq),'EXPENSE',1,100,0,33 FROM seq_1_to_1000`)
	exec(`INSERT INTO transactions(id,user_id,post_date,enter_date,description,tags)
 SELECT seq,2,DATE_ADD('2023-01-01',INTERVAL ((seq-1)*1096 DIV 100000) DAY),
 '2026-01-01',CONCAT('Purchase ',seq),IF(seq%100=0,'review','') FROM seq_1_to_100000`)
	exec(`INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom)
 SELECT 2,seq,1,-100,100 FROM seq_1_to_100000`)
	exec(`INSERT INTO splits(user_id,tx_id,account_id,value_num,value_denom)
 SELECT 2,seq,34+(seq-1)%1000,100,100 FROM seq_1_to_100000`)
}

func seedMonthlyChecks(b *testing.B, store ledger.Store, start time.Time) {
	b.Helper()
	for m := 1; m <= 36; m++ {
		end := start.AddDate(0, m, 0)
		days := int(end.Sub(start) / (24 * time.Hour))
		count := (days*100000 + 1095) / 1096
		if _, err := store.Reconcile(2, 1, end.AddDate(0, 0, -1), fmt.Sprint(-count), true); err != nil {
			b.Fatal(err)
		}
	}
}

// Count executed application statements on one connection. Exclude preparation,
// transaction boundaries and the SHOW SESSION STATUS probes themselves.
func sessionCounts(b *testing.B, db *sql.DB) (int64, int64) {
	b.Helper()
	rows, err := db.Query(`SHOW SESSION STATUS WHERE Variable_name IN
 ('Com_select','Com_update','Com_insert','Com_delete','Rows_read')`)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	var total, read int64
	var counters int
	for rows.Next() {
		var name string
		var value int64
		if err := rows.Scan(&name, &value); err != nil {
			b.Fatal(err)
		}
		if name == "Rows_read" {
			read = value
		} else {
			total += value
		}
		counters++
	}
	if err := rows.Err(); err != nil {
		b.Fatal(err)
	}
	if counters != 5 {
		b.Fatalf("expected five MariaDB counters, got %d", counters)
	}
	return total, read
}

func BenchmarkFinance100k(b *testing.B) {
	if os.Getenv("FINFORME_TEST_MYSQL_DSN") == "" {
		b.Skip("requires disposable MariaDB via FINFORME_TEST_MYSQL_DSN")
	}
	h := authTestHandler(b)
	db := h.db
	db.SetMaxOpenConns(1)
	seedLargeBook(b, db)
	store := ledger.NewStore(db)
	start := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(3, 0, -1)
	run := func(name string, work func(*testing.B)) {
		b.Run(name, func(b *testing.B) {
			before, readBefore := sessionCounts(b, db)
			b.ReportAllocs()
			var fastest, slowest time.Duration
			for b.Loop() {
				start := time.Now()
				work(b)
				elapsed := time.Since(start)
				if fastest == 0 || elapsed < fastest {
					fastest = elapsed
				}
				slowest = max(slowest, elapsed)
			}
			b.ReportMetric(float64(fastest)/float64(time.Millisecond), "min-ms")
			b.ReportMetric(float64(slowest)/float64(time.Millisecond), "max-ms")
			after, readAfter := sessionCounts(b, db)
			b.ReportMetric(float64(readAfter-readBefore)/float64(b.N), "rows-read/op")
			delta := after - before
			if delta < 0 || delta%int64(b.N) != 0 {
				b.Fatalf("unstable SQL count: %d for %d runs", delta, b.N)
			}
			b.ReportMetric(float64(delta)/float64(b.N), "SQL/op")
		})
	}
	var input []csvimport.Row
	for id := 90001; id <= 100000; id++ {
		day := start.AddDate(0, 0, (id-1)*1096/100000)
		input = append(input, csvimport.Row{Date: day.Format(time.DateOnly), AmountExact: "-1", Description: fmt.Sprintf("Purchase %d", id)})
	}
	preview := func(prefix string) {
		for _, n := range []int{100, 10000} {
			run(fmt.Sprintf("%s%d", prefix, n), func(b *testing.B) {
				r, err := csvimport.Preview(b.Context(), db, 2, csvimport.PreviewRequest{SourceAccountID: 1, Rows: input[:n]})
				if err != nil {
					b.Fatal(err)
				}
				if len(r.Items) != n {
					b.Fatal("incomplete CSV preview")
				}
				for i, item := range r.Items {
					if !item.IsDuplicate || item.ExistingTxID != int64(90001+i) || item.OtherAccountID != int64(34+i%1000) || item.Error != "" || item.PossibleDuplicate {
						b.Fatalf("unexpected CSV match for row %d", i)
					}
				}
			})
		}
	}
	preview("CSVFresh")
	// Avoid measuring plans based on empty tables immediately after bulk load.
	if _, err := db.Exec("ANALYZE TABLE transactions, splits, accounts"); err != nil {
		b.Fatal(err)
	}
	export := func(count int) {
		run(fmt.Sprintf("Export%d", count), func(b *testing.B) {
			data, err := backup.Export(db, 2)
			if err != nil {
				b.Fatal(err)
			}
			if len(data.Transactions) != 100000 || len(data.Reconciliations) != count {
				b.Fatal("incomplete export")
			}
			for _, r := range data.Reconciliations {
				if r.Stale {
					b.Fatal("unchanged reconciliation marked stale")
				}
			}
		})
	}
	export(0)
	seedMonthlyChecks(b, store, start)
	export(36)
	cookie := authCookie(b, h, 2)
	run("AccountHTML", func(b *testing.B) {
		r := authRequest("GET", "/finance/account/1", nil, cookie)
		w := httptest.NewRecorder()
		cold := *h
		cold.book = ledger.NewStore(db)
		cold.FinanceAccountView(w, mux.SetURLVars(r, map[string]string{"id": "1"}))
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`id="transaction-100000"`)) || bytes.Count(w.Body.Bytes(), []byte(`class="tx-row"`)) != 50 {
			b.Fatalf("incomplete account page, status %d", w.Code)
		}
	})
	for _, tc := range []struct {
		name   string
		filter ledger.PageFilter
		total  int
		first  int64
	}{
		{"Page", ledger.PageFilter{}, 100000, 100000},
		{"Search", ledger.PageFilter{Search: "review"}, 1000, 100000},
		{"Focus", ledger.PageFilter{Focus: 50001, Sort: "asc"}, 100000, 50001},
	} {
		run(tc.name, func(b *testing.B) {
			p, err := ledger.NewStore(db).AccountPage(b.Context(), 2, 1, tc.filter)
			if err != nil {
				b.Fatal(err)
			}
			if p.Total != tc.total || len(p.Rows) != 50 || p.Rows[0].ID != tc.first || p.Rows[0].Balance != -float64(tc.first) || p.Expense != float64(tc.total) {
				b.Fatalf("unexpected page: %+v", p.PageStats)
			}
		})
	}
	// A user has already opened the journal. Alternate pages so the
	// benchmark cannot be satisfied by caching a single rendered response.
	for _, tc := range []struct {
		name                  string
		filter                ledger.PageFilter
		total, stride, offset int
	}{
		{"Turn", ledger.PageFilter{}, 100000, 1, 50},
		{"TurnDeep", ledger.PageFilter{Sort: "asc"}, 100000, 1, 90000},
		{"TurnSearch", ledger.PageFilter{Search: "review"}, 1000, 100, 500},
	} {
		journal := ledger.NewStore(db)
		if _, err := journal.AccountPage(b.Context(), 2, 1, tc.filter); err != nil {
			b.Fatal(err)
		}
		offset := tc.offset
		run(tc.name, func(b *testing.B) {
			f := tc.filter
			f.Offset = offset
			p, err := journal.AccountPage(b.Context(), 2, 1, f)
			if err != nil {
				b.Fatal(err)
			}
			if p.Total != tc.total || len(p.Rows) != 50 || p.Offset != offset || p.Expense != float64(tc.total) {
				b.Fatalf("unexpected page: %+v", p.PageStats)
			}
			for i, row := range p.Rows {
				want := 100000 - (offset+i)*tc.stride
				if f.Sort == "asc" {
					want = offset + i + 1
				}
				if row.ID != int64(want) || row.Balance != -float64(want) {
					b.Fatalf("unexpected row %d: %+v", i, row)
				}
			}
			if offset == tc.offset {
				offset -= ledger.PageSize
			} else {
				offset = tc.offset
			}
		})
	}
	list, err := store.Accounts(2, end)
	if err != nil {
		b.Fatal(err)
	}
	run("Tree", func(b *testing.B) {
		roots := accounts.Tree(accounts.Flatten(list))
		if len(roots) != 2 || roots[1].GetBalances()[0].Amount != 100000 {
			b.Fatal("unexpected tree total")
		}
	})
	run("Accounts", func(b *testing.B) {
		rows, err := store.Accounts(2, end)
		if err != nil || len(rows) != 1033 {
			b.Fatalf("accounts: %d, %v", len(rows), err)
		}
	})
	run("Report", func(b *testing.B) {
		r, err := reports.Period(db, 2, start, end)
		if err != nil {
			b.Fatal(err)
		}
		if len(r.Expense) != 1000 || len(r.Totals) != 1 || r.Totals[0].TotalExpense != 100000 {
			b.Fatal("unexpected report")
		}
	})
	preview("CSV")
	run("LatestReconciliation", func(b *testing.B) {
		r, err := store.LatestReconciliation(2, 1)
		if err != nil || r == nil || !r.Matches || r.Stale {
			b.Fatalf("reconciliation: %+v, %v", r, err)
		}
	})

	run("GlobalSearch", func(b *testing.B) {
		p, err := store.Search(b.Context(), 2, "Purchase 100000", nil, 0)
		if err != nil || p.HasMore || len(p.Hits) != 1 || p.Hits[0].ID != 100000 || len(p.Hits[0].Postings) != 2 {
			b.Fatalf("global search: %+v %v", p, err)
		}
	})

	// Save last: these scenarios commit to this benchmark's disposable book.
	for _, n := range []int{100, 10000} {
		items := make([]csvimport.SaveItem, n)
		for i, row := range input[:n] {
			items[i] = csvimport.SaveItem{Date: row.Date, AmountExact: row.AmountExact, Description: row.Description, OtherAccountID: int64(34 + i%1000)}
		}
		attempt := 0
		run(fmt.Sprintf("CSVSave%d", n), func(b *testing.B) {
			attempt++
			req := csvimport.SaveRequest{RequestID: fmt.Sprintf("bench-%d-%d", n, attempt), SourceAccountID: 1, Items: items}
			result, err := csvimport.Save(db, 2, req)
			if err != nil {
				b.Fatal(err)
			}
			if result.AlreadyImported || result.Saved != n {
				b.Fatalf("incomplete CSV save: %+v", result)
			}
		})
	}
}
