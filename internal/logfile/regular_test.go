package logfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestValidateOpenedClassifiesChanges(t *testing.T) {
	dir := t.TempDir()
	stat := func(path string) os.FileInfo {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	before, other := filepath.Join(dir, "before"), filepath.Join(dir, "other")
	for _, path := range []string{before, other} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info := stat(before)
	if err := validateOpened(before, info, stat(other)); !errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("different regular file: got %v, want ErrIdentityChanged", err)
	}
	if err := validateOpened(before, info, stat(dir)); err == nil || errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("directory: got %v, want a read error, not ErrIdentityChanged", err)
	}
}
