package desktop

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"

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

func TestRequestCodexDesktopExitUsesGracefulWindowClose(t *testing.T) {
	if !CanCloseCodex() {
		t.Skip("no interactive Windows session")
	}
	// The fixture is an offscreen WinForms window. It has no relationship to a
	// real Codex install; we only exercise the native close/wait path on its HWND.
	const fixture = `
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
if (-not [System.Windows.Forms.SystemInformation]::UserInteractive) { exit 0 }
$f = New-Object System.Windows.Forms.Form
$f.ShowInTaskbar = $false
$f.Opacity = 0
$f.add_Shown({ [Console]::WriteLine($f.Handle.ToInt64()) })
$f.add_FormClosed({ [Console]::WriteLine('closed gracefully') })
[System.Windows.Forms.Application]::Run($f)
`
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var bytes []byte
	for _, ch := range utf16.Encode([]rune(fixture)) {
		bytes = binary.LittleEndian.AppendUint16(bytes, ch)
	}
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.CommandContext(ctx, powershell, "-NoProfile", "-NonInteractive", "-STA", "-EncodedCommand", base64.StdEncoding.EncodeToString(bytes))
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
	if !lines.Scan() {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		t.Skip("no interactive desktop for WinForms fixture")
	}
	hwnd, err := strconv.ParseUint(lines.Text(), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	pid := uint32(cmd.Process.Pid)
	if codexWindowPID(windows.HWND(hwnd)) != pid {
		t.Fatal("fixture HWND belongs to another process")
	}
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	closed, err := requestCodexDesktopExit(ctx, []codexDesktopTarget{{pid, process, windows.HWND(hwnd)}}, 5*time.Second)
	if err != nil || !closed {
		t.Fatalf("close result = %t, %v", closed, err)
	}
	if !lines.Scan() || lines.Text() != "closed gracefully" {
		t.Fatal("fixture did not process the normal window-close event")
	}
}
