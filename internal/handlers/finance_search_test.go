package handlers

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gorilla/mux"
)

func TestGlobalSearchFields(t *testing.T) {
	h := financeTestHandler(t)
	if _, err := h.db.Exec("UPDATE accounts SET parent_id=6 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	in := validFinanceInput()
	in.Description = "Кофейня <script>alert(123)</script>"
	comment := "Чек 50%_A"
	in.Comment = &comment
	in.Tags = "УТРО,кофе"
	in.ValueText = "1250.50"
	id, err := h.saveTransaction(2, in)
	if err != nil {
		t.Fatal(err)
	}
	search := func(user int64, q string) string {
		t.Helper()
		r := authRequest("GET", "/finance/search?q="+url.QueryEscape(q), nil, authCookie(t, h, user))
		w := httptest.NewRecorder()
		h.RequireAuth(h.FinanceSearch)(w, r)
		if w.Code != 200 {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	for _, tc := range []struct {
		q       string
		account int
	}{
		{"коФЕйня", 1}, {"чек", 1}, {"50%_a", 1}, {"Утро", 1}, {"food", 2}, {"container / FOOD", 2}, {"1 250,50", 1}, {"1250.50", 1}, {"−1250,5", 1}, {"+1250.50", 2},
	} {
		html := search(2, tc.q)
		want := fmt.Sprintf(`class="book-search-title" href="/finance/account/%d?focus=%d#transaction-%d"`, tc.account, id, id)
		if strings.Count(html, `class="book-search-hit"`) != 1 || !strings.Contains(html, want) || strings.Contains(html, "<script>alert(123)") || !strings.Contains(html, "Container / Food") || !strings.Contains(html, "1250,5 RUB") {
			t.Fatalf("query %q: missing %s, incorrect amount or unescaped HTML", tc.q, want)
		}
	}
	for _, q := range []string{"", "  ", "50xxA", "1250.51", "missing"} {
		if strings.Contains(search(2, q), `class="book-search-hit"`) {
			t.Fatalf("false match for %q", q)
		}
	}
	if html := search(1, "кофейня"); strings.Contains(html, "Чек 50") || strings.Contains(html, `class="book-search-hit"`) {
		t.Fatal("data leaked")
	}
	if html := search(2, "Transport"); !strings.Contains(html, `href="/finance/account/4">Transport`) {
		t.Fatal("empty account missing")
	}
}

func TestGlobalSearchJournalLink(t *testing.T) {
	h := financeTestHandler(t)
	router := mux.NewRouter()
	router.HandleFunc("/finance/search", h.RequireAuth(h.FinanceSearch))
	router.HandleFunc("/finance/account/{id}", h.RequireAuth(h.FinanceAccountView))
	cookie := authCookie(t, h, 2)
	get := func(path string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, authRequest("GET", path, nil, cookie))
		if w.Code != status {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	in := validFinanceInput()
	var first int64
	for i := 0; i < 52; i++ {
		in.Description = fmt.Sprintf("match & %02d", i)
		id, err := h.saveTransaction(2, in)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = id
		}
	}
	path := "/finance/search?q=match%20%26"
	html := get(path, 200)
	if strings.Count(html, `class="book-search-hit"`) != 50 || !strings.Contains(html, "offset=50") || strings.Contains(html, "match &amp; 00") {
		t.Fatal("wrong first page")
	}
	html = get(path+"&offset=50", 200)
	link := fmt.Sprintf("/finance/account/1?focus=%d", first)
	if strings.Count(html, `class="book-search-hit"`) != 2 || !strings.Contains(html, fmt.Sprintf("%s#transaction-%d", link, first)) || !strings.Contains(html, "offset=0") {
		t.Fatal("wrong second page")
	}
	for _, q := range []string{"food", "100"} {
		results := get("/finance/search?q="+q+"&offset=50", 200)
		if strings.Count(results, `class="book-search-hit"`) != 2 || !strings.Contains(results, "match &amp; 00") {
			t.Fatalf("incorrect posting page for %s", q)
		}
	}
	html = get(link, 200)
	if !strings.Contains(html, fmt.Sprintf(`id="transaction-%d"`, first)) || strings.Count(html, `class="tx-row"`) != 2 {
		t.Fatal("wrong journal page")
	}
	if err := h.deleteTransaction(2, first); err != nil {
		t.Fatal(err)
	}
	get(link, 404)
	get(path+"&offset=-50", 400)
	get(path+"&offset=abc", 400)
}
