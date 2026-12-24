package cachedir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenChildRequiresMatchingDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"first", "second"} {
		if err := root.Mkdir(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := root.Lstat("first")
	if err != nil {
		t.Fatal(err)
	}
	if child, err := OpenChild(root, "second", expected); err == nil {
		child.Close()
		t.Fatal("accepted a different directory")
	}
	child, err := OpenChild(root, "first", expected)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	info, err := child.Stat(".")
	if err != nil || !os.SameFile(info, expected) {
		t.Fatalf("opened directory = %v, err = %v; want first", info, err)
	}
}

func TestSearchOnlyAncestor(t *testing.T) {
	base := t.TempDir()
	owner := filepath.Join(base, "owner")
	if err := os.Mkdir(owner, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(base, 0o700); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.ReadDir(base); err == nil && os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	} else if !os.IsPermission(err) {
		t.Fatalf("ReadDir(search-only ancestor) = %v, want permission denied", err)
	}
	root, err := OpenOrCreate(filepath.Join(owner, "cache"), []string{filepath.Join(owner, "agent")})
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("entry", []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCaseInsensitiveOverlap(t *testing.T) {
	base := t.TempDir()
	home, alias := filepath.Join(base, "Agent"), filepath.Join(base, "agent")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(alias); os.IsNotExist(err) {
		if os.Getenv("REQUIRE_CASE_INSENSITIVE") != "" {
			t.Fatal("fixture requires a case-insensitive volume")
		}
		t.Skip("case-sensitive volume")
	} else if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "existing"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{home, alias},
		{home, filepath.Join(alias, "existing", "logs")},
		{filepath.Join(home, "future"), filepath.Join(alias, "Future", "logs")},
	} {
		for _, paths := range [][2]string{pair, {pair[1], pair[0]}} {
			if _, ok := Resolve(paths[0], []string{paths[1]}); ok {
				t.Errorf("accepted overlap %q and %q", paths[0], paths[1])
			}
		}
	}
	if _, ok := Resolve(filepath.Join(home, "cache"), []string{filepath.Join(alias, "logs")}); !ok {
		t.Fatal("rejected disjoint siblings")
	}
}

func TestResolveRejectsAncestorOfRoot(t *testing.T) {
	dir := t.TempDir()
	if _, ok := Resolve(dir, []string{filepath.Join(dir, "projects")}); ok {
		t.Fatal("accepted a directory that contains a protected root")
	}
}

func TestMissingSuffixOverlap(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "Café")
	child := filepath.Join(base, "CAFE\u0301", "logs")
	for _, pair := range [][2]string{{parent, child}, {child, parent}} {
		if _, ok := Resolve(pair[0], []string{pair[1]}); ok {
			t.Fatal("accepted ambiguous missing prefix")
		}
	}
}

func TestUnresolvedProtectedSymlink(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(base, "link")
	if err := os.Symlink("missing", link); err != nil {
		t.Fatal(err)
	}
	if _, ok := Resolve(filepath.Join(base, "cache"), []string{filepath.Join(link, "agent")}); ok {
		t.Fatal("accepted unresolved protected prefix")
	}
}
