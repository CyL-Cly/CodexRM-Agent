package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/internal/qqbot"
)

func TestOfficialQQTextTurnIsOwnedSeparatelyFromOneBot(t *testing.T) {
	a, _, _ := startOneBotIntegration(t, OneBotSettings{})
	ctx, cancel := context.WithCancel(context.Background())
	r := &oneBotRuntime{agent: a, app: a.providerApp.Load(), ctx: ctx, cancel: cancel,
		qqClient: qqbot.NewClient(qqbot.Credentials{AppID: "123", AppSecret: "test-secret", Owner: "owner"}),
		replies:  make(chan oneBotReply, 8), slots: make(chan struct{}, 8), sessions: map[string]*oneBotSession{}, active: map[string]*oneBotTurn{},
		statePath: filepath.Join(t.TempDir(), "qqbot-123-sessions.json")}
	a.wxMu.Lock()
	a.wxPolicy[qqBotClientID] = wxPolicy{Access: map[string]wxAccess{"owner": {Enabled: true, Mode: "text"}}}
	a.wxMu.Unlock()
	a.qqBotMu.Lock()
	a.qqBot = r
	a.qqBotMu.Unlock()
	t.Cleanup(func() { cancel(); r.workers.Wait(); a.closeTextApp() })
	from := func(actor, id, content string) *qqbot.Message {
		message := &qqbot.Message{ID: id, Content: content}
		message.Author.OpenID = actor
		return message
	}
	r.handleQQMessage(from("stranger", "bad", "stranger cannot start a turn"))
	r.workers.Wait()
	r.mu.Lock()
	before := len(r.sessions) + len(r.active)
	r.mu.Unlock()
	if before != 0 {
		t.Fatal("unauthorized sender created a Codex session")
	}
	m := from("owner", "opaque.qq.id", "official QQ integration test")
	r.handleQQMessage(m)
	select {
	case reply := <-r.replies:
		if reply.target.qq != m || !strings.Contains(reply.text, "official QQ integration test") {
			t.Fatalf("wrong QQ reply: %q", reply.text)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("no Codex reply")
	}
	r.mu.Lock()
	session := r.sessions["p:owner"]
	r.mu.Unlock()
	if session == nil || session.Backend != "text" {
		t.Fatal("not a text-only session")
	}
	if _, err := a.ownThread(qqBotClientID, "owner", session.ThreadID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ownThread(oneBotClientID, "owner", session.ThreadID); err == nil {
		t.Fatal("OneBot accepted QQ-owned session")
	}
}
