package lifecycle

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

type fake struct {
	out   bytes.Buffer
	fire  func()
	stops int
	d     time.Duration
	w     *Writer
}

func newFake(window time.Duration) *fake {
	f := &fake{}
	clock := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f.w = newWriter(&f.out, window, func() time.Time { return clock },
		func(d time.Duration, fn func()) func() bool {
			f.d, f.fire = d, fn
			return func() bool { f.stops++; return true }
		})
	return f
}

func TestStartupPassThroughThenSuppressed(t *testing.T) {
	f := newFake(2 * time.Minute)
	f.w.Starting()
	f.w.Write([]byte("boot line\n"))
	if f.d != 2*time.Minute {
		t.Fatalf("timer = %s", f.d)
	}
	f.fire() // JVM is silent when the window ends; the marker still appears
	f.w.Write([]byte("hidden\n"))

	got := f.out.String()
	for _, want := range []string{
		"--- gojacket: JVM starting 2026-01-02T03:04:05Z ---\n",
		"boot line\n",
		"--- gojacket: startup window (2m0s) over, console output suppressed until shutdown ---\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hidden") {
		t.Errorf("running output leaked:\n%s", got)
	}
}

func TestZeroWindowCapturesNothing(t *testing.T) {
	f := newFake(0)
	f.w.Starting()
	f.w.Write([]byte("boot\n"))
	if f.fire != nil {
		t.Error("timer started")
	}
	if strings.Contains(f.out.String(), "boot") || strings.Contains(f.out.String(), "window") {
		t.Errorf("unexpected output:\n%s", f.out.String())
	}
}

func TestRequestedStop(t *testing.T) {
	f := newFake(time.Minute)
	f.w.Starting()
	f.fire()
	f.w.Write([]byte("running noise\n"))
	f.w.StopRequested()
	f.w.Write([]byte("hook finished\n"))
	f.w.Exited("exit code 0", false)

	got := f.out.String()
	if strings.Contains(got, "running noise") {
		t.Errorf("ring buffer dumped on requested stop:\n%s", got)
	}
	i := strings.Index(got, "stop requested 2026-01-02T03:04:05Z")
	j := strings.Index(got, "hook finished")
	k := strings.Index(got, "JVM exited, exit code 0")
	if i < 0 || j < i || k < j {
		t.Errorf("wrong order:\n%s", got)
	}
	if strings.Contains(got, "unexpectedly") {
		t.Errorf("unexpected marker on requested stop:\n%s", got)
	}
}

func TestStopDuringStartupCancelsTimer(t *testing.T) {
	f := newFake(time.Minute)
	f.w.Starting()
	f.w.StopRequested()
	f.fire() // late timer must do nothing
	if strings.Contains(f.out.String(), "window") {
		t.Errorf("window marker after stop:\n%s", f.out.String())
	}
	if f.stops == 0 {
		t.Error("timer not cancelled")
	}
}

func TestUnexpectedExitDumpsTail(t *testing.T) {
	f := newFake(time.Minute)
	f.w.Starting()
	f.fire()
	f.w.Write([]byte("tick 1\ntick 2\n"))
	f.w.Write([]byte("tick 3"))
	f.w.Exited("exit code 3", true)

	got := f.out.String()
	want := "--- gojacket: JVM exited unexpectedly, last 21 bytes of console output: ---\n" +
		"tick 1\ntick 2\ntick 3\n" +
		"--- gojacket: JVM exited, exit code 3 ---\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("got:\n%s\nwant suffix:\n%s", got, want)
	}
}

func TestUnexpectedExitDuringStartup(t *testing.T) {
	f := newFake(time.Minute)
	f.w.Starting()
	f.w.Write([]byte("boom\n"))
	f.w.Exited("exit code 1", true)
	got := f.out.String()
	if strings.Count(got, "boom") != 1 || !strings.Contains(got, "during the startup window") ||
		!strings.Contains(got, "JVM exited, exit code 1") {
		t.Errorf("got:\n%s", got)
	}
}

func TestRingKeepsLastBytesFromLineBoundary(t *testing.T) {
	f := newFake(time.Minute)
	f.w.Starting()
	f.fire()
	line := strings.Repeat("x", 99) + "\n" // 100 bytes
	total := RingSize/len(line) + 50
	for i := 0; i < total; i++ {
		f.w.Write([]byte(line))
	}
	f.w.Write([]byte("last\n"))
	f.w.Exited("exit code 2", true)

	got := f.out.String()
	start := strings.Index(got, "console output: ---\n") + len("console output: ---\n")
	end := strings.Index(got, "--- gojacket: JVM exited, exit")
	tail := got[start:end]
	if len(tail) > RingSize || len(tail) < RingSize-len(line) {
		t.Errorf("tail is %d bytes", len(tail))
	}
	if !strings.HasPrefix(tail, strings.Repeat("x", 99)+"\n") || !strings.HasSuffix(tail, "x\nlast\n") {
		t.Errorf("tail does not start at a line boundary or lost the end: %q ... %q", tail[:20], tail[len(tail)-20:])
	}
}

func TestMarkerStartsOnNewLine(t *testing.T) {
	f := newFake(time.Minute)
	f.w.Starting()
	f.w.Write([]byte("boom"))
	f.fire() // window marker lands after an unterminated line
	if !strings.Contains(f.out.String(), "boom\n--- gojacket: startup window") {
		t.Errorf("window marker glued to output:\n%q", f.out.String())
	}

	g := newFake(time.Minute)
	g.w.Starting()
	g.w.Write([]byte("partial"))
	g.w.StopRequested()
	g.w.Write([]byte("tail"))
	g.w.Exited("exit code 0", false)
	got := g.out.String()
	if !strings.Contains(got, "partial\n--- gojacket: stop requested") ||
		!strings.Contains(got, "tail\n--- gojacket: JVM exited") {
		t.Errorf("got %q", got)
	}

	// A line that is already terminated gets no extra blank line.
	h := newFake(time.Minute)
	h.w.Starting()
	h.w.Write([]byte("ok\n"))
	h.w.StopRequested()
	if strings.Contains(h.out.String(), "\n\n") {
		t.Errorf("blank line inserted: %q", h.out.String())
	}
}

func TestRingOversizedWrite(t *testing.T) {
	var r ring
	r.write([]byte(strings.Repeat("a", RingSize+10) + "\nz\n"))
	// The kept 64 KB start mid-line, so everything up to the first newline goes.
	if d := r.dump(); string(d) != "z\n" {
		t.Errorf("dump = %q", d[:min(len(d), 20)])
	}
}

func TestConcurrentWritesAndPhaseChanges(t *testing.T) {
	f := newFake(time.Minute)
	f.w.Starting()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				if n, err := f.w.Write([]byte("line\n")); n != 5 || err != nil {
					t.Errorf("n=%d err=%v", n, err)
				}
			}
		}()
	}
	f.fire()
	f.w.StopRequested()
	wg.Wait()
	f.w.Exited("exit code 0", false)
}
