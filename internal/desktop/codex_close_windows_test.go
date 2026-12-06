package desktop

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestMatchesCodexDesktopImage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Codex", "app")
	cli := filepath.Join(dir, "resources", "codex.exe")
	if err := os.MkdirAll(filepath.Dir(cli), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path, cli, family string
		unpackaged, want  bool
	}{
		{`D:\WindowsApps\OpenAI.Codex_xyz\app\ChatGPT.exe`, "", codexPackageFamily, false, true},
		{`D:\WindowsApps\OpenAI.Codex_xyz\app\Codex.exe`, "", codexPackageFamily, false, true},
		{`D:\WindowsApps\OpenAI.Codex_xyz\app\resources\codex.exe`, "", codexPackageFamily, false, false},
		{`D:\WindowsApps\OpenAI.ChatGPT_xyz\app\ChatGPT.exe`, "", "OpenAI.ChatGPT_2p2nqsd0c76g0", false, false},
		{`D:\ChatGPT\ChatGPT.exe`, "", "", true, false},
		{`D:\Codex\Codex.exe`, "", "", true, false},
		{filepath.Join(dir, "Codex.exe"), "", "", true, true},
		{cli, cli, "", true, false},
		{filepath.Join(dir, "notepad.exe"), cli, "", true, false},
	} {
		if got := matchesCodexDesktopImage(test.path, test.cli, test.family, test.unpackaged); got != test.want {
			t.Errorf("matches %q, family %q, unpackaged %v = %v, want %v", test.path, test.family, test.unpackaged, got, test.want)
		}
	}
}

func TestIsDesktopOwnedCodexCLI(t *testing.T) {
	desktop := map[uint32]codexDesktopTarget{10: {image: `D:\Codex\app\ChatGPT.exe`, created: 100}}
	for _, test := range []struct {
		name  string
		image string
		pid   uint32
		born  int64
		want  bool
	}{
		{"desktop app-server", `d:\codex\app\resources\Codex.exe`, 10, 110, true},
		{"Agent's app-server using the bundled exe", `D:\Codex\app\resources\codex.exe`, 20, 110, false},
		{"reused parent PID", `D:\Codex\app\resources\codex.exe`, 10, 90, false},
		{"separately installed CLI", `D:\bin\codex.exe`, 10, 110, false},
		{"CLI from a different desktop install", `E:\Codex\app\resources\codex.exe`, 10, 110, false},
		{"shell launched by the desktop", `C:\Windows\System32\cmd.exe`, 10, 110, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := codexDesktopTarget{image: test.image, parent: test.pid, created: test.born}
			if got := isDesktopOwnedCodexCLI(target, desktop); got != test.want {
				t.Fatalf("is desktop-owned CLI = %t, want %t", got, test.want)
			}
		})
	}
}

func TestTerminateCodexDesktopForcesProcessExitWithoutWindow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.CommandContext(ctx, powershell, "-NoProfile", "-NonInteractive", "-Command", `[Console]::WriteLine('ready'); Start-Sleep -Seconds 60`)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	lines := bufio.NewScanner(output)
	if !lines.Scan() || lines.Text() != "ready" {
		t.Fatalf("fixture didn't start: %v", lines.Err())
	}
	pid := uint32(cmd.Process.Pid)
	process, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	closed, err := terminateCodexDesktop(ctx, []codexDesktopTarget{{process: process}}, 5*time.Second)
	if err != nil || !closed {
		t.Fatalf("close result = %t, %v", closed, err)
	}
	status, err := windows.WaitForSingleObject(process, 0)
	if err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("process still running: status = %d, error = %v", status, err)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("expected forced exit code 1, state = %v, error = %v", cmd.ProcessState, err)
	}
}
