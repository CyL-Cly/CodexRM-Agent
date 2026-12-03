package agenthost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/internal/clientconfig"
	"github.com/CyL-Cly/CodexRM-Agent/internal/qqbot"
	"github.com/skip2/go-qrcode"
)

const qqBotSupported = runtime.GOOS == "windows" || runtime.GOOS == "linux"
const qqScanTimeout = 5 * time.Minute

type qqScanView struct {
	State     string     `json:"state"`
	Error     string     `json:"error,omitempty"`
	URL       string     `json:"url,omitempty"`
	QR        string     `json:"qr,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

type qqBotScan struct {
	cancel context.CancelFunc
	view   qqScanView
}

func (h *Host) qqBotSettings(w http.ResponseWriter, r *http.Request) {
	h.qqMu.Lock()
	defer h.qqMu.Unlock()
	snapshot := h.qqBotSnapshotLocked()
	respond(w, http.StatusOK, snapshot)
}

func (h *Host) qqBotSnapshotLocked() map[string]any {
	status := qqbot.Status{State: "unbound"}
	result := map[string]any{"bound": false}
	data, err := os.ReadFile(h.base.QQBotSettingsPath)
	if err == nil {
		var creds qqbot.Credentials
		if json.Unmarshal(data, &creds) != nil || creds.Validate() != nil {
			status = qqbot.Status{State: "error", Error: "本机 QQ 机器人绑定无效，请重新扫码"}
		} else {
			result["bound"], result["appId"] = true, creds.AppID
			status.State = "offline"
			h.mu.Lock()
			a := h.active
			current := h.activeVersion == h.version
			h.mu.Unlock()
			if a != nil && current {
				status = a.QQBotStatus()
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		status = qqbot.Status{State: "error", Error: "无法读取本机 QQ 机器人绑定"}
	}
	result["status"] = status
	if h.qqScan != nil {
		result["scan"] = h.qqScan.view
	}
	return result
}

func (h *Host) qqBotStartScan(w http.ResponseWriter, r *http.Request) {
	h.qqMu.Lock()
	defer h.qqMu.Unlock()
	h.mu.Lock()
	parent := h.ctx
	h.mu.Unlock()
	if parent == nil || parent.Err() != nil {
		respond(w, http.StatusServiceUnavailable, map[string]string{"error": "Agent 尚未启动"})
		return
	}
	// Don't start duplicate platform tasks on repeated clicks or concurrent tabs.
	if scan := h.qqScan; scan != nil && (scan.view.State == "starting" || scan.view.State == "pending") {
		respond(w, http.StatusAccepted, h.qqBotSnapshotLocked())
		return
	}
	expires := time.Now().Add(qqScanTimeout)
	ctx, cancel := context.WithDeadline(parent, expires)
	scan := &qqBotScan{cancel: cancel, view: qqScanView{State: "starting", ExpiresAt: &expires}}
	h.qqScan = scan
	go h.qqBotBind(ctx, scan)
	respond(w, http.StatusAccepted, h.qqBotSnapshotLocked())
}

func (h *Host) qqBotBind(ctx context.Context, scan *qqBotScan) {
	defer scan.cancel()
	creds, err := h.qqBind(ctx, func(link string) error {
		png, err := qrcode.Encode(link, qrcode.Medium, 256)
		if err != nil {
			return errors.New("无法生成 QQ 扫码图片")
		}
		h.qqMu.Lock()
		defer h.qqMu.Unlock()
		if h.qqScan != scan || ctx.Err() != nil {
			return context.Canceled
		}
		scan.view.State, scan.view.URL = "pending", link
		scan.view.QR = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
		return nil
	})
	h.qqMu.Lock()
	defer h.qqMu.Unlock()
	if h.qqScan != scan {
		return
	} // A canceled or unbound task must never overwrite credentials.
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, qqbot.ErrExpired):
		scan.view = qqScanView{State: "expired", Error: qqbot.ErrExpired.Error()}
	case ctx.Err() != nil:
		h.qqScan = nil
	case err != nil:
		scan.view = qqScanView{State: "failed", Error: err.Error()}
	default:
		if err := creds.Validate(); err != nil {
			scan.view = qqScanView{State: "failed", Error: err.Error()}
			return
		}
		if err := clientconfig.WriteJSON(h.base.QQBotSettingsPath, creds); err != nil {
			scan.view = qqScanView{State: "failed", Error: "无法保存 QQ 机器人凭据，请检查 Agent 配置目录权限"}
			return
		}
		scan.view = qqScanView{State: "bound"}
		h.qqBotReloadLocked()
	}
}

func (h *Host) qqBotCancelLocked() {
	if h.qqScan != nil {
		h.qqScan.cancel()
		h.qqScan = nil
	}
}

func (h *Host) qqBotCancelScan(w http.ResponseWriter, r *http.Request) {
	h.qqMu.Lock()
	defer h.qqMu.Unlock()
	h.qqBotCancelLocked()
	respond(w, http.StatusOK, h.qqBotSnapshotLocked())
}

func (h *Host) qqBotUnbind(w http.ResponseWriter, r *http.Request) {
	h.qqMu.Lock()
	defer h.qqMu.Unlock()
	h.qqBotCancelLocked()
	if err := os.Remove(h.base.QQBotSettingsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		respond(w, http.StatusInternalServerError, map[string]string{"error": "无法删除本机 QQ 机器人凭据"})
		return
	}
	h.qqBotReloadLocked()
	respond(w, http.StatusOK, h.qqBotSnapshotLocked())
}

func (h *Host) qqBotReloadLocked() {
	h.mu.Lock()
	a := h.active
	current := h.activeVersion == h.version
	h.mu.Unlock()
	if a != nil && current {
		_ = a.ReloadQQBot()
	} // Runtime status includes any startup error.
}
