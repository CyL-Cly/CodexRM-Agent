package agent

import (
	"context"
	"errors"

	"github.com/CyL-Cly/CodexRM-Agent/internal/appserver"
	"github.com/CyL-Cly/CodexRM-Agent/internal/desktop"
)

const closeCodexDesktopMethod = "codexrm/desktop/close"

func (a *Agent) supportsCodexDesktopClose() bool {
	return a.localEvent == nil && !a.cfg.Mock && a.cfg.AppServerURL == "" && desktop.CanCloseCodex()
}

func (a *Agent) closeCodexDesktop(ctx context.Context, params map[string]any) (result struct {
	Closed bool `json:"closed"`
}, err error) {
	if len(params) != 0 {
		return result, &appserver.RPCError{Code: -32602, Message: "关闭桌面 Codex 不接受参数"}
	}
	if !a.supportsCodexDesktopClose() {
		return result, &appserver.RPCError{Code: -32601, Message: "此 Agent 不支持关闭桌面 Codex"}
	}
	if !a.desktopCloseMu.TryLock() {
		return result, errors.New("正在关闭桌面 Codex，请稍候")
	}
	defer a.desktopCloseMu.Unlock()
	result.Closed, err = desktop.CloseCodex(ctx, a.cfg.CodexPath)
	return result, err
}
