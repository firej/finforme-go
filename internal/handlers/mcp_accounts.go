package handlers

import (
	"context"
	"database/sql"
	"errors"

	"github.com/evbogdanov/finforme/internal/accounts"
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

type updateAccountIn struct {
	ID          int64   `json:"id"`
	Name        *string `json:"name,omitempty"`
	AccountType *string `json:"account_type,omitempty"`
	CommodityID *int64  `json:"commodity_id,omitempty"`
	ParentID    *int64  `json:"parent_id,omitempty" jsonschema:"0 — убрать родителя; пропущенное поле сохраняет родителя"`
	Description *string `json:"description,omitempty"`
	Hidden      *bool   `json:"hidden,omitempty" jsonschema:"true — скрыть, false — показать"`
	Placeholder *bool   `json:"placeholder,omitempty"`
}

func (h *Handler) addAccountTools(server *mcp.Server, userID int64) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_commodities", Description: "Доступные валюты и их ID для создания и редактирования счетов."},
		func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, any, error) {
			items, err := h.getCommodities()
			return nil, map[string]any{"commodities": items}, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_account", Description: "Параметры счёта, включая parent_id, commodity_id, описание и признаки скрытого/контейнерного счёта."},
		func(ctx context.Context, req *mcp.CallToolRequest, in accountIDIn) (*mcp.CallToolResult, any, error) {
			a, err := h.getAccountByID(userID, in.ID)
			if errors.Is(err, sql.ErrNoRows) {
				err = validationError("Счёт не найден")
			}
			return nil, a, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "create_account", Description: "Создать счёт или категорию доходов/расходов. Сначала получите commodity_id через list_commodities. Родителем может быть обычный или контейнерный счёт. Начальный баланс задаётся отдельной транзакцией."},
		func(ctx context.Context, req *mcp.CallToolRequest, in createAccountIn) (*mcp.CallToolResult, any, error) {
			id, err := h.mutateMCPAccount(userID, 0, updateAccountIn{Name: &in.Name, AccountType: &in.AccountType, CommodityID: &in.CommodityID, ParentID: &in.ParentID, Description: &in.Description, Hidden: &in.Hidden, Placeholder: &in.Placeholder})
			return nil, map[string]any{"id": id}, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "update_account", Description: "Частично изменить счёт: имя, описание, тип, валюту, родителя, hidden или placeholder. Пропущенные поля сохраняются. Валюту счёта с операциями менять нельзя. Системный ROOT менять нельзя."},
		func(ctx context.Context, req *mcp.CallToolRequest, in updateAccountIn) (*mcp.CallToolResult, any, error) {
			if in.ID <= 0 {
				return nil, nil, validationError("Укажите ID счёта")
			}
			id, err := h.mutateMCPAccount(userID, in.ID, in)
			return nil, map[string]any{"id": id}, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "delete_account", Description: "Необратимо удалить пустой счёт без операций и дочерних счетов. Для счёта с историей используйте update_account с hidden=true. Системный ROOT удалить нельзя."},
		func(ctx context.Context, req *mcp.CallToolRequest, in accountIDIn) (*mcp.CallToolResult, any, error) {
			err := accounts.Delete(h.db, userID, in.ID)
			return nil, map[string]any{"id": in.ID, "deleted": err == nil}, err
		})
}

func (h *Handler) mutateMCPAccount(userID, id int64, in updateAccountIn) (int64, error) {
	return accounts.Save(h.db, userID, id, accounts.Change{
		Name: in.Name, AccountType: in.AccountType, Description: in.Description, CommodityID: in.CommodityID,
		ParentID: in.ParentID, Hidden: in.Hidden, Placeholder: in.Placeholder,
	})
}
