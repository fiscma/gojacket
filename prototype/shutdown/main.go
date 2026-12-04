//go:build windows

// Command shutdown is a throwaway prototype. It runs a JAR under the Windows
// Service Control Manager and checks the one tricky part of gojacket: stopping
// the JVM gracefully so its shutdown hooks run.
//
// Not part of the gojacket CLI. Delete once the findings are folded in.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

type config struct {
	java    string
	jar     string
	dir     string
	timeout time.Duration
}

func main() {
	var cfg config
	flag.StringVar(&cfg.java, "java", "java", "java executable")
	flag.StringVar(&cfg.jar, "jar", "", "path to the JAR (required)")
	flag.DurationVar(&cfg.timeout, "timeout", 30*time.Second, "grace period before the JVM is killed")
	flag.Parse()
	if cfg.jar == "" {
		flag.Usage()
		os.Exit(2)
	}

	jar, err := filepath.Abs(cfg.jar)
	if err != nil {
		fatal(err)
	}
	cfg.jar = jar
	cfg.dir = filepath.Dir(jar)
	if cfg.java, err = exec.LookPath(cfg.java); err != nil {
		fatal(err)
	}

	logFile, err := os.OpenFile(filepath.Join(cfg.dir, "proto.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fatal(err)
	}
	defer logFile.Close()
	logger := log.New(logFile, "", log.LstdFlags|log.Lmicroseconds)

	isService, err := svc.IsWindowsService()
	if err != nil {
		fatal(err)
	}
	if !isService {
		logger.SetOutput(multiWriter{os.Stderr, logFile})
	}

	if err := killChildrenOnExit(); err != nil {
		logger.Printf("job object: %v", err)
		os.Exit(1)
	}

	if isService {
		// The name is ignored for SERVICE_WIN32_OWN_PROCESS services.
		err = svc.Run("", &service{cfg: cfg, log: logger})
	} else {
		err = runInteractive(cfg, logger)
	}
	if err != nil {
		logger.Print(err)
		os.Exit(1)
	}
}

// startJVM launches java -jar with the JAR's directory as working directory.
// Output goes to jvm.out.log there, which catches anything the JVM prints
// before the application's own logging is set up.
//
// ownConsole gives the JVM a hidden console of its own. A service has no
// console, and Ctrl+C can only be delivered through one.
func startJVM(cfg config, ownConsole bool) (*exec.Cmd, *os.File, error) {
	out, err := os.OpenFile(filepath.Join(cfg.dir, "jvm.out.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, nil, err
	}

	cmd := exec.Command(cfg.java, "-jar", cfg.jar)
	cmd.Dir = cfg.dir
	cmd.Stdout = out
	cmd.Stderr = out
	if ownConsole {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			// Not CREATE_NEW_PROCESS_GROUP: that disables Ctrl+C in the child.
			CreationFlags: windows.CREATE_NEW_CONSOLE,
			HideWindow:    true,
		}
	}
	if err := cmd.Start(); err != nil {
		out.Close()
		return nil, nil, err
	}
	return cmd, out, nil
}

type service struct {
	cfg config
	log *log.Logger
}

func (s *service) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}

	// "Ignore Ctrl+C" is inherited by children. Make sure the JVM doesn't
	// start with it set.
	if err := setIgnoreCtrlC(false); err != nil {
		s.log.Printf("reset ctrl-c handling: %v", err)
	}

	cmd, out, err := startJVM(s.cfg, true)
	if err != nil {
		s.log.Printf("start JVM: %v", err)
		return true, 1
	}
	defer out.Close()
	s.log.Printf("JVM started, pid %d", cmd.Process.Pid)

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
			code := exitCode(err)
			s.log.Printf("JVM exited unexpectedly, exit code %d", code)
			if code == 0 {
				code = 1
			}
			return true, code
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown, svc.PreShutdown:
				s.log.Printf("received %s", cmdName(c.Cmd))
				s.stop(cmd, exited, req, status)
				return false, 0
			}
		}
	}
}

func (s *service) stop(cmd *exec.Cmd, exited <-chan error, req <-chan svc.ChangeRequest, status chan<- svc.Status) {
	pending := svc.Status{
		State:      svc.StopPending,
		CheckPoint: 1,
		WaitHint:   uint32((s.cfg.timeout + 10*time.Second).Milliseconds()),
	}
	status <- pending

	start := time.Now()
	if err := sendCtrlC(uint32(cmd.Process.Pid)); err != nil {
		s.log.Printf("send ctrl-c: %v; killing JVM", err)
		cmd.Process.Kill()
	}

	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	deadline := time.After(s.cfg.timeout)

	for {
		select {
		case err := <-exited:
			s.log.Printf("JVM exited after %s, exit code %d", time.Since(start).Round(time.Millisecond), exitCode(err))
			return
		case <-tick.C:
			pending.CheckPoint++
			status <- pending
		case <-deadline:
			s.log.Printf("JVM still running after %s; killing it", s.cfg.timeout)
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

// runInteractive is for debugging from a terminal. The JVM shares our console,
// so a Ctrl+C in the terminal reaches it directly; we only wait for it.
func runInteractive(cfg config, logger *log.Logger) error {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)

	cmd, out, err := startJVM(cfg, false)
	if err != nil {
		return err
	}
	defer out.Close()
	logger.Printf("JVM started, pid %d (output in jvm.out.log, Ctrl+C to stop)", cmd.Process.Pid)

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	select {
	case err := <-exited:
		logger.Printf("JVM exited, exit code %d", exitCode(err))
		return nil
	case <-sig:
	}

	start := time.Now()
	logger.Printf("Ctrl+C, waiting up to %s for the JVM", cfg.timeout)
	select {
	case err := <-exited:
		logger.Printf("JVM exited after %s, exit code %d", time.Since(start).Round(time.Millisecond), exitCode(err))
	case <-time.After(cfg.timeout):
		logger.Printf("JVM still running after %s; killing it", cfg.timeout)
		cmd.Process.Kill()
		<-exited
	}
	return nil
}

func exitCode(err error) uint32 {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return uint32(ee.ExitCode())
	}
	return 1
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

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

type multiWriter []*os.File

func (m multiWriter) Write(p []byte) (int, error) {
	for _, f := range m {
		f.Write(p)
	}
	return len(p), nil
}
