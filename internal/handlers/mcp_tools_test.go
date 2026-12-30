package handlers

import (
	"github.com/evbogdanov/finforme/internal/mcptools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type updateAccountIn = mcptools.UpdateAccountIn
type writeTransactionIn = mcptools.WriteTransactionIn

func (h *Handler) mutateMCPAccount(u, id int64, in updateAccountIn) (int64, error) {
	return h.tools().MutateAccount(u, id, in)
}

func (h *Handler) mcpSaveTransaction(u, id int64, in writeTransactionIn) (*mcp.CallToolResult, mcptools.WriteTransactionOut, error) {
	return h.tools().SaveTransaction(u, id, in)
}

var parseOptionalDate = mcptools.ParseOptionalDate
