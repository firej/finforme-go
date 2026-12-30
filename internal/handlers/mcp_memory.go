package handlers

import (
	"context"

	"github.com/evbogdanov/finforme/internal/mcptools"
)

type memoryEntry = mcptools.MemoryEntry
type saveMemoryIn = mcptools.SaveMemoryIn
type listMemoryIn = mcptools.ListMemoryIn

func validateMemoryKey(k string) error { return mcptools.ValidateMemoryKey(k) }
func (h *Handler) getMemory(ctx context.Context, u int64, k string) (memoryEntry, error) {
	return h.tools().GetMemory(ctx, u, k)
}

func (h *Handler) saveMemory(ctx context.Context, u int64, in saveMemoryIn) (memoryEntry, error) {
	return h.tools().SaveMemory(ctx, u, in)
}

func (h *Handler) listMemory(ctx context.Context, u int64, in listMemoryIn) (mcptools.ListMemoryOut, error) {
	return h.tools().ListMemory(ctx, u, in)
}

func (h *Handler) deleteMemory(ctx context.Context, u int64, k string) (bool, error) {
	return h.tools().DeleteMemory(ctx, u, k)
}
