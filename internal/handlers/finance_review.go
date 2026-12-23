package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/gorilla/mux"
)

func (h *Handler) FinanceReview(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserID(r)
	vars := mux.Vars(r)
	id, err := strconv.ParseInt(vars["id"], 10, 64)
	action := vars["action"]
	if err != nil || id <= 0 || (action != "repair" && action != "delete") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	remove := action == "delete"
	var input []ledger.Correction
	var warning string
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Некорректная форма", 400)
			return
		}
		if !remove {
			ids, values := r.PostForm["account"], r.PostForm["value"]
			if len(ids) != len(values) || len(ids) == 0 {
				http.Error(w, "Проверьте проводки", 400)
				return
			}
			for i, raw := range ids {
				account, err := strconv.ParseInt(raw, 10, 64)
				if err != nil && raw != "" {
					http.Error(w, "Некорректный счёт", 400)
					return
				}
				input = append(input, ledger.Correction{AccountID: account, Value: strings.TrimSpace(values[i])})
			}
		}
		switch r.PostForm.Get("step") {
		case "confirm":
			err = h.ledger().Confirm(user, id, remove, input, r.PostForm.Get("confirmation"))
			if err == nil {
				target := "/finance/audit"
				if account, e := strconv.ParseInt(r.PostForm.Get("return_account"), 10, 64); e == nil && account > 0 {
					target = "/finance/account/" + strconv.FormatInt(account, 10)
				}
				http.Redirect(w, r, target, http.StatusSeeOther)
				return
			}
			var invalid ledger.ValidationError
			if !errors.As(err, &invalid) {
				http.Error(w, "Не удалось сохранить изменения. Проверьте операцию заново.", 500)
				return
			}
			warning = err.Error()
			input = nil
		case "edit":
		case "preview":
		default:
			http.Error(w, "Неизвестный шаг", 400)
			return
		}
	}
	edit := r.PostForm.Get("step") == "edit" && !remove
	submitted := input
	if edit {
		input = nil
	}
	plan, err := h.ledger().Preview(r.Context(), user, id, remove, input)
	if err != nil {
		var invalid ledger.ValidationError
		if !errors.As(err, &invalid) {
			http.Error(w, "Не удалось рассчитать изменение остатков.", 500)
			return
		}
		warning = err.Error()
	}
	if plan.Before != nil && edit && len(plan.Rows) == len(submitted) {
		plan.Rows = submitted
	}
	data := h.pageData(user, "audit")
	data["Title"] = "Проверка операции"
	data["Review"] = plan
	data["TxID"] = id
	data["Remove"] = remove
	data["Warning"] = warning
	data["CanEdit"] = !remove && plan.Invalid && len(plan.Rows) >= 2 && plan.Confirmation == ""
	data["ReturnAccount"], _ = strconv.ParseInt(r.FormValue("return_account"), 10, 64)
	h.renderTemplate(w, "finance_review.html", data)
}
