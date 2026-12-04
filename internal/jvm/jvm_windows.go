package jvm

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/fiscma/gojacket/internal/launch"
)

// Start launches java with the configured working directory. Output goes to
// stdout and stderr; pass the same writer for both to keep them interleaved.
//
// ownConsole gives the JVM a hidden console of its own. A service has no
// console, and Ctrl+C can only be delivered through one.
func Start(cfg launch.Config, stdout, stderr io.Writer, ownConsole bool) (*exec.Cmd, error) {
	cmd := exec.Command(cfg.Java, cfg.Command()...)
	cmd.Dir = cfg.Workdir
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// If something else inherited the output pipe, don't wait for it forever
	// once the JVM itself is gone.
	cmd.WaitDelay = 5 * time.Second
	if ownConsole {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			// Not CREATE_NEW_PROCESS_GROUP: that disables Ctrl+C in the child.
			CreationFlags: windows.CREATE_NEW_CONSOLE,
			HideWindow:    true,
		}
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// Exit describes how the JVM ended, from the command and the error cmd.Wait
// returned. The code comes from the process state, so a clean exit is not
// reported as a failure just because Wait also returned ErrWaitDelay (output
// pipe held open by someone else). Such extra errors are appended to the text.
func Exit(cmd *exec.Cmd, err error) (code uint32, text string) {
	switch {
	case cmd.ProcessState != nil:
		code = uint32(cmd.ProcessState.ExitCode())
	case err != nil:
		code = 1
	}
	text = fmt.Sprintf("exit code %d", code)
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		text += " (" + err.Error() + ")"
	}
	return code, text
}
