package qqbot

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestBindCompletesWithEncryptedCredentials(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		owner    string
		tampered bool
		wantErr  error
	}{
		{"success", 2, "Owner_Test", false, nil},
		{"expired", 3, "", false, ErrExpired},
		{"missing owner", 2, "", false, errors.New("invalid owner")},
		{"tampered", 2, "Owner_Test", true, errors.New("invalid secret")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := "test&task=1"
			var encrypted string
			var polling int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Error("not POST")
					w.WriteHeader(400)
					return
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				switch r.URL.Path {
				case createPath:
					key, err := base64.StdEncoding.DecodeString(body["key"])
					if err != nil || len(key) != 32 {
						t.Error("invalid AES key")
						w.WriteHeader(400)
						return
					}
					block, _ := aes.NewCipher(key)
					gcm, _ := cipher.NewGCM(block)
					nonce := make([]byte, gcm.NonceSize())
					raw := gcm.Seal(nonce, nonce, []byte("test-secret"), nil)
					if tc.tampered {
						raw[len(raw)-1] ^= 1
					}
					encrypted = base64.StdEncoding.EncodeToString(raw)
					_ = json.NewEncoder(w).Encode(map[string]any{"retcode": 0, "data": map[string]string{"task_id": task}})
				case pollPath:
					if body["task_id"] != task || body["key"] != "" {
						t.Error("incorrect poll body")
					}
					polling++
					if polling == 1 {
						_, _ = io.WriteString(w, `{"retcode":0,"data":{"status":1}}`)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"retcode": 0, "data": map[string]any{
						"status": tc.status, "bot_appid": 1234, "bot_encrypt_secret": encrypted, "user_openid": tc.owner,
					}})
				default:
					t.Error("unexpected endpoint")
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			var shown bool
			result, err := bind(ctx, server.Client(), server.URL, time.Millisecond, func(qr string) error {
				shown = true
				if !strings.HasPrefix(qr, portal+"/qqbot/openclaw/connect.html?") || !strings.Contains(qr, "task_id=test%26task%3D1") {
					t.Errorf("bad QR URL: %s", qr)
				}
				return nil
			})
			if !shown {
				t.Fatal("no QR generated")
			}
			if (err == nil) != (tc.wantErr == nil) || (tc.wantErr == ErrExpired && !errors.Is(err, ErrExpired)) {
				t.Fatalf("unexpected bind error: %v", err)
			}
			if err == nil && result != (Credentials{AppID: "1234", AppSecret: "test-secret", Owner: "Owner_Test"}) {
				t.Fatal("wrong credential result")
			}
		})
	}
}

