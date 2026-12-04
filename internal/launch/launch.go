// Package launch defines the launch parameters stored in a service
// registration. The same code builds the service's command line at install
// time and reads it back for "run" and "status", so the two can't drift.
//
// Nothing here is Windows-specific.
package launch

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// DefaultStopTimeout is how long the JVM gets to shut down before it is killed.
const DefaultStopTimeout = 30 * time.Second

// DefaultStartupWindow is how long the JVM's console output is captured after
// start.
const DefaultStartupWindow = 2 * time.Minute

// Config is everything needed to start the JVM.
type Config struct {
	Name        string
	Jar         string
	Java        string
	Workdir     string
	StopTimeout time.Duration
	// StartupWindow is how long console output is logged after start. Zero
	// disables startup capture.
	StartupWindow time.Duration
	JVMOpts       []string
	AppArgs       []string
}

// StringList is a repeatable string flag.
type StringList []string

func (l *StringList) String() string     { return strings.Join(*l, " ") }
func (l *StringList) Set(v string) error { *l = append(*l, v); return nil }

// Bind registers the launch flags on fs. The values land in c when fs is
// parsed. Arguments after "--" are left in fs.Args(); see SetAppArgs.
func (c *Config) Bind(fs *flag.FlagSet) {
	fs.StringVar(&c.Name, "name", "", "service name")
	fs.StringVar(&c.Jar, "jar", "", "path to the JAR")
	fs.StringVar(&c.Java, "java", "", "path to java.exe (default: JAVA_HOME, then PATH)")
	fs.StringVar(&c.Workdir, "workdir", "", "working directory (default: the JAR's directory)")
	fs.DurationVar(&c.StopTimeout, "stop-timeout", DefaultStopTimeout, "grace period before the JVM is killed")
	fs.DurationVar(&c.StartupWindow, "startup-window", DefaultStartupWindow, "how long JVM console output is logged after start (0 = not at all)")
	fs.Var((*StringList)(&c.JVMOpts), "jvm-opt", "JVM option, repeatable")
}

// SetAppArgs takes the positional arguments left over after parsing args with
// fs. They are only valid after an explicit "--".
func (c *Config) SetAppArgs(fs *flag.FlagSet, args []string) error {
	n := fs.NArg()
	if n == 0 {
		return nil
	}
	// The flag package consumes the "--"; check that it sat right in front of
	// what is left, so a stray positional before it is still an error.
	if i := len(args) - n - 1; i < 0 || args[i] != "--" {
		return fmt.Errorf("unexpected argument %q (application arguments go after --)", fs.Arg(0))
	}
	c.AppArgs = slices.Clone(fs.Args())
	return nil
}

// Args returns the arguments for the "run" command, excluding "run" itself.
func (c Config) Args() []string {
	args := []string{
		"--name", c.Name,
		"--jar", c.Jar,
		"--java", c.Java,
		"--workdir", c.Workdir,
		"--stop-timeout", c.StopTimeout.String(),
		"--startup-window", c.StartupWindow.String(),
	}
	for _, o := range c.JVMOpts {
		args = append(args, "--jvm-opt", o)
	}
	if len(c.AppArgs) > 0 {
		args = append(args, "--")
		args = append(args, c.AppArgs...)
	}
	return args
}

// ParseArgs is the inverse of Args. It prints nothing; the error says what
// was wrong.
func ParseArgs(args []string) (Config, error) {
	var c Config
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c.Bind(fs)
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if err := c.SetAppArgs(fs, args); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Command returns the java arguments: JVM options, then -jar, then the
// application's own arguments.
func (c Config) Command() []string {
	args := slices.Clone(c.JVMOpts)
	args = append(args, "-jar", c.Jar)
	return append(args, c.AppArgs...)
}

// Resolve makes paths absolute and fills in defaults. It checks that the JAR
// exists and that a java executable can be found.
func (c *Config) Resolve() error {
	if c.Jar == "" {
		return errors.New("--jar is required")
	}
	jar, err := filepath.Abs(c.Jar)
	if err != nil {
		return err
	}
	if st, err := os.Stat(jar); err != nil {
		return fmt.Errorf("jar: %w", err)
	} else if st.IsDir() {
		return fmt.Errorf("jar: %s is a directory", jar)
	}
	c.Jar = jar

	if c.Workdir == "" {
		c.Workdir = filepath.Dir(jar)
	} else if c.Workdir, err = filepath.Abs(c.Workdir); err != nil {
		return err
	}
	if st, err := os.Stat(c.Workdir); err != nil {
		return fmt.Errorf("workdir: %w", err)
	} else if !st.IsDir() {
		return fmt.Errorf("workdir: %s is not a directory", c.Workdir)
	}

	if c.StopTimeout <= 0 {
		return errors.New("--stop-timeout must be positive")
	}

	if c.StartupWindow < 0 {
		return errors.New("--startup-window must not be negative")
	}

	java, err := ResolveJava(c.Java)
	if err != nil {
		return err
	}
	c.Java = java
	return nil
}

// ResolveJava returns an absolute path to java: the explicit one if given,
// else %JAVA_HOME%\bin\java.exe, else java on PATH.
func ResolveJava(explicit string) (string, error) {
	if explicit != "" {
		p, err := filepath.Abs(explicit)
		if err != nil {
			return "", err
		}
		if st, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("java: %w", err)
		} else if st.IsDir() {
			return "", fmt.Errorf("java: %s is a directory, expected java.exe", p)
		}
		return p, nil
	}
	if home := os.Getenv("JAVA_HOME"); home != "" {
		p := filepath.Join(home, "bin", "java.exe")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return filepath.Abs(p)
		}
	}
	p, err := exec.LookPath("java")
	if err != nil {
		return "", errors.New("java not found: use --java, set JAVA_HOME, or add java to PATH")
	}
	return filepath.Abs(p)
}
