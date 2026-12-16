package server

import (
	"context"
	"sync"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

type progressFunc func(progress float64, total *float64, message string)

type progressReporter struct {
	mu     sync.Mutex
	closed bool
	fn     progressFunc
}

func (p *progressReporter) emit(progress float64, total *float64, message string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.fn == nil {
		return
	}
	p.fn(progress, total, message)
}

func (p *progressReporter) close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

type progressCtxKey struct{}

func withProgress(ctx context.Context, fn progressFunc) (context.Context, func()) {
	if fn == nil {
		return ctx, func() {}
	}
	rep := &progressReporter{fn: fn}
	return context.WithValue(ctx, progressCtxKey{}, rep), rep.close
}

func hasProgress(ctx context.Context) bool {
	rep, _ := ctx.Value(progressCtxKey{}).(*progressReporter)
	return rep != nil
}

func emitProgress(ctx context.Context, progress float64, total *float64, message string) {
	if rep, ok := ctx.Value(progressCtxKey{}).(*progressReporter); ok && rep != nil {
		rep.emit(progress, total, message)
	}
}

func float64Ptr(v float64) *float64 { return &v }

func newMCPProgressReporter(s *server.MCPServer, ctx context.Context, token mcp.ProgressToken) progressFunc {
	if s == nil || token == nil {
		return nil
	}
	return func(progress float64, total *float64, message string) {
		params := map[string]any{
			"progressToken": token,
			"progress":      progress,
		}
		if total != nil {
			params["total"] = *total
		}
		if message != "" {
			params["message"] = message
		}
		_ = s.SendNotificationToClient(ctx, "notifications/progress", params)
	}
}
