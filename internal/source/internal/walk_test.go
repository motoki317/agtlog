package sourceinternal

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/motoki317/agtlog/internal/model"
)

func TestJSONLLogsPassesOverWhatItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := t.TempDir()
	for _, name := range []string{"a/one.jsonl", "a/skipped/two.jsonl", "a/notes.txt", "locked/three.jsonl", "z/four.jsonl"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	roots := []string{filepath.Join(root, "missing"), root}
	paths, err := JSONLLogs(context.Background(), roots, func(root, path string) bool { return path == filepath.Join(root, "a", "skipped") }, nil)

	if want := []string{filepath.Join(root, "a", "one.jsonl"), filepath.Join(root, "z", "four.jsonl")}; !slices.EqualFunc(paths, want, func(log model.Log, path string) bool { return log.Path == path }) {
		t.Fatalf("JSONLLogs() = %v, want %v", paths, want)
	}
	if err == nil {
		t.Fatalf("JSONLLogs() error = %v, want the locked directory", err)
	}
}
