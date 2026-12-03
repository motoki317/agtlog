package sourceinternal

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNormalizeRootsKeepsFirstConfiguredRoot(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	missing := filepath.Join(dir, "missing")
	var configured []string
	got := NormalizeRoots([]string{link, missing, dir}, func(root, _ string) {
		configured = append(configured, root)
	})
	if !reflect.DeepEqual(got, []string{dir, missing}) || !reflect.DeepEqual(configured, []string{link, missing}) {
		t.Fatalf("normalized roots = %v, configured roots = %v", got, configured)
	}
}
