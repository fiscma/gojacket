//go:build windows

package main

import (
	"fmt"

	"golang.org/x/sys/windows"
)

var (
	kernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procAttachConsole         = kernel32.NewProc("AttachConsole")
	procFreeConsole           = kernel32.NewProc("FreeConsole")
	procSetConsoleCtrlHandler = kernel32.NewProc("SetConsoleCtrlHandler")
)

// sendCtrlC delivers CTRL_C_EVENT to every process attached to pid's console.
// The JVM turns that into an orderly shutdown and runs its shutdown hooks.
//
// CTRL_BREAK_EVENT would be easier to target, but HotSpot treats it as
// "print a thread dump", not "shut down".
func sendCtrlC(pid uint32) error {
	// A process can be attached to one console at most. Services start
	// without one, but don't rely on it.
	procFreeConsole.Call()

	if r, _, err := procAttachConsole.Call(uintptr(pid)); r == 0 {
		return fmt.Errorf("AttachConsole(%d): %w", pid, err)
	}
	defer procFreeConsole.Call()

	// We're on that console now too, so ignore Ctrl+C ourselves. Never undo
	// this: the event arrives asynchronously, and re-enabling it would race
	// with delivery and take the wrapper down.
	if err := setIgnoreCtrlC(true); err != nil {
		return err
	}
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_C_EVENT, 0); err != nil {
		return fmt.Errorf("GenerateConsoleCtrlEvent: %w", err)
	}
	return nil
}

// setIgnoreCtrlC calls SetConsoleCtrlHandler(NULL, ignore). The setting is
// per process and inherited by child processes created afterwards.
func setIgnoreCtrlC(ignore bool) error {
	var v uintptr
	if ignore {
		v = 1
	}
	if r, _, err := procSetConsoleCtrlHandler.Call(0, v); r == 0 {
		return fmt.Errorf("SetConsoleCtrlHandler(NULL, %t): %w", ignore, err)
	}
	return nil
}