func TestBindStopsOnCancel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != createPath {
			t.Error("polled canceled task")
		}
		_, _ = io.WriteString(w, `{"retcode":0,"data":{"task_id":"task"}}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := bind(ctx, server.Client(), server.URL, 10*time.Second, func(qr string) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled, got %v", err)
	}
}

func TestGatewayOwnerOnlyReplyHeartbeatAndResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	messages := make(chan *Message, 8)
	beats := make(chan struct{}, 2)
	resumed := make(chan struct{}, 1)
	var tokens, sockets, replies atomic.Int32
	up := websocket.Upgrader{}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			var data map[string]string
			_ = json.NewDecoder(r.Body).Decode(&data)
			if data["appId"] != "123" || data["clientSecret"] != "test-secret" {
				t.Error("bad token input")
			}
			n := tokens.Add(1)
			if n == 1 {
				_, _ = io.WriteString(w, `{"access_token":"first","expires_in":"7200"}`)
			} else {
				_, _ = io.WriteString(w, `{"access_token":"second","expires_in":7200}`)
			}
		case "/gateway":
			if r.Header.Get("Authorization") == "" {
				t.Error("missing gateway auth")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"url": "ws" + strings.TrimPrefix(server.URL, "http") + "/socket"})
		case "/socket":
			conn, err := up.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(7 * time.Second))
			if err := conn.WriteJSON(map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 150}}); err != nil {
				return
			}
			var incoming struct {
				Op   int
				Data map[string]any `json:"d"`
			}
			if err := conn.ReadJSON(&incoming); err != nil {
				t.Error(err)
				return
			}
			if sockets.Add(1) == 1 {
				if incoming.Op != 2 || incoming.Data["token"] != "QQBot first" || incoming.Data["intents"] != float64(privateMessageIntent) {
					t.Error("bad identify")
				}
				_ = conn.WriteJSON(map[string]any{"op": 0, "t": "READY", "s": 1, "d": map[string]string{"session_id": "testSession"}})
				for i, who := range []string{"stranger", "owner", "owner", "owner"} {
					kind, id := "C2C_MESSAGE_CREATE", "opaque-123"
					if i == 1 {
						kind = "GROUP_AT_MESSAGE_CREATE"
						id = "group"
					}
					_ = conn.WriteJSON(map[string]any{"op": 0, "t": kind, "s": i + 2, "d": map[string]any{"id": id, "content": "hello", "author": map[string]string{"user_openid": who}}})
				}
				var heartbeat frame
				if err := conn.ReadJSON(&heartbeat); err != nil || heartbeat.Op != 1 || string(heartbeat.Data) != "5" {
					t.Errorf("invalid heartbeat: %+v, %v", heartbeat, err)
					return
				}
				_ = conn.WriteJSON(map[string]int{"op": 11})
				beats <- struct{}{}
				_ = conn.WriteJSON(map[string]int{"op": 7})
			} else {
				if incoming.Op != 6 || incoming.Data["session_id"] != "testSession" || incoming.Data["seq"] != float64(5) {
					t.Errorf("bad resume: %+v", incoming)
				}
				_ = conn.WriteJSON(map[string]any{"op": 0, "t": "RESUMED", "s": 6})
				_ = conn.WriteJSON(map[string]any{"op": 0, "t": "C2C_MESSAGE_CREATE", "s": 7, "d": map[string]any{"id": "opaque-123", "author": map[string]string{"user_openid": "owner"}}})
				_ = conn.WriteJSON(map[string]any{"op": 0, "t": "C2C_MESSAGE_CREATE", "s": 8, "d": map[string]any{"id": "new-message", "author": map[string]string{"user_openid": "owner"}}})
				resumed <- struct{}{}
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
					_ = conn.WriteJSON(map[string]int{"op": 11})
				}
			}
		case "/v2/users/owner/messages":
			var reply map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reply)
			n := replies.Add(1)
			if reply["msg_id"] != "opaque-123" || reply["msg_type"] != float64(0) || reply["content"] != "reply" || reply["msg_seq"] != float64(max(n-1, 1)) {
				t.Errorf("bad reply %d: %v", n, reply)
			}
			if r.Header.Get("Authorization") == "QQBot first" {
				http.Error(w, "expired", 401)
				return
			}
			if r.Header.Get("Authorization") != "QQBot second" {
				t.Error("wrong reply auth")
			}
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := NewClient(Credentials{AppID: "123", AppSecret: "test-secret", Owner: "owner"})
	c.apiBase, c.tokenURL, c.allowGateway = server.URL, server.URL+"/token", func(raw string) bool { return strings.HasPrefix(raw, "ws://127.0.0.1:") }
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx, func(m *Message) { messages <- m }) }()
	defer func() { cancel(); <-done }()
	next := func() *Message {
		t.Helper()
		select {
		case m := <-messages:
			return m
		case <-ctx.Done():
			t.Fatal("no owner message")
			return nil
		}
	}
	message := next()
	if message.ID != "opaque-123" || message.Content != "hello" || c.Status().State != "connected" {
		t.Fatal("did not dispatch authorized event")
	}
	for range 2 {
		if err := c.Reply(ctx, message, "reply"); err != nil {
			t.Fatal(err)
		}
	}
	if tokens.Load() != 2 || replies.Load() != 3 {
		t.Fatal("expected token refresh and same sequence on retry")
	}
	select {
	case <-beats:
	case <-ctx.Done():
		t.Fatal("no heartbeat")
	}
	select {
	case <-resumed:
	case <-ctx.Done():
		t.Fatal("no reconnect")
	}
	if m := next(); m.ID != "new-message" {
		t.Fatalf("received unauthorized or duplicate event %q", m.ID)
	}
}

func TestOnlyOfficialSecureGatewaysAreAllowed(t *testing.T) {
	if !officialGateway("wss://ws.sgroup.qq.com") {
		t.Fatal("official endpoint was rejected")
	}
	for _, u := range []string{"ws://ws.sgroup.qq.com", "wss://qq.com.invalid/", "wss://ws.qq.com@invalid/", "wss://ws.qq.com:1234", "wss://127.0.0.1/"} {
		if officialGateway(u) {
			t.Errorf("accepted untrusted URL %s", u)
		}
	}
}
