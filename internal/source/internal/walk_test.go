package sourceinternal

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestJSONLPathsPassesOverWhatItCannotRead(t *testing.T) {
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
	paths, err := JSONLPaths(context.Background(), roots, func(name string) bool { return name == "skipped" }, nil)

	if want := []string{filepath.Join(root, "a", "one.jsonl"), filepath.Join(root, "z", "four.jsonl")}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("JSONLPaths() = %v, want %v", paths, want)
	}
	if err == nil {
		t.Fatalf("JSONLPaths() error = %v, want the locked directory", err)
	}
}
