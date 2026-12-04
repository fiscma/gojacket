package rotate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAppendsWhenUnderCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.out.log")
	if err := os.WriteFile(path, []byte("old run\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := New(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.Write([]byte("new run\n"))

	if got := read(t, path); got != "old run\nnew run\n" {
		t.Errorf("log = %q", got)
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Errorf("unexpected backup: %v", err)
	}
}

func TestRotateOnStartWhenOverCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.out.log")
	os.WriteFile(path+".1", []byte("ancient"), 0o644)
	os.WriteFile(path, []byte("0123456789"), 0o644)
	w, err := New(path, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.Write([]byte("new"))
	if got := read(t, path+".1"); got != "0123456789" {
		t.Errorf(".1 = %q", got)
	}
	if got := read(t, path); got != "new" {
		t.Errorf("log = %q", got)
	}
}

func TestNoFileNoBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.out.log")
	w, err := New(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Errorf("unexpected backup: %v", err)
	}
}

func TestRotateAtSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.out.log")
	w, err := New(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	w.Write([]byte("aaaaaa")) // 6
	w.Write([]byte("bbbb"))   // 10, at the cap
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatal("rotated too early")
	}
	w.Write([]byte("cc")) // would exceed
	if got := read(t, path+".1"); got != "aaaaaabbbb" {
		t.Errorf(".1 = %q", got)
	}
	if got := read(t, path); got != "cc" {
		t.Errorf("log = %q", got)
	}

	// A second rotation overwrites the backup.
	w.Write([]byte(strings.Repeat("d", 8)))
	w.Write([]byte("e"))
	if got := read(t, path+".1"); got != "ccdddddddd" {
		t.Errorf(".1 after second rotation = %q", got)
	}
}

func TestOversizedWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.out.log")
	w, _ := New(path, 4)
	defer w.Close()
	if n, err := w.Write([]byte("0123456789")); err != nil || n != 10 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := read(t, path); got != "0123456789" {
		t.Errorf("log = %q", got)
	}
}

func TestConcurrentWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.out.log")
	w, _ := New(path, 1000)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				w.Write([]byte("0123456789\n"))
			}
		}()
	}
	wg.Wait()
	w.Close()
	for _, p := range []string{path, path + ".1"} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > 1000 {
			t.Errorf("%s is %d bytes, cap is 1000", p, len(b))
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			if line != "0123456789" {
				t.Fatalf("torn line %q in %s", line, p)
			}
		}
	}
}

func TestFailuresNeverFailWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.out.log")
	clock := time.Unix(1000, 0)
	failRename, failOpen := false, false
	w, err := newWriter(path, 10,
		func(a, b string) error {
			if failRename {
				return errors.New("rename denied")
			}
			return os.Rename(a, b)
		},
		func(name string, flag int, perm os.FileMode) (*os.File, error) {
			if failOpen {
				return nil, errors.New("open denied")
			}
			return os.OpenFile(name, flag, perm)
		},
		func() time.Time { return clock },
	)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	w.Write([]byte("aaaaaaaa"))

	// Rename fails: the file is truncated, the write succeeds.
	failRename = true
	if n, err := w.Write([]byte("bbbb")); n != 4 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := read(t, path); got != "bbbb" {
		t.Errorf("after failed rename log = %q", got)
	}

	// Open fails during rotation: the chunk is dropped, Write still succeeds.
	failOpen = true
	if n, err := w.Write([]byte("cccccccc")); n != 8 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	// Within the retry interval nothing is attempted, even if open works again.
	failOpen, failRename = false, false
	if n, err := w.Write([]byte("dd")); n != 2 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := read(t, path); got != "bbbb" {
		t.Errorf("log changed while backing off: %q", got)
	}
	// After the interval the file is reopened and writing resumes.
	clock = clock.Add(retryInterval + time.Second)
	if n, err := w.Write([]byte("ee")); n != 2 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := read(t, path); got != "bbbbee" {
		t.Errorf("after recovery log = %q", got)
	}
}

func TestWriteAfterClose(t *testing.T) {
	w, _ := New(filepath.Join(t.TempDir(), "x"), 10)
	w.Close()
	if _, err := w.Write([]byte("a")); err == nil {
		t.Error("expected error")
	}
}
