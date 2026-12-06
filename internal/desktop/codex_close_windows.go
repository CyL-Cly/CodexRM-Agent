package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const codexPackageFamily = "OpenAI.Codex_2p2nqsd0c76g0"

var getCodexPackageFamily = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetPackageFamilyName")

func CanCloseCodex() bool {
	_, ok := codexDesktopSession()
	return ok
}

func codexDesktopSession() (uint32, bool) {
	var session uint32
	err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session)
	return session, err == nil && session != 0
}

func desktopExecutable(name string) bool {
	return strings.EqualFold(name, "Codex.exe") || strings.EqualFold(name, "ChatGPT.exe")
}

// Match either the official Store identity or an unpackaged Codex installation,
// never a standalone CLI (including resources\codex.exe) or the ChatGPT app.
func matchesCodexDesktopImage(image, cli, family string, unpackaged bool) bool {
	if !desktopExecutable(filepath.Base(image)) {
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

func isCodexDesktopProcess(process windows.Handle, image, cli string) bool {
	var family [128]uint16
	size := uint32(len(family))
	code, _, _ := getCodexPackageFamily.Call(uintptr(process), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&family[0])))
	if code != 0 && code != uintptr(windows.APPMODEL_ERROR_NO_PACKAGE) {
		return false
	}
	return matchesCodexDesktopImage(image, cli, windows.UTF16ToString(family[:]), code != 0)
}

type codexDesktopTarget struct {
	process windows.Handle
	image   string
	parent  uint32
	created int64
}

func desktopProcessTarget(entry windows.ProcessEntry32, session uint32, user *windows.SID, snapshotStart int64) (target codexDesktopTarget, ok bool) {
	pid := entry.ProcessID
	if !desktopExecutable(windows.UTF16ToString(entry.ExeFile[:])) || pid == windows.GetCurrentProcessId() {
		return target, false
	}
	var targetSession uint32
	if windows.ProcessIdToSessionId(pid, &targetSession) != nil || targetSession != session {
		return target, false
	}
	const query = windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE
	process, err := windows.OpenProcess(query|windows.PROCESS_TERMINATE, false, pid)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// Still identify a process that cannot be terminated (e.g. an elevated
		// desktop), so it produces a failure rather than "nothing running".
		process, err = windows.OpenProcess(query, false, pid)
	}
	if err != nil {
		return target, false
	}
	defer func() {
		if !ok {
			windows.CloseHandle(process)
		}
	}()
	var creation, exit, kernel, userTime windows.Filetime
	if windows.GetProcessTimes(process, &creation, &exit, &kernel, &userTime) != nil || creation.Nanoseconds() > snapshotStart {
		return target, false // Don't use snapshot ancestry for a recycled PID.
	}
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return target, false
	}
	defer token.Close()
	owner, err := token.GetTokenUser()
	if err != nil || !user.Equals(owner.User.Sid) {
		return target, false
	}
	var image [windows.MAX_LONG_PATH]uint16
	size := uint32(len(image))
	if windows.QueryFullProcessImageName(process, 0, &image[0], &size) != nil {
		return target, false
	}
	return codexDesktopTarget{process, windows.UTF16ToString(image[:size]), entry.ParentProcessID, creation.Nanoseconds()}, true
}

func isDesktopOwnedCodexCLI(target codexDesktopTarget, desktop map[uint32]codexDesktopTarget) bool {
	// The desktop app-server can hold the session's writer lock. Only target
	// the bundled CLI when it was started by a verified desktop process, not
	// when it was started separately (including by the Agent using this path).
	parent, ok := desktop[target.parent]
	return ok && parent.created <= target.created && strings.EqualFold(target.image,
		filepath.Join(filepath.Dir(parent.image), "resources", "codex.exe"))
}

// CloseCodex force-terminates verified desktop processes in the Agent's session
// even if the app is hidden in the tray. Never terminate an arbitrary process
// tree: the desktop can also launch shells and other unrelated programs.
func CloseCodex(ctx context.Context, cli string) (bool, error) {
	session, ok := codexDesktopSession()
	if !ok {
		return false, errors.New("无法验证当前 Windows 会话")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false, errors.New("无法验证当前 Windows 用户")
	}
	var snapshotStart windows.Filetime
	windows.GetSystemTimePreciseAsFileTime(&snapshotStart)
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false, errors.New("无法读取当前 Windows 进程")
	}
	defer windows.CloseHandle(snapshot)
	var candidates []codexDesktopTarget
	defer func() {
		for _, candidate := range candidates {
			windows.CloseHandle(candidate.process)
		}
	}()
	desktop := make(map[uint32]codexDesktopTarget)
	var targets []codexDesktopTarget
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if candidate, ok := desktopProcessTarget(entry, session, user.User.Sid, snapshotStart.Nanoseconds()); ok {
			candidates = append(candidates, candidate)
			if isCodexDesktopProcess(candidate.process, candidate.image, cli) {
				desktop[entry.ProcessID] = candidate
				targets = append(targets, candidate)
			}
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return false, errors.New("无法完整读取当前 Windows 进程")
	}
	if len(targets) == 0 {
		return false, nil
	}
	for _, candidate := range candidates {
		if isDesktopOwnedCodexCLI(candidate, desktop) {
			targets = append(targets, candidate)
		}
	}
	return terminateCodexDesktop(ctx, targets, 8*time.Second)
}

func terminateCodexDesktop(ctx context.Context, targets []codexDesktopTarget, timeout time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	failed := false
	var pending []windows.Handle
	for _, target := range targets {
		if err := windows.TerminateProcess(target.process, 1); err != nil {
			status, waitErr := windows.WaitForSingleObject(target.process, 0)
			failed = failed || waitErr != nil || status != windows.WAIT_OBJECT_0
			continue
		}
		pending = append(pending, target.process)
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		complete := true
		for _, process := range pending {
			status, err := windows.WaitForSingleObject(process, 0)
			if err != nil {
				return false, errors.New("无法确认桌面 Codex 是否已退出，请在电脑上检查")
			}
			complete = complete && status == windows.WAIT_OBJECT_0
		}
		if complete {
			if failed {
				return false, errors.New("无法强制结束部分桌面 Codex 进程，请在电脑上检查权限或手动退出")
			}
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return false, errors.New("等待桌面 Codex 进程退出超时，请在电脑上检查")
		case <-poll.C:
		}
	}
}
