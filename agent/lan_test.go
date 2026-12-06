package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM-Server/protocol"
	"github.com/CyL-Cly/CodexRM-Server/securechannel"
)

func TestEstablishedDirectSurvivesRosterExpiryButNotRemoval(t *testing.T) {
	now := time.Now()
	auth := &lanAuthorization{}
	agent := &Agent{direct: map[string]*directSession{}}
	for _, client := range []string{"lan", "p2p", "new"} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d := &directSession{client: client, ctx: ctx, cancel: cancel, active: true,
			persistent: true, created: now.Add(-time.Second), out: make(chan []byte, 1)}
		if client == "lan" {
			d.lanAuth = auth
		}
		if client == "new" {
			d.created = now.Add(time.Second)
		}
		agent.direct[client] = d
	}
	lan, p2p, newcomer := agent.direct["lan"], agent.direct["p2p"], agent.direct["new"]
	auth.roster.Store(&lanRoster{until: now.Add(-time.Second), clients: map[string]bool{"lan": true}})
	if auth.permits("lan", now) {
		t.Fatal("an expired roster must not allow a new LAN handshake")
	}
	frame := protocol.Envelope{Type: protocol.TypeServerMessage, Message: json.RawMessage(`{"method":"turn/completed"}`)}
	agent.publishEvent(frame)
	for _, d := range []*directSession{lan, p2p, newcomer} {
		select {
		case <-d.out:
		default:
			t.Fatalf("%s lost direct events when RM authorization stopped refreshing", d.client)
		}
	}
	agent.updateDirectRoster(auth, now, &lanRoster{until: now.Add(time.Minute), clients: map[string]bool{}})
	if lan.ctx.Err() == nil || p2p.ctx.Err() == nil || newcomer.ctx.Err() != nil {
		t.Fatal("agent did not revoke confirmed removals or dropped a newer session")
	}
}

func TestRemoveSecureDeviceRevokesDirectBeforeRMRequest(t *testing.T) {
	const client = "cli_123e4567-e89b-12d3-a456-426614174000"
	a, err := New(Config{DataDir: t.TempDir(), Cwd: t.TempDir(), ServerURL: "http://127.0.0.1:1", SecureRelay: true, Mock: true})
	if err != nil {
		t.Fatal(err)
	}
	path := a.secureStatePath(client)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var key securechannel.Key
	if err := os.WriteFile(path, key[:], 0600); err != nil {
		t.Fatal(err)
	}
	life, end := context.WithCancel(context.Background())
	defer end()
	a.direct = map[string]*directSession{client: {client: client, ctx: life, cancel: end, active: true, persistent: true}}
	offline, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.RemoveDevice(offline, client); err == nil {
		t.Fatal("expected the RM operation to fail")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || life.Err() == nil || a.direct[client] != nil {
		t.Fatalf("local revocation failed: key=%v life=%v", err, life.Err())
	}
}
