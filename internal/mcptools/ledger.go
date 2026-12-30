package mcptools

import (
	"context"
	"time"

	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (h Tools) addLedgerTools(server *mcp.Server, userID int64) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_transaction_history", Description: "История создания, изменения и удаления операций: состояния до и после, источник и ID записи для восстановления. По 50 записей; before — ID последней записи предыдущей страницы."}, func(ctx context.Context, req *mcp.CallToolRequest, in struct {
		TransactionID int64 `json:"transaction_id,omitempty"`
		Before        int64 `json:"before,omitempty"`
	}) (*mcp.CallToolResult, struct {
		History []ledger.HistoryEntry `json:"history"`
	}, error) {
		items, err := ledger.NewStore(h.DB).History(userID, in.TransactionID, in.Before)
		return nil, struct {
			History []ledger.HistoryEntry `json:"history"`
		}{items}, err
	})
	mcp.AddTool(server, &mcp.Tool{Name: "restore_transaction", Description: "Восстановить удалённую операцию по ID записи истории удаления. Повторный вызов не создаёт дубль; возвращает ID восстановленной операции."}, func(ctx context.Context, req *mcp.CallToolRequest, in struct {
		HistoryID int64 `json:"history_id"`
	}) (*mcp.CallToolResult, WriteTransactionOut, error) {
		id, err := ledger.NewStore(h.DB).Restore(userID, in.HistoryID, "mcp")
		return nil, WriteTransactionOut{ID: id, Result: "ok"}, err
	})
	mcp.AddTool(server, &mcp.Tool{Name: "reconcile_account", Description: "Сравнить остаток счёта с выпиской на конец date. expected — точная десятичная строка; задолженность со знаком минус. save=true сохраняет точку сверки только при точном совпадении; проводки не изменяются."}, func(ctx context.Context, req *mcp.CallToolRequest, in struct {
		AccountID int64  `json:"account_id"`
		Date      string `json:"date"`
		Expected  string `json:"expected"`
		Save      bool   `json:"save,omitempty"`
	}) (*mcp.CallToolResult, ledger.Reconciliation, error) {
		date, err := time.Parse("2006-01-02", in.Date)
		if err != nil {
			return nil, ledger.Reconciliation{}, ledger.ValidationError("Некорректная дата")
		}
		out, err := ledger.NewStore(h.DB).Reconcile(userID, in.AccountID, date, in.Expected, in.Save)
		return nil, out, err
	})
	mcp.AddTool(server, &mcp.Tool{Name: "mark_transaction_checked", Description: "Поставить или снять отметку проверки операции по выписке. Изменение операции автоматически снимает отметку."}, func(ctx context.Context, req *mcp.CallToolRequest, in struct {
		ID      int64 `json:"id"`
		Checked bool  `json:"checked"`
	}) (*mcp.CallToolResult, WriteTransactionOut, error) {
		err := ledger.NewStore(h.DB).SetChecked(userID, in.ID, in.Checked)
		return nil, WriteTransactionOut{ID: in.ID, Result: "ok"}, err
	})
}
