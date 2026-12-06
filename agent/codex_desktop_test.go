package agent

import (
	"encoding/json"
	"testing"

	"github.com/CyL-Cly/CodexRM-Agent/internal/appserver"
	"github.com/CyL-Cly/CodexRM-Server/protocol"
)

func TestCodexDesktopCloseRPC(t *testing.T) {
	localEvent := func(protocol.Envelope) error { return nil }
	for _, test := range []struct {
		name          string
		agent         *Agent
		kind, request string
		errorCode     int
		noReply       bool
	}{
		{"mock", &Agent{cfg: Config{Mock: true}}, protocol.ClientKindFull, `{"id":7,"method":"codexrm/desktop/close"}`, -32601, false},
		{"in-process", &Agent{localEvent: localEvent}, "", `{"id":7,"method":"codexrm/desktop/close"}`, -32601, false},
		{"external app server", &Agent{cfg: Config{AppServerURL: "ws://example.test"}}, protocol.ClientKindFull, `{"id":7,"method":"codexrm/desktop/close"}`, -32601, false},
		{"robot", &Agent{}, protocol.ClientKindRobot, `{"id":7,"method":"codexrm/desktop/close"}`, -32602, false},
		{"no client-defined target", &Agent{}, protocol.ClientKindFull, `{"id":7,"method":"codexrm/desktop/close","params":{"pid":100}}`, -32602, false},
		{"notification", &Agent{}, protocol.ClientKindFull, `{"method":"codexrm/desktop/close"}`, 0, true},
		{"null ID", &Agent{}, protocol.ClientKindFull, `{"id":null,"method":"codexrm/desktop/close"}`, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var reply json.RawMessage
			call := func(out protocol.Envelope) error { reply = out.Message; return nil }
			test.agent.handle(t.Context(), nil, call, protocol.Envelope{ClientID: "client", ClientKind: test.kind, Message: json.RawMessage(test.request)}, nil)
			if test.noReply {
				if reply != nil {
					t.Fatalf("notification got a reply: %s", reply)
				}
				return
			}
			var response struct {
				ID    int
				Error *appserver.RPCError
			}
			if json.Unmarshal(reply, &response) != nil || response.ID != 7 || response.Error == nil || response.Error.Code != test.errorCode {
				t.Fatalf("reply = %s, want error %d", reply, test.errorCode)
			}
			if test.errorCode == -32601 || test.kind == protocol.ClientKindRobot {
				test.agent.handle(t.Context(), nil, call, protocol.Envelope{ClientID: "client", ClientKind: test.kind,
					Message: json.RawMessage(`{"id":8,"method":"codexrm/info"}`)}, nil)
				var info struct {
					Result struct{ CloseCodexDesktop, ForceCloseCodexDesktop bool }
				}
				if json.Unmarshal(reply, &info) != nil || info.Result.CloseCodexDesktop || info.Result.ForceCloseCodexDesktop {
					t.Fatalf("unexpected desktop close capability: %s", reply)
				}
			}
		})
	}
}
