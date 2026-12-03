package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/CyL-Cly/CodexRM-Agent/internal/appserver"
	"github.com/CyL-Cly/CodexRM-Agent/internal/onebot"
	"github.com/CyL-Cly/CodexRM-Agent/internal/qqbot"
)

const qqBotClientID = "codexrm-qqbot-local"

func (a *Agent) startConfiguredQQBot(ctx context.Context, app *appserver.Client) (retErr error) {
	a.qqBotOpMu.Lock()
	defer a.qqBotOpMu.Unlock()
	if a.cfg.QQBotSettingsPath == "" || ctx == nil || ctx.Err() != nil || app == nil || a.providerApp.Load() != app {
		return nil
	}
	a.stopQQBotLocked()
	defer func() {
		a.qqBotMu.Lock()
		a.qqBotErr = ""
		if retErr != nil {
			a.qqBotErr = retErr.Error()
		}
		a.qqBotMu.Unlock()
	}()
	data, err := os.ReadFile(a.cfg.QQBotSettingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("无法读取本机 QQ 机器人绑定")
	}
	var creds qqbot.Credentials
	if json.Unmarshal(data, &creds) != nil {
		return errors.New("本机 QQ 机器人绑定无效，请重新扫码")
	}
	if err := creds.Validate(); err != nil {
		return err
	}
	r := &oneBotRuntime{agent: a, app: app, qqClient: qqbot.NewClient(creds), settings: OneBotSettings{MessageLimit: 1000},
		done: make(chan struct{}), replies: make(chan oneBotReply, 32), slots: make(chan struct{}, 8),
		statePath: filepath.Join(filepath.Dir(a.cfg.QQBotSettingsPath), "qqbot-"+creds.AppID+"-sessions.json"),
		sessions:  map[string]*oneBotSession{}, active: map[string]*oneBotTurn{}}
	r.ctx, r.cancel = context.WithCancel(ctx)
	a.wxMu.Lock()
	if a.wxPolicy == nil {
		a.wxPolicy = map[string]wxPolicy{}
	}
	a.wxPolicy[qqBotClientID] = wxPolicy{Workspace: a.cfg.Cwd, Access: map[string]wxAccess{creds.Owner: {Enabled: true, Mode: "text"}}}
	a.wxMu.Unlock()
	if err := r.loadSessions(); err != nil {
		r.cancel()
		a.clearQQBotPolicy()
		return fmt.Errorf("无法读取 QQ 会话记录: %w", err)
	}
	a.qqBotMu.Lock()
	a.qqBot = r
	a.qqBotMu.Unlock()
	go r.deliverReplies()
	go func() {
		defer close(r.done)
		r.qqClient.Run(r.ctx, func(m *qqbot.Message) { r.handleQQMessage(m) })
	}()
	return nil
}

func (a *Agent) ReloadQQBot() error {
	app := a.providerApp.Load()
	a.queueMu.Lock()
	ctx := a.queueCtx
	a.queueMu.Unlock()
	return a.startConfiguredQQBot(ctx, app)
}

func (a *Agent) stopQQBot() {
	a.qqBotOpMu.Lock()
	defer a.qqBotOpMu.Unlock()
	a.stopQQBotLocked()
}

func (a *Agent) clearQQBotPolicy() {
	a.wxMu.Lock()
	defer a.wxMu.Unlock()
	delete(a.wxPolicy, qqBotClientID)
	// Retain thread ownership for routing late events. The missing policy
	// prevents use of the retired binding until a new runtime is started.
}

func (a *Agent) stopQQBotLocked() {
	a.qqBotMu.Lock()
	r := a.qqBot
	a.qqBot = nil
	a.qqBotMu.Unlock()
	if r != nil {
		a.stopLocalBot(r)
	}
	a.clearQQBotPolicy()
}

func (a *Agent) notifyQQBot(raw json.RawMessage) {
	a.qqBotMu.RLock()
	r := a.qqBot
	a.qqBotMu.RUnlock()
	if r != nil {
		r.handleNotification(raw)
	}
}

func (a *Agent) QQBotStatus() qqbot.Status {
	a.qqBotMu.RLock()
	defer a.qqBotMu.RUnlock()
	if a.qqBot != nil {
		return a.qqBot.qqClient.Status()
	}
	if a.qqBotErr != "" {
		return qqbot.Status{State: "error", Error: a.qqBotErr}
	}
	return qqbot.Status{State: "offline"}
}

func (r *oneBotRuntime) handleQQMessage(m *qqbot.Message) {
	actor := m.Author.OpenID
	identity, mode, allowed := wxThreadIdentity(r.agent.currentPolicy(qqBotClientID), "turn/start", map[string]any{"wxId": actor})
	if !allowed || mode != "text" || m.Author.Bot {
		return
	}
	c := oneBotConversation{key: "p:" + actor, target: botReplyTarget{qq: m}, actor: actor, identity: identity, mode: mode}
	text := strings.TrimSpace(m.Content)
	// Use only plain text; do not decode CQ syntax from QQ Open Platform.
	message := onebot.Message{{Type: "text", Data: map[string]any{"text": text}}}
	r.dispatchMessage(c, onebot.Event{}, message)
}
