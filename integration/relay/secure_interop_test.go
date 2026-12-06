package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/agent"
	"github.com/CyL-Cly/CodexRM-Server/securechannel"
	"github.com/CyL-Cly/CodexRM-Server/server"
)

const relayPreviewPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII="

func TestBrowserNoiseInteroperatesWithAgentThroughHTTP(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node 22+ is required for Web Crypto and WebSocket")
	}
	if b, err := exec.Command(node, "-p", `typeof WebSocket === "function" && !!crypto.subtle`).Output(); err != nil || strings.TrimSpace(string(b)) != "true" {
		t.Skip("Node runtime does not provide Web Crypto and WebSocket")
	}
	stateDir := t.TempDir()
	s, err := server.New(server.Config{DataDir: stateDir, RequireSecureClients: true})
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	handler := s.Handler()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/client/route" || r.URL.Path == "/api/v1/agent/pair" {
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { s.Close(); h.Close() })
	cfg := agent.Config{Cwd: t.TempDir(), DataDir: t.TempDir(), ServerURL: h.URL, SecureRelay: true, Mock: true, NoAutoPair: true}
	png, err := base64.StdEncoding.DecodeString(relayPreviewPNG)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Cwd, "relay-preview.png"), png, 0600); err != nil {
		t.Fatal(err)
	}
	issuer, err := agent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	invite, err := issuer.Pair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The CLI --pair process may exit before the running Agent reads the code.
	a, err := agent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- a.Run(ctx) }()
	defer func() { cancel(); <-finished }()
	for !a.Connected() {
		select {
		case <-ctx.Done():
			t.Fatal("Agent did not connect")
		case <-time.After(20 * time.Millisecond):
		}
	}
	cmd := exec.CommandContext(ctx, node, "--input-type=module", "-", h.URL)
	cmd.Dir = serverWebDir(t)
	cmd.Stdin = strings.NewReader(strings.NewReplacer("TEST_INVITATION", invite.PairingCode, "TEST_PNG", relayPreviewPNG).Replace(browserNoiseTest))
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser/Agent secure relay interop: %v\n%s", err, b)
	}
	route, _, err := securechannel.ParsePairingCode(invite.PairingCode)
	if err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(filepath.Join(stateDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.Split(invite.PairingCode, ".")[2]
	if !bytes.Contains(state, []byte(route)) || bytes.Contains(state, []byte(secret)) {
		t.Fatal("unexpected pairing state on the relay")
	}
	for _, body := range bodies {
		if strings.Contains(body, secret) {
			t.Fatal("invitation secret crossed the HTTP relay")
		}
	}
}

const browserNoiseTest = `
import assert from 'node:assert/strict';
import { parsePairingCode, verifyPairing, connectSecure } from './secure-relay.js';
const url = process.argv[2];
const endpoint = url.replace('http', 'ws') + '/api/v1/client/ws';
const invitation = parsePairingCode('TEST_INVITATION');
const request = path => fetch(url + path, {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({route: invitation.route})});
const response = await request('/api/v2/client/route');
assert.equal(response.status, 200);
const result = await response.json();
const key = await verifyPairing(endpoint, result, invitation);
assert.notEqual(key, invitation.secret);
assert.equal((await request('/api/v2/client/route')).status, 409);
assert.equal((await request('/api/v1/client/claim')).status, 426);
let sent = 0;
const session = scenario => new Promise((resolve, reject) => {
  const socket = new WebSocket(endpoint, ['codexrm', 'codexrm.token.' + result.token]);
  const timer = setTimeout(() => done(new Error('Secure RPC timeout')), 10000);
  const pending = new Map();
  let completed;
  function done(error) { clearTimeout(timer); socket.close(); error ? reject(error) : resolve(); }
  const rpc = (method, params) => new Promise((resolve, reject) => {
    const id = ++sent;
    pending.set(id, {resolve, reject});
    if (!secure.send({type: 'client_message', message: {id, method, params}})) reject(new Error('RPC not sent'));
  });
  const secure = connectSecure(socket, result.clientId, key, {
    onReady() { Promise.resolve().then(() => scenario(rpc, () => new Promise(resolve => {completed = resolve;}))).then(() => done(), done); },
    onMessage({ message }) {
      if (message?.method === 'turn/completed') completed?.(message.params);
      const reply = pending.get(message?.id);
      if (!reply) return;
      pending.delete(message.id);
      message.error ? reply.reject(new Error(message.error.message)) : reply.resolve(message.result);
    },
    onFailure: done,
  });
  socket.onmessage = event => secure.consume(JSON.parse(event.data));
});
await session(async (rpc, waitForTurn) => {
  const info = await rpc('codexrm/info');
  assert.equal(info.mock, true);
  assert.equal(info.attachments.relayHistoryImages, true);
  const {thread} = await rpc('thread/start');
  const params = {threadId: thread.id, path: 'relay-preview.png', offset: 0};
  const read = 'codexrm/chatImage/readHistory';
  await assert.rejects(rpc(read, params), 'unreferenced image returned through relay');
  const completed = waitForTurn();
  await rpc('turn/start', {threadId: thread.id, input: [{type: 'text', text: '![Preview](./relay-preview.png)'}]});
  assert.equal((await completed).threadId, thread.id);
  const picture = await rpc(read, params);
  assert.equal(picture.file.mimeType, 'image/png');
  assert.equal(picture.offset, picture.file.size);
  assert.equal(picture.data, 'TEST_PNG');
  await assert.rejects(rpc('codexrm/image/read', params), /P2P/);
});
await session(async (rpc) => assert.equal((await rpc('codexrm/info')).mock, true));
`
