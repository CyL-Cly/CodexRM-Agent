package agenthost

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/internal/clientconfig"
	"github.com/CyL-Cly/CodexRM-Agent/internal/qqbot"
)

func TestOfficialQQSettingsBindCancelPersistAndUnbind(t *testing.T) {
	if !qqBotSupported {
		t.Skip("desktop QQ support only")
	}
	h, base, token, _ := startHost(t, clientconfig.Connection{})
	type attempt struct {
		ctx      context.Context
		complete chan qqbot.Credentials
	}
	attempts := make(chan attempt, 4)
	creds := qqbot.Credentials{AppID: "12345", AppSecret: "not-for-browser", Owner: "private-owner"}
	h.qqMu.Lock()
	h.qqBind = func(ctx context.Context, display func(string) error) (qqbot.Credentials, error) {
		a := attempt{ctx, make(chan qqbot.Credentials, 1)}
		attempts <- a
		if err := display("https://q.qq.com/qqbot/openclaw/connect.html?task_id=mock"); err != nil {
			return qqbot.Credentials{}, err
		}
		// Deliberately let a late result race against cancellation.
		return <-a.complete, nil
	}
	h.qqMu.Unlock()
	const route = "/api/qqbot"
	if code, _ := request(t, base, "", http.MethodPost, route+"/scan", nil); code != http.StatusUnauthorized {
		t.Fatalf("scan without settings auth returned %d", code)
	}
	if code, _ := request(t, base, "", http.MethodGet, route, nil); code != http.StatusUnauthorized {
		t.Fatalf("status without auth returned %d", code)
	}
	next := func() attempt {
		t.Helper()
		select {
		case a := <-attempts:
			return a
		case <-time.After(time.Second):
			t.Fatal("missing bind task")
			return attempt{}
		}
	}
	call := func(method, path string, want int) map[string]any {
		t.Helper()
		code, body := request(t, base, token, method, route+path, nil)
		if code != want {
			t.Fatalf("%s %s: %d %s", method, path, code, body)
		}
		if strings.Contains(string(body), creds.AppSecret) || strings.Contains(string(body), creds.Owner) {
			t.Fatal("sensitive data exposed by settings API")
		}
		var result map[string]any
		if err := json.Unmarshal(body, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	scanState := func(state string) map[string]any {
		t.Helper()
		for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
			data := call(http.MethodGet, "", http.StatusOK)
			if scan, ok := data["scan"].(map[string]any); ok && scan["state"] == state {
				return data
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("scan did not reach %s", state)
		return nil
	}
	call(http.MethodPost, "/scan", http.StatusAccepted)
	first := next()
	t.Cleanup(func() {
		select {
		case first.complete <- creds:
		default:
		}
	})
	pending := scanState("pending")["scan"].(map[string]any)
	if !strings.HasPrefix(pending["qr"].(string), "data:image/png;base64,") {
		t.Fatal("QR not encoded locally")
	}
	call(http.MethodPost, "/scan", http.StatusAccepted)
	call(http.MethodDelete, "/scan", http.StatusOK)
	select {
	case <-first.ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("task not canceled")
	}
	first.complete <- creds
	call(http.MethodPost, "/scan", http.StatusAccepted)
	second := next()
	t.Cleanup(func() {
		select {
		case second.complete <- creds:
		default:
		}
	})
	scanState("pending")
	if _, err := os.Stat(h.base.QQBotSettingsPath); !os.IsNotExist(err) {
		t.Fatal("late task changed credentials", err)
	}
	second.complete <- creds
	bound := scanState("bound")
	scan := bound["scan"].(map[string]any)
	if bound["bound"] != true || bound["appId"] != creds.AppID || scan["qr"] != nil || scan["url"] != nil {
		t.Fatalf("bad completion state: %v", bound)
	}
	bytes, err := os.ReadFile(h.base.QQBotSettingsPath)
	var persisted qqbot.Credentials
	if err != nil || json.Unmarshal(bytes, &persisted) != nil || persisted != creds {
		t.Fatalf("credentials not persisted: %v", err)
	}
	if runtime.GOOS == "linux" {
		if info, err := os.Stat(h.base.QQBotSettingsPath); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("credentials must be private")
		}
	}
	if data := call(http.MethodDelete, "", http.StatusOK); data["bound"] != false {
		t.Fatal("binding not cleared")
	}
	if _, err := os.Stat(h.base.QQBotSettingsPath); !os.IsNotExist(err) {
		t.Fatal("credentials still on disk")
	}
}
