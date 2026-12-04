package winsvc

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows/svc"

	"github.com/fiscma/gojacket/internal/jvm"
	"github.com/fiscma/gojacket/internal/launch"
	"github.com/fiscma/gojacket/internal/lifecycle"
	"github.com/fiscma/gojacket/internal/rotate"
)

// MaxLogSize is the size at which <name>.out.log is rotated.
const MaxLogSize = 10 << 20

// Handler is the service's svc.Handler.
type Handler struct {
	Cfg launch.Config
	Log Logger
}

// Run hands control to the SCM dispatcher. It returns when the service has
// stopped.
func Run(h *Handler) error {
	// The name is ignored for SERVICE_WIN32_OWN_PROCESS services.
	return svc.Run("", h)
}

// openOutput opens <workdir>\<name>.out.log. The JVM's console output is
// filtered by the lifecycle writer: startup and shutdown output land here,
// which catches what it prints before the application's own logging is set
// up. The size cap is a backstop.
func (h *Handler) openOutput() (io.Writer, func()) {
	path := filepath.Join(h.Cfg.Workdir, h.Cfg.Name+".out.log")
	w, err := rotate.New(path, MaxLogSize)
	if err != nil {
		h.Log.Errorf("open %s: %v; JVM output is discarded", path, err)
		return io.Discard, func() {}
	}
	return w, func() { w.Close() }
}

func (h *Handler) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}

	// Resolve here, not before svc.Run, so a missing JAR or java ends up in
	// the event log and in the service's exit code instead of an SCM timeout.
	if err := h.Cfg.Resolve(); err != nil {
		h.Log.Errorf("%v", err)
		return true, 1
	}

	// "Ignore Ctrl+C" is inherited by children. Make sure the JVM doesn't
	// start with it set.
	if err := jvm.SetIgnoreCtrlC(false); err != nil {
		h.Log.Errorf("reset ctrl-c handling: %v", err)
	}

	out, closeOut := h.openOutput()
	defer closeOut()
	console := lifecycle.New(out, h.Cfg.StartupWindow)
	defer console.Close()
	console.Starting()

	cmd, err := jvm.Start(h.Cfg, console, console, true)
	if err != nil {
		console.Exited(fmt.Sprintf("start failed: %v", err), false)
		h.Log.Errorf("start JVM: %v", err)
		return true, 1
	}
	h.Log.Infof("JVM started, pid %d", cmd.Process.Pid)

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	running := svc.Status{
		State:   svc.Running,
		Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptPreShutdown,
	}
	status <- running

	for {
		select {
		case err := <-exited:
			// Nobody asked the JVM to stop. Report a failure so SCM recovery
			// actions kick in, even if the JVM exited with 0.
			code, desc := jvm.Exit(cmd, err)
			console.Exited(desc, true)
			h.Log.Errorf("JVM exited unexpectedly, %s", desc)
			if code == 0 {
				code = 1
			}
			return true, code
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown, svc.PreShutdown:
				h.Log.Infof("received %s", cmdName(c.Cmd))
				console.StopRequested()
				h.stop(cmd, exited, console, req, status)
				return false, 0
			}
		}
	}
}

func (h *Handler) stop(cmd *exec.Cmd, exited <-chan error, console *lifecycle.Writer, req <-chan svc.ChangeRequest, status chan<- svc.Status) {
	pending := svc.Status{
		State:      svc.StopPending,
		CheckPoint: 1,
		WaitHint:   uint32((h.Cfg.StopTimeout + 10*time.Second).Milliseconds()),
	}
	status <- pending

	start := time.Now()
	if err := jvm.SendCtrlC(uint32(cmd.Process.Pid)); err != nil {
		h.Log.Errorf("send ctrl-c: %v; killing JVM", err)
		cmd.Process.Kill()
	}

	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	deadline := time.After(h.Cfg.StopTimeout)

	for {
		select {
		case err := <-exited:
			_, desc := jvm.Exit(cmd, err)
			console.Exited(desc, false)
			h.Log.Infof("JVM exited after %s, %s", time.Since(start).Round(time.Millisecond), desc)
			return
		case <-tick.C:
			pending.CheckPoint++
			status <- pending
		case <-deadline:
			h.Log.Errorf("JVM still running after %s; killing it", h.Cfg.StopTimeout)
			cmd.Process.Kill()
			deadline = nil
		case c := <-req:
			// Keep the SCM's control dispatcher from blocking.
			if c.Cmd == svc.Interrogate {
				status <- pending
			}
		}
	}
}

// RunInteractive is for debugging from a terminal. The JVM shares our console,
// so a Ctrl+C in the terminal reaches it directly; we only wait for it. Its
// output goes straight to the terminal. It returns the JVM's exit code.
func RunInteractive(cfg launch.Config, log Logger) (uint32, error) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)

	cmd, err := jvm.Start(cfg, os.Stdout, os.Stderr, false)
	if err != nil {
		return 0, err
	}
	log.Infof("JVM started, pid %d (Ctrl+C to stop)", cmd.Process.Pid)

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	select {
	case err := <-exited:
		code, desc := jvm.Exit(cmd, err)
		log.Infof("JVM exited, %s", desc)
		return code, nil
	case <-sig:
	}

	start := time.Now()
	log.Infof("Ctrl+C, waiting up to %s for the JVM", cfg.StopTimeout)
	var err2 error
	select {
	case err2 = <-exited:
		_, desc := jvm.Exit(cmd, err2)
		log.Infof("JVM exited after %s, %s", time.Since(start).Round(time.Millisecond), desc)
	case <-time.After(cfg.StopTimeout):
		log.Errorf("JVM still running after %s; killing it", cfg.StopTimeout)
		cmd.Process.Kill()
		err2 = <-exited
	}
	code, _ := jvm.Exit(cmd, err2)
	return code, nil
}

func cmdName(c svc.Cmd) string {
	switch c {
	case svc.Stop:
		return "stop"
	case svc.Shutdown:
		return "shutdown"
	case svc.PreShutdown:
		return "preshutdown"
	}
	return fmt.Sprintf("cmd %d", c)
}
