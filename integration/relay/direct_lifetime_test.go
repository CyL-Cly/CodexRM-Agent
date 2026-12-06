package server_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/agent"
	"github.com/CyL-Cly/CodexRM-Server/p2p"
	"github.com/CyL-Cly/CodexRM-Server/protocol"
	"github.com/CyL-Cly/CodexRM-Server/securechannel"
)

func TestSecureP2PStaysAliveWithoutRMUntilAgentRevokes(t *testing.T) {
	s, h := directTestRM(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	a, err := agent.New(agent.Config{ServerURL: h.URL, DataDir: t.TempDir(), Cwd: t.TempDir(),
		Mock: true, SecureRelay: true, NoAutoPair: true, EnrollmentKey: "test-key"})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := a.Pair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() { cancel(); <-done }()
	route, invite, err := securechannel.ParsePairingCode(pair.PairingCode)
	if err != nil {
		t.Fatal(err)
	}
	var client protocol.PairClaimResponse
	if status := post(t, h, "/api/v2/client/route", "", "", protocol.SecurePairClaimRequest{Route: route, DeviceType: "android"}, &client); status != 200 {
		t.Fatalf("claim status: %d", status)
	}
	c := ws(t, h, "client", client.Token)
	signalUntil(t, c, protocol.P2PKindAvailable)
	secureWrite := func(step, route string, data []byte) {
		write(t, c, protocol.Envelope{Type: protocol.TypeSecure, Secure: &protocol.SecureFrame{Step: step, Route: route, Data: data}})
	}
	secureRead := func(step string) []byte {
		return until(t, c, func(e protocol.Envelope) bool { return e.Secure != nil && e.Secure.Step == step }).Secure.Data
	}
	handshake, err := securechannel.Handshake(true, client.ClientID, route, invite)
	if err != nil {
		t.Fatal(err)
	}
	hello, _, _, err := handshake.WriteMessage(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	secureWrite(protocol.SecureHello, route, hello)
	keyBytes, up, down, err := handshake.ReadMessage(nil, secureRead(protocol.SecureReply))
	if err != nil || len(keyBytes) != securechannel.KeySize {
		t.Fatalf("invalid pairing reply: %v", err)
	}
	key := securechannel.Key(keyBytes)
	channel := securechannel.InitiatorChannel(up, down)
	confirm, err := channel.Seal([]byte("ready"))
	if err != nil {
		t.Fatal(err)
	}
	secureWrite(protocol.SecureConfirm, "", confirm)
	if plain, err := channel.Open(secureRead(protocol.SecureConfirm)); err != nil || string(plain) != "ready" {
		t.Fatalf("pairing confirmation: %q, %v", plain, err)
	}
	signal := func(sig *protocol.P2PSignal) {
		write(t, c, protocol.Envelope{Type: protocol.TypeP2P, P2P: sig})
	}
	begin := protocol.P2P(protocol.P2PKindBegin, "")
	begin.Persistent = true
	signal(begin)
	start := signalUntil(t, c, protocol.P2PKindStart).P2P
	if !start.Persistent || start.LAN {
		t.Fatal("did not negotiate persistent WAN P2P")
	}
	prepared, offer, err := p2p.Prepare(ctx, false, *start)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	offer.PinMAC = securechannel.SignDirectPin(key, client.ClientID, start.ID, "client", offer.Pin)
	signal(offer)
	remote := signalUntil(t, c, protocol.P2PKindOffer).P2P
	if !securechannel.VerifyDirectPin(key, client.ClientID, start.ID, "agent", remote.Pin, remote.PinMAC) {
		t.Fatal("invalid Agent direct pin")
	}
	ready := make(chan struct{})
	go func() {
		for {
			var e protocol.Envelope
			if c.ReadJSON(&e) != nil {
				return
			}
			if e.P2P != nil && e.P2P.Kind == protocol.P2PKindReady {
				close(ready)
				return
			}
		}
	}()
	link, err := prepared.Connect(ctx, *remote, ready, func() error {
		return c.WriteJSON(protocol.Envelope{Type: protocol.TypeP2P, P2P: protocol.P2P(protocol.P2PKindReady, start.ID)})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer link.Close()
	signal(protocol.P2P(protocol.P2PKindActivate, start.ID))
	signalUntil(t, c, protocol.P2PKindActive)
	directInfo := func() {
		t.Helper()
		b, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeClientMessage, Message: raw(map[string]any{"id": 1, "method": "codexrm/info"})})
		if err := link.Write(b); err != nil {
			t.Fatal(err)
		}
		b, err := link.Read()
		var env protocol.Envelope
		var reply struct{ Result struct{ Mock bool } }
		if err != nil || json.Unmarshal(b, &env) != nil || json.Unmarshal(env.Message, &reply) != nil || !reply.Result.Mock {
			t.Fatalf("direct RPC: %s, %v", b, err)
		}
	}
	directInfo()
	// Drop the phone's RM socket separately, then shut down RM entirely (Agent socket included).
	_ = c.Close()
	directInfo()
	s.Close()
	h.Close()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(protocol.P2PLease + time.Second):
	}
	directInfo()
	if err := a.RemoveDevice(ctx, client.ClientID); err == nil {
		t.Fatal("expected RM deletion to fail while RM was down")
	}
	closed := make(chan error, 1)
	go func() { _, err := link.Read(); closed <- err }()
	select {
	case err := <-closed:
		if err == nil {
			t.Fatal("Agent did not close the revoked QUIC link")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("revoked QUIC link remained open")
	}
}
