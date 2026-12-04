package manage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/fiscma/gojacket/internal/launch"
)

// Start types accepted by install.
const (
	StartAuto    = "auto"
	StartDelayed = "delayed"
	StartManual  = "manual"
)

const (
	restartDelay   = 10 * time.Second
	failureReset   = 24 * time.Hour
	preshutdownPad = 10 * time.Second
	startStall     = 30 * time.Second
	stopMargin     = 15 * time.Second
)

// InstallOptions describes a service to register. Launch must already be
// resolved (absolute paths, java found).
type InstallOptions struct {
	Launch      launch.Config
	DisplayName string
	Description string
	StartType   string
}

// serviceConfigPreshutdownInfo is SERVICE_PRESHUTDOWN_INFO, which x/sys
// doesn't define.
type serviceConfigPreshutdownInfo struct {
	PreshutdownTimeout uint32 // milliseconds
}

func connect() (*mgr.Mgr, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, friendly(err, "")
	}
	return m, nil
}

func open(m *mgr.Mgr, name string) (*mgr.Service, error) {
	s, err := m.OpenService(name)
	if err != nil {
		return nil, friendly(err, name)
	}
	return s, nil
}

// friendly rewrites the errors people actually hit.
func friendly(err error, name string) error {
	switch {
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return errors.New("access denied: run as administrator")
	case errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST):
		return fmt.Errorf("service %q is not installed", name)
	case errors.Is(err, windows.ERROR_SERVICE_EXISTS):
		return fmt.Errorf("service %q already exists", name)
	case errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE):
		return fmt.Errorf("service %q is marked for deletion; close any open Services windows or reboot, then retry", name)
	}
	return err
}

// openOurs opens the service and refuses anything that isn't a gojacket
// registration.
func openOurs(m *mgr.Mgr, name string) (*mgr.Service, error) {
	s, err := open(m, name)
	if err != nil {
		return nil, err
	}
	cfg, err := s.Config()
	if err == nil {
		_, _, err = launch.ParseBinaryPath(cfg.BinaryPathName)
	}
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("%s is not a gojacket service", name)
	}
	return s, nil
}

// Install registers the service. Nothing is left behind on failure.
func Install(o InstallOptions) error {
	c := o.Launch
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if exe, err = filepath.Abs(exe); err != nil {
		return err
	}

	m, err := connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()

	if s, err := m.OpenService(c.Name); err == nil {
		s.Close()
		return friendly(windows.ERROR_SERVICE_EXISTS, c.Name)
	} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return friendly(err, c.Name)
	}

	cfg := mgr.Config{
		StartType:    mgr.StartAutomatic,
		ErrorControl: mgr.ErrorNormal,
		DisplayName:  o.DisplayName,
		Description:  o.Description,
	}
	switch o.StartType {
	case StartAuto, "":
	case StartDelayed:
		cfg.DelayedAutoStart = true
	case StartManual:
		cfg.StartType = mgr.StartManual
	default:
		return fmt.Errorf("invalid start type %q (auto, delayed or manual)", o.StartType)
	}
	if cfg.DisplayName == "" {
		cfg.DisplayName = c.Name
	}

	s, err := m.CreateService(c.Name, exe, cfg, append([]string{"run"}, c.Args()...)...)
	if err != nil {
		return friendly(err, c.Name)
	}
	defer s.Close()

	createdSource := false
	switch state, err := sourceState(c.Name); {
	case err != nil:
		s.Delete()
		return fmt.Errorf("check event source: %w", err)
	case state == sourceAbsent:
		if err := eventlog.InstallAsEventCreate(c.Name, eventlog.Info|eventlog.Error); err != nil {
			s.Delete()
			return fmt.Errorf("register event source: %w", err)
		}
		createdSource = true
	case state == sourceForeign:
		fmt.Fprintf(os.Stderr, "warning: event source %q already exists and is not ours; leaving it alone, wrapper messages may not display correctly\n", c.Name)
	}

	if err := configure(s, c); err != nil {
		s.Delete()
		if createdSource {
			eventlog.Remove(c.Name)
		}
		return err
	}
	return nil
}

type sourceKind int

