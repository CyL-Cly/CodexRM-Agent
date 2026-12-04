package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const codexPackageFamily = "OpenAI.Codex_2p2nqsd0c76g0"

var (
	getCodexPackageFamily = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetPackageFamilyName")
	codexWindow           = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindow")
	codexPostMessage      = windows.NewLazySystemDLL("user32.dll").NewProc("PostMessageW")

	// EnumWindows calls back synchronously. Reuse a single callback; Windows Go
	// callbacks created per call cannot be freed.
	codexEnumeration  sync.Mutex
	codexWindows      []windows.HWND
	codexEnumCallback = windows.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
		if windows.IsWindowVisible(hwnd) {
			owner, _, _ := codexWindow.Call(uintptr(hwnd), 4) // GW_OWNER
			var class [32]uint16
			n, _ := windows.GetClassName(hwnd, &class[0], int32(len(class)))
			if owner == 0 && n > 0 && windows.UTF16ToString(class[:n]) == "Chrome_WidgetWin_1" {
				codexWindows = append(codexWindows, hwnd)
			}
		}
		return 1
	})
)

func CanCloseCodex() bool {
	var session uint32
	return windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) == nil && session != 0
}

func codexDesktopWindows() ([]windows.HWND, error) {
	codexEnumeration.Lock()
	defer codexEnumeration.Unlock()
	err := windows.EnumWindows(codexEnumCallback, nil)
	result := codexWindows
	codexWindows = nil
	return result, err
}

func codexWindowPID(hwnd windows.HWND) uint32 {
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err != nil {
		return 0
	}
	return pid
}

// Match either the official Store identity or an unpackaged Codex installation,
// never a standalone CLI (including resources\codex.exe) or the ChatGPT app.
func matchesCodexDesktopImage(image, cli, family string, unpackaged bool) bool {
	name := filepath.Base(image)
	if !strings.EqualFold(name, "Codex.exe") && !strings.EqualFold(name, "ChatGPT.exe") {
		return false
	}
	dir := filepath.Dir(image)
	if strings.EqualFold(filepath.Base(dir), "resources") {
		return false
	}
	if !unpackaged {
		return strings.EqualFold(family, codexPackageFamily)
	}
	resourceCLI := filepath.Join(dir, "resources", "codex.exe")
	installDir := dir
	if strings.EqualFold(filepath.Base(dir), "app") {
		installDir = filepath.Dir(dir)
	}
	if !strings.EqualFold(filepath.Base(installDir), "Codex") &&
		!(filepath.IsAbs(cli) && strings.EqualFold(filepath.Clean(cli), resourceCLI)) {
		return false
	}
	info, err := os.Stat(resourceCLI)
	return err == nil && info.Mode().IsRegular()
}

func isCodexDesktopProcess(process windows.Handle, user *windows.SID, cli string) bool {
	var path [windows.MAX_LONG_PATH]uint16
	size := uint32(len(path))
	if windows.QueryFullProcessImageName(process, 0, &path[0], &size) != nil {
		return false
	}
	image := windows.UTF16ToString(path[:size])
	if name := filepath.Base(image); !strings.EqualFold(name, "Codex.exe") && !strings.EqualFold(name, "ChatGPT.exe") {
		return false
	}
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	owner, err := token.GetTokenUser()
	if err != nil || !user.Equals(owner.User.Sid) {
		return false
	}
	var family [128]uint16
	size = uint32(len(family))
	code, _, _ := getCodexPackageFamily.Call(uintptr(process), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&family[0])))
	if code != 0 && code != uintptr(windows.APPMODEL_ERROR_NO_PACKAGE) {
		return false
	}
	return matchesCodexDesktopImage(image, cli, windows.UTF16ToString(family[:]), code != 0)
}

type codexDesktopTarget struct {
	pid     uint32
	process windows.Handle
	window  windows.HWND
}

// CloseCodex only asks verified windows in the agent's desktop to close. A
// positive result requires the GUI processes to have actually exited.
func CloseCodex(ctx context.Context, cli string) (bool, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false, errors.New("无法验证当前 Windows 用户")
	}
	hwnds, err := codexDesktopWindows()
	if err != nil {
		return false, errors.New("无法读取当前 Windows 桌面窗口")
	}
	var targets []codexDesktopTarget
	defer func() {
		for _, target := range targets {
			windows.CloseHandle(target.process)
		}
	}()
	for _, hwnd := range hwnds {
		pid := codexWindowPID(hwnd)
		if pid == 0 || pid == windows.GetCurrentProcessId() {
			continue
		}
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
		if err != nil {
			continue
		}
		if !isCodexDesktopProcess(process, user.User.Sid, cli) {
			windows.CloseHandle(process)
			continue
		}
		targets = append(targets, codexDesktopTarget{pid: pid, process: process, window: hwnd})
	}
	if len(targets) == 0 {
		return false, nil
	}
	return requestCodexDesktopExit(ctx, targets, 8*time.Second)
}

func requestCodexDesktopExit(ctx context.Context, targets []codexDesktopTarget, timeout time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	for _, target := range targets {
		status, _ := windows.WaitForSingleObject(target.process, 0)
		if status == uint32(windows.WAIT_TIMEOUT) && codexWindowPID(target.window) == target.pid {
			// WM_CLOSE is handled by the application just like the window's X.
			// Never kill processes (including Electron children or Codex CLI).
			codexPostMessage.Call(uintptr(target.window), 0x0010, 0, 0)
		}
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		complete := true
		for _, target := range targets {
			status, err := windows.WaitForSingleObject(target.process, 0)
			if err != nil {
				return false, errors.New("无法确认桌面 Codex 是否已退出，请在电脑上检查")
			}
			complete = complete && status == windows.WAIT_OBJECT_0
		}
		if complete {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return false, errors.New("桌面 Codex 尚未退出，请在电脑上检查提示或手动退出")
		case <-poll.C:
		}
	}
}
