package agenthost

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/CyL-Cly/CodexRM-Agent/internal/agentcontrol"
	"github.com/CyL-Cly/CodexRM-Agent/internal/clientconfig"
)

// controlHandler is only served on the OS-authenticated local IPC endpoint;
// the password rotation method is deliberately not registered on the web UI.
func (h *Host) controlHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+agentcontrol.EndpointPath, func(w http.ResponseWriter, r *http.Request) {
		var input agentcontrol.Endpoint
		if !decodeControl(w, r, &input) {
			return
		}
		if input.EnrollmentKey != nil && len(*input.EnrollmentKey) > 4096 {
			failure(w, errors.New("注册密钥过长"))
			return
		}
		if err := h.setEndpoint(input, nil); err != nil {
			failure(w, err)
			return
		}
		server, _ := clientconfig.ServerURL(input.Server)
		respond(w, http.StatusOK, agentcontrol.Endpoint{Server: server})
	})
	mux.HandleFunc("POST "+agentcontrol.PasswordPath, func(w http.ResponseWriter, r *http.Request) {
		var input agentcontrol.Password
		if !decodeControl(w, r, &input) {
			return
		}
		url, err := h.setSettingsPassword(input.Password)
		if err != nil {
			failure(w, err)
			return
		}
		respond(w, http.StatusOK, agentcontrol.Settings{URL: url})
	})
	mux.HandleFunc("POST "+agentcontrol.PairPath, func(w http.ResponseWriter, r *http.Request) {
		var input struct{}
		if !decodeControl(w, r, &input) {
			return
		}
		pair, _, err := h.createPairing(r.Context())
		if err != nil {
			failure(w, err)
			return
		}
		respond(w, http.StatusOK, pair)
	})
	return mux
}

func decodeControl(w http.ResponseWriter, r *http.Request, out any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil || decoder.Decode(new(any)) != io.EOF {
		failure(w, errors.New("无效的 Agent CLI 请求"))
		return false
	}
	return true
}
