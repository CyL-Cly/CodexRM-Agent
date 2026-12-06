//go:build windows || linux

package agenthost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/agent"
	"github.com/CyL-Cly/CodexRM-Agent/internal/agentcontrol"
	"github.com/CyL-Cly/CodexRM-Agent/internal/clientconfig"
	"github.com/CyL-Cly/CodexRM-Server/server"
)

func TestAgentControlSwitchEndpointRotatePasswordAndPair(t *testing.T) {
	startRelay := func(key string) string {
		t.Helper()
		s, err := server.New(server.Config{DataDir: t.TempDir(), AdminToken: key})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		relay := httptest.NewServer(s.Handler())
		t.Cleanup(relay.Close)
		return relay.URL
	}
	initial, remote := startRelay(""), startRelay("remote-test-key")
	configPath := filepath.Join(t.TempDir(), "connection.json")
	cfg := clientconfig.Connection{Server: initial, Workspace: t.TempDir(), AllowFileManagement: true}
	base := agent.Config{Mock: true, SecureRelay: true, Cwd: cfg.Workspace, DataDir: t.TempDir()}
	h, err := New(configPath, "", cfg, base)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	h.EnableControl = true
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	await := func(f func() bool) {
		t.Helper()
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			if f() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("Agent did not become ready: %+v", h.Status())
	}
	var oldAddress string
	await(func() bool {
		oldAddress, _ = h.SettingsURL()
		return oldAddress != "" && h.Status().State == agent.Connected
	})
	u, err := url.Parse(oldAddress)
	if err != nil {
		t.Fatal(err)
	}
	page := "http://" + u.Host
	oldToken := testSettingsToken(t, h, page, u.Fragment)
	if code, _ := request(t, page, oldToken, http.MethodPost, agentcontrol.PasswordPath, agentcontrol.Password{Password: "bad"}); code != http.StatusNotFound {
		t.Fatalf("CLI password rotation exposed on web server: %d", code)
	}

	call := func(path string, input, output any) error {
		return agentcontrol.Call(ctx, configPath, path, input, output)
	}
	var endpoint agentcontrol.Endpoint
	if err := agentcontrol.Call(ctx, filepath.Join(h.StateDir(), "other.json"), agentcontrol.EndpointPath, agentcontrol.Endpoint{Server: remote}, &endpoint); err == nil {
		t.Fatal("wrong connection file targeted the running Agent")
	}
	key := "remote-test-key"
	if err := call(agentcontrol.EndpointPath, agentcontrol.Endpoint{Server: remote + "/", EnrollmentKey: &key}, &endpoint); err != nil || endpoint.Server != remote || endpoint.EnrollmentKey != nil {
		t.Fatalf("endpoint update: %+v %v", endpoint, err)
	}
	saved, err := clientconfig.Load(configPath)
	if err != nil || saved.Server != remote || saved.EnrollmentKey != key || !saved.AllowFileManagement || saved.Workspace != cfg.Workspace {
		t.Fatal("endpoint update did not persist or changed unrelated settings")
	}
	await(func() bool { return h.Status().State == agent.Connected })
	if err := call(agentcontrol.EndpointPath, agentcontrol.Endpoint{Server: "https://user:secret@invalid.example"}, &endpoint); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("invalid URL accepted or echoed: %v", err)
	}
	var access agentcontrol.Settings
	if err := call(agentcontrol.PasswordPath, agentcontrol.Password{Password: "short"}, &access); err == nil {
		t.Fatal("accepted a short password")
	}
	const password = "test-Settings-Password1!"
	if err := call(agentcontrol.PasswordPath, agentcontrol.Password{Password: password}, &access); err != nil || strings.TrimSuffix(access.URL, "/") != page {
		t.Fatalf("password rotation changed the listener: %v, %s", err, access.URL)
	}
	if code, _ := request(t, page, oldToken, http.MethodGet, "/api/settings", nil); code != http.StatusUnauthorized {
		t.Fatalf("old token or session returned %d", code)
	}
	if code, _ := request(t, page, password, http.MethodGet, "/api/settings", nil); code != http.StatusOK {
		t.Fatalf("new password returned %d", code)
	}
	if runtime.GOOS == "linux" {
		// oldToken was an actual browser session. The new custom password
		// must not itself be usable as a session signing key.
		if code, _ := request(t, page, signSettingsSession(password, time.Now().Add(time.Hour).Unix()), http.MethodGet, "/api/settings", nil); code != http.StatusUnauthorized {
			t.Fatalf("user password could sign a Linux browser session: %d", code)
		}
	}
	port, _ := strconv.Atoi(u.Port())
	stored, err := readSettingsAccess(h.settingsAccessPath())
	if err != nil || stored.Password != password || !stored.CustomPassword || stored.Port != port {
		t.Fatalf("new settings password not persisted: %v", err)
	}
	var pair agentcontrol.Pairing
	if err := call(agentcontrol.PairPath, struct{}{}, &pair); err != nil || pair.Code == "" || pair.ExpiresAt <= time.Now().Unix() {
		t.Fatalf("pairing invitation failed: %v", err)
	}
	invitation, err := url.Parse(pair.Link)
	if err != nil || invitation.Scheme != "codexrm" || invitation.Query().Get("server") != remote || invitation.Query().Get("code") != pair.Code {
		t.Fatal("pairing invitation did not use the new endpoint")
	}
	if code, _ := request(t, page, password, http.MethodPost, "/api/pair", nil); code != http.StatusOK {
		t.Fatalf("browser pairing regressed: %d", code)
	}
}
