// Package lifecycle decides which of the JVM's console output reaches the log
// file. Applications log to their own files, so the console matters at two
// moments only: startup (before the application's logging is up) and shutdown.
//
// Phases:
//
//	startup   from Starting until the window elapses: output is written through.
//	running   nothing is written; the last 64 KB are kept in memory.
//	stopping  after StopRequested: output is written through until exit.
//
// If the JVM exits without being asked, the in-memory tail is written out
// before the exit marker.
//
// Nothing here is Windows-specific.
package lifecycle

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// RingSize is how much recent output is kept while running.
const RingSize = 64 << 10

type phase int

const (
	idle phase = iota
	startup
	running
	stopping
	done
)

// Writer filters the JVM's output according to the lifecycle. It is safe for
// concurrent use: the process's copy goroutine calls Write while the service
// goroutine switches phases. Write never returns an error.
type Writer struct {
	dst    io.Writer
	window time.Duration

	// Injectable for tests.
	now       func() time.Time
	afterFunc func(d time.Duration, f func()) (stop func() bool)

	mu     sync.Mutex
	atLine bool // the last byte written to dst was '\n' (or nothing was written)
	phase  phase
	stop   func() bool // cancels the startup timer
	ring   ring
}

// New returns a Writer in front of dst. A window of zero skips the startup
// phase: no output is captured until a stop is requested.
func New(dst io.Writer, window time.Duration) *Writer {
	return newWriter(dst, window, time.Now, func(d time.Duration, f func()) func() bool {
		return time.AfterFunc(d, f).Stop
	})
}

func newWriter(dst io.Writer, window time.Duration, now func() time.Time,
	afterFunc func(time.Duration, func()) func() bool) *Writer {
	return &Writer{dst: dst, window: window, now: now, afterFunc: afterFunc, atLine: true}
}

// Starting writes the start marker and begins the startup phase. The end of
// the window is driven by a timer, so the "output suppressed" marker appears
// even if the JVM is silent at that moment.
func (w *Writer) Starting() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.marker("JVM starting %s", w.now().Format(time.RFC3339))
	if w.window <= 0 {
		w.phase = running
		return
	}
	w.phase = startup
	w.stop = w.afterFunc(w.window, w.endStartup)
}

func (w *Writer) endStartup() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.phase != startup {
		return
	}
	w.phase = running
	w.marker("startup window (%s) over, console output suppressed until shutdown", w.window)
}

// Write implements io.Writer.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.phase {
	case startup, stopping:
		w.raw(p)
	case running:
		w.ring.write(p)
	}
	return len(p), nil
}

// StopRequested marks the start of a requested shutdown. From here on output
// is written through. The in-memory tail is dropped.
func (w *Writer) StopRequested() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.phase == done || w.phase == stopping {
		return
	}
	w.cancelTimer()
	w.phase = stopping
	w.ring.reset()
	w.marker("stop requested %s", w.now().Format(time.RFC3339))
}

// Exited records the end of the JVM. desc is the exit description, such as
// "exit code 3". Call it after the process has been waited for, so all of its
// output has been written. For an unexpected exit the tail of the console
// output is written first.
func (w *Writer) Exited(desc string, unexpected bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	was := w.phase
	w.cancelTimer()
	w.phase = done
	if unexpected {
		switch was {
		case running:
			tail := w.ring.dump()
			w.marker("JVM exited unexpectedly, last %d bytes of console output:", len(tail))
			w.raw(tail)
		case startup:
			// Everything the JVM printed is already in the file.
			w.marker("JVM exited unexpectedly during the startup window, console output above")
		}
	}
	w.marker("JVM exited, %s", desc)
	w.ring.reset()
}

// Close cancels the timer without writing anything.
func (w *Writer) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cancelTimer()
	w.phase = done
}

func (w *Writer) cancelTimer() {
	if w.stop != nil {
		w.stop()
		w.stop = nil
	}
}

// raw writes to dst and remembers whether the output ends on a line boundary.
func (w *Writer) raw(p []byte) {
	if len(p) == 0 {
		return
	}
	w.dst.Write(p)
	w.atLine = p[len(p)-1] == '\n'
}

// marker writes a marker line on a line of its own, even if the output so far
// ends in the middle of a line.
func (w *Writer) marker(format string, args ...any) {
	line := fmt.Sprintf("--- gojacket: "+format+" ---\n", args...)
	if !w.atLine {
		line = "\n" + line
	}
	w.raw([]byte(line))
}

// ring keeps the last RingSize bytes written to it.
type ring struct {
	buf     []byte
	next    int  // where the next byte goes
	wrapped bool // buf is full and the oldest byte is at next
}

func (r *ring) write(p []byte) {
	if len(p) >= RingSize {
		p = p[len(p)-RingSize:]
		r.buf = append(r.buf[:0], p...)
		r.next, r.wrapped = 0, true
		return
	}
	if r.buf == nil {
		r.buf = make([]byte, 0, RingSize)
	}
	for len(p) > 0 {
		if !r.wrapped {
			room := RingSize - len(r.buf)
			n := min(room, len(p))
			r.buf = append(r.buf, p[:n]...)
			p = p[n:]
			if len(r.buf) == RingSize {
				r.wrapped, r.next = true, 0
			}
			continue
		}
		n := copy(r.buf[r.next:], p)
		p = p[n:]
		r.next = (r.next + n) % RingSize
	}
}

// dump returns the buffered bytes, oldest first, always ending in a newline.
// If older output was overwritten, the start is cut to the first line
// boundary so the text doesn't begin mid-line.
func (r *ring) dump() []byte {
	var out []byte
	if r.wrapped {
		out = append(out, r.buf[r.next:]...)
		out = append(out, r.buf[:r.next]...)
		for i, b := range out {
			if b == '\n' {
				out = out[i+1:]
				break
			}
		}
	} else {
		out = append(out, r.buf...)
	}
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	return out
}

func (r *ring) reset() {
	r.buf, r.next, r.wrapped = nil, 0, false
}
