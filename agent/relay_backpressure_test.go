package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM-Server/protocol"
	"github.com/gorilla/websocket"
)

func TestRelayStreamingBurstKeepsSocketAndCriticalEvents(t *testing.T) {
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		queue := newRelayEventQueue(conn)
		a := &Agent{relayEvents: queue}
		delta := json.RawMessage(`{"method":"item/agentMessage/delta","params":{"threadId":"thread","delta":"piece"}}`)
		// Simulate an event writer temporarily held up by a large relay response.
		for i := 0; i < 512; i++ {
			a.publishEvent(protocol.Envelope{Type: protocol.TypeServerMessage, Message: delta})
		}
		for _, message := range []json.RawMessage{
			json.RawMessage(`{"id":"approval_1","method":"item/commandExecution/requestApproval"}`),
			json.RawMessage(`{"method":"item/completed"}`),
			json.RawMessage(`{"method":"turn/completed"}`),
		} {
			a.publishEvent(protocol.Envelope{Type: protocol.TypeServerMessage, Message: message})
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go a.writeRelayEvents(ctx, queue)
		// A new request can still receive its reply over the exact same socket.
		var ping protocol.Envelope
		if err := conn.ReadJSON(&ping); err != nil {
			return
		}
		_ = a.write(conn, protocol.Envelope{Type: protocol.TypePong, PingID: ping.PingID})
	}))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var critical []string
	deltas := 0
	for {
		var env protocol.Envelope
		if err := conn.ReadJSON(&env); err != nil {
			t.Fatalf("relay socket dropped during streaming burst: %v", err)
		}
		if env.Type == protocol.TypePong {
			if env.PingID != "after-burst" {
				t.Fatalf("unexpected pong: %+v", env)
			}
			break
		}
		var note struct{ Method string }
		if err := json.Unmarshal(env.Message, &note); err != nil {
			t.Fatal(err)
		}
		if note.Method == "item/agentMessage/delta" {
			deltas++
		} else {
			critical = append(critical, note.Method)
			if note.Method == "turn/completed" {
				if err := conn.WriteJSON(protocol.Envelope{Type: protocol.TypePing, PingID: "after-burst"}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if deltas <= 64 || deltas >= 512 {
		t.Fatalf("expected a bounded burst, got %d deltas", deltas)
	}
	if got := strings.Join(critical, ","); got != "item/commandExecution/requestApproval,item/completed,turn/completed" {
		t.Fatalf("critical events changed or missing: %v", critical)
	}
}

func TestRelayStreamingByteBudgetStillAllowsRequests(t *testing.T) {
	queue := newRelayEventQueue(nil)
	// Byte pressure can occur well before the frame-count watermark.
	queue.bytes.Store(relayStreamingBytes)
	queue.enqueue(protocol.Envelope{Type: protocol.TypeServerMessage,
		Message: json.RawMessage(`{"method":"item/commandExecution/outputDelta","params":{"delta":"out"}}`)})
	if len(queue.frames) != 0 || queue.bytes.Load() != relayStreamingBytes {
		t.Fatal("streaming preview consumed the reserved byte budget")
	}
	queue.enqueue(protocol.Envelope{Type: protocol.TypeServerMessage,
		Message: json.RawMessage(`{"id":7,"method":"item/commandExecution/outputDelta"}`)})
	if len(queue.frames) != 1 || queue.bytes.Load() <= relayStreamingBytes {
		t.Fatal("request with an ID must not be dropped as a preview")
	}
}
