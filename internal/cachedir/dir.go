package cachedir

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Missing components have no file identity until the cache is created.
type resolvedPath struct {
	path, anchor string
	missing      []string
	ancestors    []os.FileInfo // deepest existing component first
}

// Resolve resolves symlinks in cacheDir, and a missing tail resolves
// through its deepest existing ancestor. It reports false if cacheDir or a root
// fails to resolve, or if the cache directory contains or falls inside a root.
// See docs/ADR/20260823-extra-agent-home-directories.md.
func Resolve(cacheDir string, roots []string) (string, bool) {
	cache, err := separate(cacheDir, roots)
	return cache.path, err == nil
}

func separate(path string, roots []string) (resolvedPath, error) {
	cache, err := resolveExistingPath(path)
	if err != nil {
		return resolvedPath{}, err
	}
	for _, name := range roots {
		protected, err := resolveExistingPath(name)
		if err != nil {
			return resolvedPath{}, err
		}
		if cache.contains(protected) || protected.contains(cache) {
			return resolvedPath{}, fmt.Errorf("cache directory %q overlaps protected root %q", path, name)
		}
	}
	return cache, nil
}

func (p resolvedPath) contains(other resolvedPath) bool {
	if len(p.missing) == 0 {
		for _, info := range other.ancestors {
			if os.SameFile(p.ancestors[0], info) {
				return true
			}
		}
		return false
	}
	if !os.SameFile(p.ancestors[0], other.ancestors[0]) || len(p.missing) > len(other.missing) {
		return false
	}
	// Without a directory entry to stat, reject ambiguous case and normalization variants.
	for i, part := range p.missing {
		if !strings.EqualFold(norm.NFD.String(part), norm.NFD.String(other.missing[i])) {
			return false
		}
	}
	return true
}

func resolveExistingPath(path string) (resolvedPath, error) {
	current, err := filepath.Abs(path)
	if err != nil {
		return resolvedPath{}, err
	}
	var p resolvedPath
	for {
		_, err := os.Lstat(current)
		if err == nil {
			p.anchor, err = filepath.EvalSymlinks(current)
			if err != nil {
				return resolvedPath{}, err
			}
			break
		}
		parent := filepath.Dir(current)
		if !os.IsNotExist(err) || parent == current {
			return resolvedPath{}, err
		}
		p.missing = append(p.missing, filepath.Base(current))
		current = parent
	}
	slices.Reverse(p.missing)
	p.path = filepath.Join(append([]string{p.anchor}, p.missing...)...)
	for current = p.anchor; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return resolvedPath{}, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return resolvedPath{}, fmt.Errorf("directory changed: %q", current)
		}
		p.ancestors = append(p.ancestors, info)
		if filepath.Dir(current) == current {
			break
		}
	}
	return p, nil
}

// OpenOrCreate returns a handle to the resolved directory outside the protected roots.
func OpenOrCreate(path string, roots []string) (*os.Root, error) {
	if path == "" {
		return nil, fmt.Errorf("empty cache directory")
	}
	resolved, err := separate(path, roots)
	if err != nil {
		return nil, err
	}
	// Traversal to the existing prefix needs search permission, not directory listing permission.
	root, err := os.OpenRoot(resolved.anchor)
	if err != nil {
		return nil, err
	}
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(resolved.ancestors[0], actual) {
		root.Close()
		return nil, fmt.Errorf("cache directory changed: %q", path)
	}
	for _, name := range resolved.missing {
		if err := root.Mkdir(name, 0o700); err != nil && !os.IsExist(err) {
			root.Close()
			return nil, err
		}
		info, err := root.Lstat(name)
		if err != nil {
			root.Close()
			return nil, err
		}
		if !PrivateDirectory(info) {
			root.Close()
			return nil, fmt.Errorf("unsafe cache directory: %q", name)
		}
		next, err := OpenChild(root, name, info)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	checked, err := separate(path, roots)
	actual, openErr := root.Stat(".")
	if err != nil || len(checked.missing) != 0 || checked.path != resolved.path || openErr != nil || !os.SameFile(checked.ancestors[0], actual) {
		root.Close()
		return nil, fmt.Errorf("cache directory changed: %q", path)
	}
	return root, nil
}

func PrivateDirectory(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink == 0 && info.IsDir() && info.Mode().Perm()&0o022 == 0
}

func OpenChild(root *os.Root, name string, expected os.FileInfo) (*os.Root, error) {
	if !expected.IsDir() || expected.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("not a cache directory: %q", name)
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	actual, err := child.Stat(".")
	if err != nil || !os.SameFile(expected, actual) {
		child.Close()
		return nil, fmt.Errorf("cache directory changed: %q", name)
	}
	return child, nil
}