const (
	sourceAbsent  sourceKind = iota
	sourceOurs               // message file is EventCreate.exe: ours or left over from us
	sourceForeign            // registered by something else
)

// sourceState looks at the event source's registry key.
func sourceState(name string) (sourceKind, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Services\EventLog\Application\`+name, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return sourceAbsent, nil
	}
	if err != nil {
		return 0, err
	}
	defer k.Close()
	// Works for REG_SZ and REG_EXPAND_SZ; the value is returned unexpanded,
	// which is fine since only the file name is compared.
	file, _, err := k.GetStringValue("EventMessageFile")
	if err != nil || !strings.HasSuffix(strings.ToLower(strings.TrimSpace(file)), `\eventcreate.exe`) {
		return sourceForeign, nil
	}
	return sourceOurs, nil
}

func configure(s *mgr.Service, c launch.Config) error {
	actions := []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: restartDelay},
		{Type: mgr.ServiceRestart, Delay: restartDelay},
		// SCM repeats the last action once the list runs out, so end with an
		// explicit "do nothing": after the third failure the service stays down.
		{Type: mgr.NoAction},
	}
	if err := s.SetRecoveryActions(actions, uint32(failureReset/time.Second)); err != nil {
		return fmt.Errorf("set recovery actions: %w", err)
	}
	// The wrapper reports a JVM crash as a service-specific exit code, not a
	// process crash. Without this flag recovery wouldn't fire.
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("set recovery on non-crash failures: %w", err)
	}

	info := serviceConfigPreshutdownInfo{
		PreshutdownTimeout: uint32((c.StopTimeout + preshutdownPad).Milliseconds()),
	}
	if err := windows.ChangeServiceConfig2(s.Handle, windows.SERVICE_CONFIG_PRESHUTDOWN_INFO,
		(*byte)(unsafe.Pointer(&info))); err != nil {
		return fmt.Errorf("set preshutdown timeout: %w", err)
	}

	return nil
}

// Start starts the service and waits until it is running.
func Start(name string) (string, error) {
	m, err := connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := openOurs(m, name)
	if err != nil {
		return "", err
	}
	defer s.Close()
	return start(s, name)
}

func start(s *mgr.Service, name string) (string, error) {
	st, err := s.Query()
	if err != nil {
		return "", err
	}
	if st.State == svc.Running {
		return fmt.Sprintf("%s is already running", name), nil
	}
	if st.State == svc.StopPending {
		if err := waitFor(s, svc.Stopped, stopStall(s)); err != nil {
			return "", err
		}
	}
	if err := s.Start(); err != nil {
		return "", friendly(err, name)
	}
	if err := waitFor(s, svc.Running, startStall); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s started", name), nil
}

// Stop stops the service and waits until it has stopped.
func Stop(name string) (string, error) {
	m, err := connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := openOurs(m, name)
	if err != nil {
		return "", err
	}
	defer s.Close()
	return stop(s, name)
}

func stop(s *mgr.Service, name string) (string, error) {
	st, err := s.Query()
	if err != nil {
		return "", err
	}
	if st.State == svc.Stopped {
		return fmt.Sprintf("%s is already stopped", name), nil
	}
	if st.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return "", friendly(err, name)
		}
	}
	if err := waitFor(s, svc.Stopped, stopStall(s)); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s stopped", name), nil
}

// Restart stops (if running) and starts the service.
func Restart(name string) (string, error) {
	m, err := connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := openOurs(m, name)
	if err != nil {
		return "", err
	}
	defer s.Close()
	if _, err := stop(s, name); err != nil {
		return "", err
	}
	if _, err := start(s, name); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s restarted", name), nil
}

// Uninstall stops the service if needed, deletes it and removes its event
// source.
func Uninstall(name string) (string, error) {
	m, err := connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := openOurs(m, name)
	if err != nil {
		return "", err
	}
	defer s.Close()

	if _, err := stop(s, name); err != nil {
		return "", err
	}
	if err := s.Delete(); err != nil {
		return "", friendly(err, name)
	}
	if state, _ := sourceState(name); state != sourceOurs {
		return fmt.Sprintf("%s uninstalled", name), nil
	}
	if err := eventlog.Remove(name); err != nil {
		return fmt.Sprintf("%s uninstalled (event source not removed: %v)", name, err), nil
	}
	return fmt.Sprintf("%s uninstalled", name), nil
}

// Status returns a plain-text report.
func Status(name string) (string, error) {
	m, err := connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := open(m, name)
	if err != nil {
		return "", err
	}
	defer s.Close()

	st, err := s.Query()
	if err != nil {
		return "", err
	}
	cfg, err := s.Config()
	if err != nil {
		return "", err
	}

	out := fmt.Sprintf("name:         %s\nstate:        %s\n", name, stateName(st.State))
	if st.ProcessId != 0 {
		out += fmt.Sprintf("pid:          %d\n", st.ProcessId)
	}
	out += fmt.Sprintf("start:        %s\n", startName(cfg))

	exe, lc, err := launch.ParseBinaryPath(cfg.BinaryPathName)
	if err != nil {
		return out + fmt.Sprintf("binary path:  %s\n", cfg.BinaryPathName), nil
	}
	out += fmt.Sprintf("wrapper:      %s\n", exe)
	out += fmt.Sprintf("jar:          %s\n", lc.Jar)
	out += fmt.Sprintf("java:         %s\n", lc.Java)
	out += fmt.Sprintf("workdir:      %s\n", lc.Workdir)
	out += fmt.Sprintf("stop timeout: %s\n", lc.StopTimeout)
	out += fmt.Sprintf("startup log:  %s\n", lc.StartupWindow)
	for _, o := range lc.JVMOpts {
		out += fmt.Sprintf("jvm opt:      %s\n", o)
	}
	for _, a := range lc.AppArgs {
		out += fmt.Sprintf("app arg:      %s\n", a)
	}
	return out, nil
}

// stopStall is how long a stop may go without visible progress. It follows
// the stop timeout stored in the registration, plus a margin.
func stopStall(s *mgr.Service) time.Duration {
	cfg, err := s.Config()
	if err != nil {
		return 60 * time.Second
	}
	if _, lc, err := launch.ParseBinaryPath(cfg.BinaryPathName); err == nil {
		return lc.StopTimeout + stopMargin
	}
	return 60 * time.Second
}

// waitFor polls until the service reaches want. It gives up when the service
// shows no progress (state change or new check point) for the longer of stall
// and the service's own wait hint.
func waitFor(s *mgr.Service, want svc.State, stall time.Duration) error {
	var lastState svc.State
	var lastCheckPoint uint32
	progress := time.Now()
	for {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		if want == svc.Running && st.State == svc.Stopped {
			return fmt.Errorf("service stopped right after starting (%s); see the event log and the .out.log file", exitDescription(st))
		}
		if st.State != lastState || st.CheckPoint != lastCheckPoint {
			lastState, lastCheckPoint = st.State, st.CheckPoint
			progress = time.Now()
		}
		limit := stall
		if hint := time.Duration(st.WaitHint) * time.Millisecond; hint > limit {
			limit = hint
		}
		if time.Since(progress) > limit {
			return fmt.Errorf("timed out waiting for the service to become %s (currently %s)", stateName(want), stateName(st.State))
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func exitDescription(st svc.Status) string {
	if st.Win32ExitCode == uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR) {
		return fmt.Sprintf("exit code %d", st.ServiceSpecificExitCode)
	}
	return fmt.Sprintf("win32 error %d", st.Win32ExitCode)
}

func stateName(s svc.State) string {
	switch s {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start pending"
	case svc.StopPending:
		return "stop pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue pending"
	case svc.PausePending:
		return "pause pending"
	case svc.Paused:
		return "paused"
	}
	return fmt.Sprintf("unknown (%d)", s)
}

func startName(c mgr.Config) string {
	switch c.StartType {
	case mgr.StartAutomatic:
		if c.DelayedAutoStart {
			return "delayed"
		}
		return "auto"
	case mgr.StartManual:
		return "manual"
	case mgr.StartDisabled:
		return "disabled"
	}
	return fmt.Sprintf("unknown (%d)", c.StartType)
}
