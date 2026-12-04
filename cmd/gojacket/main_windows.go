// Command gojacket runs a JAR as a Windows service.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"golang.org/x/sys/windows/svc"

	"github.com/fiscma/gojacket/internal/jvm"
	"github.com/fiscma/gojacket/internal/launch"
	"github.com/fiscma/gojacket/internal/manage"
	"github.com/fiscma/gojacket/internal/winsvc"
)

const usage = `usage:
  gojacket install --name <name> --jar <path> [--display-name s] [--description s]
                   [--java path] [--jvm-opt opt]... [--workdir dir]
                   [--stop-timeout 30s] [--startup-window 2m] [--start auto|delayed|manual] [-- app args...]
  gojacket start     <name>
  gojacket stop      <name>
  gojacket restart   <name>
  gojacket status    <name>
  gojacket uninstall <name>
  gojacket version`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]

	var err error
	switch cmd {
	case "install":
		err = install(args)
	case "run":
		err = run(args)
	case "start":
		err = withName(cmd, args, manage.Start)
	case "stop":
		err = withName(cmd, args, manage.Stop)
	case "restart":
		err = withName(cmd, args, manage.Restart)
	case "uninstall":
		err = withName(cmd, args, manage.Uninstall)
	case "status":
		err = withName(cmd, args, manage.Status)
	case "version":
		fmt.Println("gojacket", version)
	case "-h", "--help", "help":
		fmt.Println(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s\n", cmd, usage)
		os.Exit(2)
	}

	if err != nil {
		var ee exitError
		var ue usageError
		switch {
		case errors.Is(err, flag.ErrHelp):
			os.Exit(0)
		case errors.As(err, &ee):
			// Already reported.
			os.Exit(int(ee))
		case errors.As(err, &ue):
			fmt.Fprintf(os.Stderr, "gojacket %s: %v\n", cmd, err)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stderr, "gojacket %s: %v\n", cmd, err)
		os.Exit(1)
	}
}

// usageError marks a mistake in the command line, as opposed to a failure.
type usageError string

func (e usageError) Error() string { return string(e) }

// exitError carries an exit code for an error that has already been shown.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func withName(cmd string, args []string, fn func(string) (string, error)) error {
	if len(args) != 1 || args[0] == "" || args[0][0] == '-' {
		return usageError("expected exactly one service name")
	}
	msg, err := fn(args[0])
	if err != nil {
		return err
	}
	if cmd == "status" {
		fmt.Print(msg)
	} else {
		fmt.Println(msg)
	}
	return nil
}

func install(args []string) error {
	var (
		c           launch.Config
		displayName string
		description string
		start       string
	)
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	c.Bind(fs)
	fs.StringVar(&displayName, "display-name", "", "display name (default: the service name)")
	fs.StringVar(&description, "description", "", "service description")
	fs.StringVar(&start, "start", manage.StartAuto, "start type: auto, delayed or manual")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		// The flag package has already printed the error and the flags.
		return exitError(2)
	}
	if err := c.SetAppArgs(fs, args); err != nil {
		return usageError(err.Error())
	}
	if c.Name == "" {
		return usageError("--name is required")
	}
	if err := c.Resolve(); err != nil {
		return err
	}
	if err := manage.Install(manage.InstallOptions{
		Launch:      c,
		DisplayName: displayName,
		Description: description,
		StartType:   start,
	}); err != nil {
		return err
	}
	fmt.Printf("%s installed (start with: gojacket start %s)\n", c.Name, c.Name)
	return nil
}

// run is what the service's binary path invokes. It also works from a
// terminal for debugging.
func run(args []string) error {
	c, err := launch.ParseArgs(args)
	if err != nil {
		return usageError(err.Error())
	}

	isService, err := svc.IsWindowsService()
	if err != nil {
		return err
	}

	if !isService {
		if err := c.Resolve(); err != nil {
			return err
		}
		if err := jvm.KillChildrenOnExit(); err != nil {
			return err
		}
		code, err := winsvc.RunInteractive(c, winsvc.StderrLogger(os.Stderr))
		if err != nil {
			return err
		}
		if code != 0 {
			return exitError(code)
		}
		return nil
	}

	// Open the event log before anything that can fail, and leave resolving
	// the JAR and java to the handler, so failures are reported through the
	// event log and the service's exit code.
	log, closeLog := winsvc.OpenEventLog(c.Name)
	defer closeLog()
	if err := jvm.KillChildrenOnExit(); err != nil {
		log.Errorf("job object: %v", err)
		return err
	}
	if err := winsvc.Run(&winsvc.Handler{Cfg: c, Log: log}); err != nil {
		log.Errorf("%v", err)
		return err
	}
	return nil
}
