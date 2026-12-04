package launch

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

const testExe = `C:\Program Files\gojacket\gojacket.exe`

var roundTripCases = map[string]Config{
	"minimal": {
		Name: "MyApp", Jar: `C:\Services\MyApp\myapp.jar`, Java: `C:\Java\bin\java.exe`,
		Workdir: `C:\Services\MyApp`, StopTimeout: 30 * time.Second,
	},
	"spaces and trailing backslash": {
		Name: "My App", Jar: `C:\My Services\my app.jar`, Java: `C:\Program Files\Java\bin\java.exe`,
		Workdir: `C:\My Services\`, StopTimeout: 90 * time.Second, StartupWindow: 45 * time.Second,
	},
	"jvm opts and app args": {
		Name: "x", Jar: `D:\a.jar`, Java: `D:\j\java.exe`, Workdir: `D:\`,
		StopTimeout: 1500 * time.Millisecond, StartupWindow: 2 * time.Minute,
		JVMOpts: []string{"-Xmx512m", `-Dgreeting="hello world"`, `-Dpath=C:\a b\`, "-Dempty="},
		AppArgs: []string{"--port=8080", "with space", "", `quote"inside`, `C:\dir\`, "--name", "-x"},
	},
	"app arg looks like separator": {
		Name: "x", Jar: "a.jar", Java: "java.exe", Workdir: ".", StopTimeout: time.Minute,
		AppArgs: []string{"--", "--jar", "other.jar"},
	},
}

func TestBinaryPathRoundTrip(t *testing.T) {
	for name, want := range roundTripCases {
		t.Run(name, func(t *testing.T) {
			gotExe, got, err := ParseBinaryPath(BinaryPath(testExe, want))
			if err != nil {
				t.Fatal(err)
			}
			if gotExe != testExe {
				t.Errorf("exe = %q, want %q", gotExe, testExe)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("round trip mismatch\n got: %#v\nwant: %#v", got, want)
			}
		})
	}
}

func TestParseBinaryPathRejectsForeign(t *testing.T) {
	for _, s := range []string{``, `C:\Windows\System32\svchost.exe -k netsvcs`, `"C:\x.exe"`} {
		if _, _, err := ParseBinaryPath(s); err == nil {
			t.Errorf("%q: expected error", s)
		}
	}
}

func TestSplitCommandLine(t *testing.T) {
	cases := map[string][]string{
		`a b  c`:      {"a", "b", "c"},
		`"a b" c`:     {"a b", "c"},
		`a\b "c\\" d`: {`a\b`, `c\`, "d"},
		`"a \"b\" c"`: {`a "b" c`},
		`""`:          {""},
		`x "" y`:      {"x", "", "y"},
	}
	for in, want := range cases {
		if got := SplitCommandLine(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestCommand(t *testing.T) {
	c := Config{Jar: "a.jar", JVMOpts: []string{"-Xmx1g"}, AppArgs: []string{"x", "y"}}
	want := []string{"-Xmx1g", "-jar", "a.jar", "x", "y"}
	if got := c.Command(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestParseArgsRequiresSeparator(t *testing.T) {
	for _, args := range [][]string{
		{"--jar", "a.jar", "stray"},
		{"--jar", "a.jar", "stray", "--", "x"},
		{"--jar", "a.jar", "stray", "--"},
	} {
		if c, err := ParseArgs(args); err == nil {
			t.Errorf("%q: expected error, got %+v", args, c)
		}
	}
	c, err := ParseArgs([]string{"--jar", "a.jar", "--", "x", "--", "y"})
	if err != nil || !reflect.DeepEqual(c.AppArgs, []string{"x", "--", "y"}) {
		t.Errorf("got %+v, %v", c, err)
	}
}

func TestResolveJavaRejectsDirectory(t *testing.T) {
	if _, err := ResolveJava(t.TempDir()); err == nil {
		t.Error("expected error for a directory")
	}
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "app.jar")
	java := filepath.Join(dir, "java.exe")
	for _, f := range []string{jar, java} {
		if err := os.WriteFile(f, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	c := Config{Jar: jar, Java: java, StopTimeout: time.Second}
	if err := c.Resolve(); err != nil {
		t.Fatal(err)
	}
	bad := Config{Jar: jar, Java: java, StopTimeout: time.Second, StartupWindow: -time.Second}
	if err := bad.Resolve(); err == nil {
		t.Error("expected error for negative startup window")
	}
	if c.Workdir != dir {
		t.Errorf("workdir = %q, want %q", c.Workdir, dir)
	}

	c = Config{Jar: filepath.Join(dir, "missing.jar"), Java: java, StopTimeout: time.Second}
	if err := c.Resolve(); err == nil {
		t.Error("expected error for missing jar")
	}

	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, "bin"), 0o755)
	os.WriteFile(filepath.Join(home, "bin", "java.exe"), nil, 0o755)
	t.Setenv("JAVA_HOME", home)
	got, err := ResolveJava("")
	if err != nil || got != filepath.Join(home, "bin", "java.exe") {
		t.Errorf("JAVA_HOME: got %q, %v", got, err)
	}
}

func TestParseArgsStartupWindow(t *testing.T) {
	c, err := ParseArgs([]string{"--jar", "a.jar"})
	if err != nil || c.StartupWindow != DefaultStartupWindow {
		t.Errorf("default: %v, %v", c.StartupWindow, err)
	}
	c, err = ParseArgs([]string{"--jar", "a.jar", "--startup-window", "0"})
	if err != nil || c.StartupWindow != 0 {
		t.Errorf("zero: %v, %v", c.StartupWindow, err)
	}
}
