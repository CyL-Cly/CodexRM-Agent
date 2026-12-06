package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// Release builds use the GUI subsystem for the tray. For explicit CLI commands
// only, recover console handles that were not redirected by the caller.
func prepareConsole() {
	streams := []struct {
		id   uint32
		file **os.File
		name string
	}{
		{windows.STD_INPUT_HANDLE, &os.Stdin, "stdin"},
		{windows.STD_OUTPUT_HANDLE, &os.Stdout, "stdout"},
		{windows.STD_ERROR_HANDLE, &os.Stderr, "stderr"},
	}
	missing := make([]bool, len(streams))
	for i, stream := range streams {
		handle, err := windows.GetStdHandle(stream.id)
		missing[i] = err != nil || handle == 0 || handle == windows.InvalidHandle
	}
	if !missing[0] && !missing[1] && !missing[2] {
		return
	}
	attach := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole")
	if result, _, _ := attach.Call(uintptr(^uint32(0))); result == 0 {
		return
	}
	for i, stream := range streams {
		if missing[i] {
			handle, err := windows.GetStdHandle(stream.id)
			if err == nil && handle != 0 && handle != windows.InvalidHandle {
				*stream.file = os.NewFile(uintptr(handle), stream.name)
			}
		}
	}
}
