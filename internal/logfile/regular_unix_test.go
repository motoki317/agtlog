//go:build unix && (darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package logfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRegularFileGuardRejectsFIFO(t *testing.T) {
	dir := t.TempDir()
	const name = "stream"
	if err := syscall.Mkfifo(filepath.Join(dir, name), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	t.Run("stat rejects FIFO", func(t *testing.T) {
		if _, err := StatRegular(root, name); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("StatRegular on FIFO = %v, want regular-file error", err)
		}
	})

	t.Run("swap before open does not block", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(dir, "before"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before, err := root.Stat("before")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			file, _, err := openRegular(root.OpenFile, name, func(string) (fs.FileInfo, error) { return before, nil })
			if file != nil {
				file.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "changed while opening") {
				t.Fatalf("opening swapped FIFO = %v, want changed-file error", err)
			}
			if errors.Is(err, ErrIdentityChanged) {
				t.Fatalf("opening FIFO reported a regular-file identity change: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("opening a swapped FIFO blocked")
		}
	})
}
