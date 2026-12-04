// Package rotate provides a size-capped log file writer with one backup.
package rotate

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// retryInterval limits how often a broken file is reopened.
const retryInterval = 5 * time.Second

// Writer appends to a file. When a write would take the file past max bytes,
// the file is renamed to <path>.1 (replacing any earlier backup) and a fresh
// file is started. When the Writer is created, an existing file is rotated
// only if it is already over the cap; otherwise it is appended to, so a crash
// loop doesn't wipe the evidence.
//
// Write never fails because of a rotation or open error. The chunk is dropped
// and the file is reopened on a later write (at most every few seconds), so
// the process feeding the Writer keeps running. Write only fails after Close.
//
// Writer is safe for concurrent use.
type Writer struct {
	path string
	max  int64

	rename func(oldpath, newpath string) error
	open   func(name string, flag int, perm os.FileMode) (*os.File, error)
	now    func() time.Time

	mu       sync.Mutex
	f        *os.File
	size     int64
	closed   bool
	lastTry  time.Time
	lastFail error
}

// New opens the log file, rotating it first if it is over max bytes. max must
// be positive.
func New(path string, max int64) (*Writer, error) {
	return newWriter(path, max, os.Rename, os.OpenFile, time.Now)
}

func newWriter(path string, max int64,
	rename func(string, string) error,
	open func(string, int, os.FileMode) (*os.File, error),
	now func() time.Time,
) (*Writer, error) {
	if max <= 0 {
		return nil, fmt.Errorf("rotate: invalid max size %d", max)
	}
	w := &Writer{path: path, max: max, rename: rename, open: open, now: now}
	if err := w.reopen(); err != nil {
		return nil, err
	}
	if w.size > max {
		if err := w.rotate(); err != nil {
			return nil, err
		}
	}
	return w, nil
}

// Write implements io.Writer.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return 0, os.ErrClosed
	}
	if w.f == nil {
		if w.now().Sub(w.lastTry) < retryInterval {
			return len(p), nil
		}
		if err := w.reopen(); err != nil {
			return len(p), nil
		}
	}
	if w.size > 0 && w.size+int64(len(p)) > w.max {
		if err := w.rotate(); err != nil {
			return len(p), nil
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	if err != nil {
		w.f.Close()
		w.f = nil
		w.lastTry = w.now()
	}
	return len(p), nil
}

// Close closes the file.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// reopen opens the file for appending and records its size. On failure the
// retry timer starts.
func (w *Writer) reopen() error {
	f, err := w.open(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		w.f = nil
		w.lastTry = w.now()
		return err
	}
	var size int64
	if st, err := f.Stat(); err == nil {
		size = st.Size()
	}
	w.f, w.size = f, size
	return nil
}

// rotate closes the current file, moves it to <path>.1 and opens a new one.
// If the rename fails the file is truncated instead, so the cap still holds.
// On failure w.f is nil and the retry timer is running.
func (w *Writer) rotate() error {
	if w.f != nil {
		w.f.Close()
		w.f = nil
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if err := w.rename(w.path, w.path+".1"); err != nil && !os.IsNotExist(err) {
		flags |= os.O_TRUNC
	}
	f, err := w.open(w.path, flags, 0o644)
	if err != nil {
		w.lastTry = w.now()
		return err
	}
	w.f, w.size = f, 0
	return nil
}
