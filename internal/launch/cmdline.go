package launch

import (
	"errors"
	"strings"
)

// BinaryPath builds the service's binary path the way mgr.CreateService does:
// every element escaped and joined with spaces.
func BinaryPath(exe string, c Config) string {
	s := EscapeArg(exe)
	for _, a := range append([]string{"run"}, c.Args()...) {
		s += " " + EscapeArg(a)
	}
	return s
}

// ParseBinaryPath reads a service binary path back into its executable and
// launch parameters.
func ParseBinaryPath(cmdline string) (exe string, c Config, err error) {
	argv := SplitCommandLine(cmdline)
	if len(argv) < 2 || argv[1] != "run" {
		return "", Config{}, errors.New("not a gojacket service")
	}
	c, err = ParseArgs(argv[2:])
	if err == nil && (c.Name == "" || c.Jar == "") {
		err = errors.New("not a gojacket service")
	}
	return argv[0], c, err
}

// EscapeArg quotes s using the rules of CommandLineToArgvW. It matches
// syscall.EscapeArg, which only exists on Windows.
func EscapeArg(s string) string {
	if s == "" {
		return `""`
	}
	needsBackslash := strings.ContainsAny(s, `"\`)
	hasSpace := strings.ContainsAny(s, " \t")
	if !needsBackslash && !hasSpace {
		return s
	}
	if !needsBackslash {
		return `"` + s + `"`
	}

	var b strings.Builder
	if hasSpace {
		b.WriteByte('"')
	}
	slashes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		default:
			slashes = 0
		case '\\':
			slashes++
		case '"':
			for ; slashes > 0; slashes-- {
				b.WriteByte('\\')
			}
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	if hasSpace {
		for ; slashes > 0; slashes-- {
			b.WriteByte('\\')
		}
		b.WriteByte('"')
	}
	return b.String()
}

// SplitCommandLine splits a Windows command line into arguments using the
// CommandLineToArgvW rules: backslashes are literal unless they precede a
// double quote, and double quotes group.
func SplitCommandLine(s string) []string {
	var args []string
	var cur strings.Builder
	inArg, inQuote := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			n := 0
			for i < len(s) && s[i] == '\\' {
				n++
				i++
			}
			if i < len(s) && s[i] == '"' {
				cur.WriteString(strings.Repeat(`\`, n/2))
				if n%2 == 1 {
					cur.WriteByte('"')
				} else {
					inQuote = !inQuote
				}
			} else {
				cur.WriteString(strings.Repeat(`\`, n))
				i--
			}
			inArg = true
		case c == '"':
			inQuote = !inQuote
			inArg = true
		case (c == ' ' || c == '\t') && !inQuote:
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		default:
			cur.WriteByte(c)
			inArg = true
		}
	}
	if inArg {
		args = append(args, cur.String())
	}
	return args
}
