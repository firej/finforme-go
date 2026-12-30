package handlers

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/evbogdanov/finforme/internal/mcptools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpUserKey — ключ контекста для передачи userID из auth-middleware в getServer.
type mcpUserKey struct{}
type mcpReadOnlyKey struct{}

// MCPHandler возвращает HTTP-обработчик MCP-сервера (Streamable HTTP, stateless).
// Авторизация — через Bearer API-токен или OAuth access token; сервер строится
// под конкретного пользователя.
func (h *Handler) MCPHandler() http.Handler {
	streamable := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		userID, ok := r.Context().Value(mcpUserKey{}).(int64)
		if !ok {
			return nil
		}
		server := h.buildMCPServer(userID)
		if readOnly, _ := r.Context().Value(mcpReadOnlyKey{}).(bool); readOnly {
			server.RemoveTools("create_account", "update_account", "delete_account", "create_transaction", "update_transaction", "update_transaction_metadata", "delete_transaction", "save_memory", "delete_memory", "restore_transaction", "reconcile_account", "mark_transaction_checked")
			// Fail closed for future tools too, not just today's write-tool list.
			server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
				return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
					if method == "tools/call" {
						p, ok := req.GetParams().(*mcp.CallToolParamsRaw)
						if !ok || !oauthReadTool(p.Name) {
							return nil, fmt.Errorf("insufficient_scope: требуется finforme:write")
						}
					}
					return next(ctx, method, req)
				}
			})
		}
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless: true,
	})

	// Bearer-авторизация перед передачей запроса в MCP-обработчик
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userID, ok := h.userIDFromBearer(r)
		readOnly := false
		if !ok {
			var scope string
			userID, scope, ok = h.oauthBearer(r)
			readOnly = !strings.Contains(scope, oauthWrite)
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="finforme", error="invalid_token"`)
			if h.oauth != nil {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+h.oauth.issuer+`/.well-known/oauth-protected-resource/mcp", scope="`+oauthRead+` `+oauthWrite+`"`)
			}
			http.Error(w, "Unauthorized: valid OAuth or API token required", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), mcpUserKey{}, userID)
		ctx = context.WithValue(ctx, mcpReadOnlyKey{}, readOnly)
		streamable.ServeHTTP(w, r.WithContext(ctx))
	})
}

func oauthReadTool(name string) bool {
	switch name {
	case "list_accounts", "get_account", "list_commodities", "list_transactions", "get_transaction", "get_report", "get_currency_rates", "list_memory", "get_memory", "list_transaction_history":
		return true
	}
	return false
}

func (h *Handler) tools() mcptools.Tools {
	return mcptools.Tools{DB: h.db, Commodities: h.getCommodities, ListTransactions: h.listTransactions, GetTransaction: h.getTransaction, CurrentRates: h.currentRates}
}

func (h *Handler) buildMCPServer(userID int64) *mcp.Server { return h.tools().Server(userID) }
func (h *Handler) currentRates() (mcptools.CurrencyRates, error) {
	rates, updatedAt, err := loadCurrencyRates(h.db)
	if err != nil {
		return mcptools.CurrencyRates{}, err
	}
	out := mcptools.CurrencyRates{UpdatedAt: updatedAt, Rates: make([]mcptools.CurrencyRate, 0, len(rates))}
	for _, r := range rates {
		out.Rates = append(out.Rates, mcptools.CurrencyRate{
			Code:     r.Code,
			Name:     r.Name,
			Rate:     r.Rate,
			Change:   r.Change,
			Source:   r.Source,
			RateDate: r.RateDate,
		})
	}
	return out, nil
}
