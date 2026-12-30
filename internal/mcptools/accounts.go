package mcptools

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/evbogdanov/finforme/internal/accounts"
	"github.com/evbogdanov/finforme/internal/ledger"
	"github.com/evbogdanov/finforme/internal/models"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type accountIDIn struct {
	ID int64 `json:"id" jsonschema:"ID существующего счёта"`
}

type createAccountIn struct {
	Name        string `json:"name"`
	AccountType string `json:"account_type" jsonschema:"ASSET, CASH, BANK, LIABILITY, INCOME, EXPENSE или EQUITY"`
	CommodityID int64  `json:"commodity_id" jsonschema:"ID валюты из list_commodities"`
	ParentID    int64  `json:"parent_id,omitempty" jsonschema:"ID родительского счёта; 0 — без родителя"`
	Description string `json:"description,omitempty"`
	Hidden      bool   `json:"hidden,omitempty"`
	Placeholder bool   `json:"placeholder,omitempty" jsonschema:"контейнер для дочерних счетов, без операций"`
}

type UpdateAccountIn struct {
	ID          int64   `json:"id"`
	Name        *string `json:"name,omitempty"`
	AccountType *string `json:"account_type,omitempty"`
	CommodityID *int64  `json:"commodity_id,omitempty"`
	ParentID    *int64  `json:"parent_id,omitempty" jsonschema:"0 — убрать родителя; пропущенное поле сохраняет родителя"`
	Description *string `json:"description,omitempty"`
	Hidden      *bool   `json:"hidden,omitempty" jsonschema:"true — скрыть, false — показать"`
	Placeholder *bool   `json:"placeholder,omitempty"`
}

func (h Tools) addAccountTools(server *mcp.Server, userID int64) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_commodities", Description: "Доступные валюты и их ID для создания и редактирования счетов."},
		func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, any, error) {
			items, err := h.Commodities()
			return nil, map[string]any{"commodities": items}, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_account", Description: "Параметры счёта, включая parent_id, commodity_id, описание и признаки скрытого/контейнерного счёта."},
		func(ctx context.Context, req *mcp.CallToolRequest, in accountIDIn) (*mcp.CallToolResult, any, error) {
			a, err := accounts.Get(h.DB, userID, in.ID)
			if errors.Is(err, sql.ErrNoRows) {
				err = ledger.ValidationError("Счёт не найден")
			}
			return nil, a, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "create_account", Description: "Создать счёт или категорию доходов/расходов. Сначала получите commodity_id через list_commodities. Родителем может быть обычный или контейнерный счёт. Начальный баланс задаётся отдельной транзакцией."},
		func(ctx context.Context, req *mcp.CallToolRequest, in createAccountIn) (*mcp.CallToolResult, any, error) {
			id, err := h.MutateAccount(userID, 0, UpdateAccountIn{Name: &in.Name, AccountType: &in.AccountType, CommodityID: &in.CommodityID, ParentID: &in.ParentID, Description: &in.Description, Hidden: &in.Hidden, Placeholder: &in.Placeholder})
			return nil, map[string]any{"id": id}, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "update_account", Description: "Частично изменить счёт: имя, описание, тип, валюту, родителя, hidden или placeholder. Пропущенные поля сохраняются. Валюту счёта с операциями менять нельзя. Системный ROOT менять нельзя."},
		func(ctx context.Context, req *mcp.CallToolRequest, in UpdateAccountIn) (*mcp.CallToolResult, any, error) {
			if in.ID <= 0 {
				return nil, nil, ledger.ValidationError("Укажите ID счёта")
			}
			id, err := h.MutateAccount(userID, in.ID, in)
			return nil, map[string]any{"id": id}, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "delete_account", Description: "Необратимо удалить пустой счёт без операций и дочерних счетов. Для счёта с историей используйте update_account с hidden=true. Системный ROOT удалить нельзя."},
		func(ctx context.Context, req *mcp.CallToolRequest, in accountIDIn) (*mcp.CallToolResult, any, error) {
			err := accounts.Delete(h.DB, userID, in.ID)
			return nil, map[string]any{"id": in.ID, "deleted": err == nil}, err
		})
}

func (h Tools) MutateAccount(userID, id int64, in UpdateAccountIn) (int64, error) {
	return accounts.Save(h.DB, userID, id, accounts.Change{
		Name: in.Name, AccountType: in.AccountType, Description: in.Description, CommodityID: in.CommodityID,
		ParentID: in.ParentID, Hidden: in.Hidden, Placeholder: in.Placeholder,
	})
}

// AccountBalance — счёт с балансом и валютой (для MCP list_accounts)
type AccountBalance struct {
	ID          int64                    `json:"id"`
	ParentID    *int64                   `json:"parent_id"`
	CommodityID int64                    `json:"commodity_id"`
	Name        string                   `json:"name"`
	AccountType string                   `json:"account_type"`
	Currency    string                   `json:"currency"`
	Balance     float64                  `json:"balance"`
	Placeholder bool                     `json:"placeholder"`
	Hidden      bool                     `json:"hidden"`
	Balances    []models.CurrencyBalance `json:"balances"`
}

// AccountsWithBalances возвращает счета пользователя с балансами и валютой.
// Используется MCP-инструментом list_accounts.
func (h Tools) AccountsWithBalances(userID int64) ([]AccountBalance, error) {
	list, err := ledger.NewStore(h.DB).Accounts(userID, time.Now())
	if err != nil {
		return nil, err
	}
	list = accounts.Flatten(list)
	for _, a := range list {
		// Preserve the existing MCP list_accounts convention, including for
		// mixed-type subtrees. These objects belong only to this response.
		if a.IsNegativeBalance() {
			a.SetBalance(a.ExactBalance().Neg())
		}
	}
	accounts.Tree(list)
	result := make([]AccountBalance, 0, len(list))
	for _, a := range list {
		result = append(result, AccountBalance{ID: a.ID, ParentID: a.ParentID, CommodityID: a.CommodityID, Name: a.Name, AccountType: a.AccountType, Currency: a.Currency,
			Balance: a.Balance, Placeholder: a.Placeholder == 1, Hidden: a.Hidden == 1, Balances: a.GetBalances()})
	}
	return result, nil
}
