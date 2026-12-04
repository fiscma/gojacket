package launch

import (
	"syscall"
	"testing"
)

// EscapeArg is a copy of syscall.EscapeArg so it can be tested on any OS.
// Here, where both exist, make sure they agree.
func TestEscapeArgMatchesSyscall(t *testing.T) {
	samples := []string{"", " ", `"`, `\`, `a b`, `a"b`, `C:\dir\`, `C:\My Dir\`, `x\"y`, "tab\there", `-Dfoo="a b"`}
	for _, c := range roundTripCases {
		samples = append(samples, testExe, c.Name, c.Jar, c.Java, c.Workdir)
		samples = append(samples, c.JVMOpts...)
		samples = append(samples, c.AppArgs...)
	}
	for _, s := range samples {
		if got, want := EscapeArg(s), syscall.EscapeArg(s); got != want {
			t.Errorf("EscapeArg(%q) = %q, syscall.EscapeArg = %q", s, got, want)
		}
	}
}
