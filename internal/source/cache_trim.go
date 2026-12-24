package source

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// See docs/ADR/20261224-cache-limit.md for the numbers.
const (
	maxCacheBytes   = 256 << 20
	cacheUnusedAge  = 30 * 24 * time.Hour
	staleTempAge    = 24 * time.Hour
	cacheTouchAfter = 24 * time.Hour
	cacheBlockBytes = 4 << 10
)

func diskBytes(size int64) int64 {
	return (size + cacheBlockBytes - 1) / cacheBlockBytes * cacheBlockBytes
}

type cachedFile struct {
	directory, name string
	size            int64
	used            time.Time
	current         bool // Belongs to a parser of this registry.
}

// TrimCache removes what no run used for a long time. Then it removes entries of
// other parsers, and at last its own, the least recently used first, until the
// cache fits its limit. The modification time of an entry is its last use. Call
// it after a discovery of all agents, which marks what is still in use.
func (r *Registry) TrimCache(ctx context.Context) {
	r.trimCache(ctx, time.Now(), maxCacheBytes)
}

func (r *Registry) trimCache(ctx context.Context, now time.Time, limit int64) {
	root, ok := r.openCacheRoot()
	if !ok {
		return
	}
	defer func() { _ = root.Close() }()

	// Entries from before the namespaces lie in the root itself.
	entries, temps, namespaces := listCacheFiles(root, ".")
	for _, namespace := range namespaces {
		withCacheNamespace(root, namespace, func(opened *os.Root) {
			found, _, _ := listCacheFiles(opened, ".")
			_, unfinished, _ := listCacheFiles(opened, cacheTempDirName)
			for _, file := range found {
				file.directory, file.current = namespace, r.usesNamespace(namespace)
				entries = append(entries, file)
			}
			for _, file := range unfinished {
				file.directory = filepath.Join(namespace, cacheTempDirName)
				temps = append(temps, file)
			}
		})
	}

	var total int64
	for _, file := range append(slices.Clone(entries), temps...) {
		total += file.size
	}
	remove := func(file cachedFile) {
		if ctx.Err() == nil && root.Remove(filepath.Join(file.directory, file.name)) == nil {
			total -= file.size
		}
	}
	for _, file := range temps {
		if now.Sub(file.used) >= staleTempAge {
			remove(file)
		}
	}
	entries = slices.DeleteFunc(entries, func(file cachedFile) bool {
		unused := now.Sub(file.used) >= cacheUnusedAge
		if unused {
			remove(file)
		}
		return unused
	})
	slices.SortFunc(entries, func(a, b cachedFile) int {
		if a.current != b.current {
			if a.current {
				return 1
			}
			return -1
		}
		return a.used.Compare(b.used)
	})
	for _, file := range entries {
		if total <= limit {
			break
		}
		remove(file)
	}
	// Remove fails on a directory that still has an entry.
	for _, namespace := range namespaces {
		if ctx.Err() == nil && !r.usesNamespace(namespace) {
			_ = root.Remove(filepath.Join(namespace, cacheTempDirName))
			_ = root.Remove(namespace)
		}
	}
}

func (r *Registry) usesNamespace(name string) bool {
	return slices.ContainsFunc(r.sources, func(adapter Source) bool {
		namespace, ok := cacheNamespace(adapter)
		return ok && namespace == name
	})
}

func withCacheNamespace(root *os.Root, namespace string, visit func(*os.Root)) {
	info, err := root.Lstat(namespace)
	if err != nil {
		return
	}
	opened, ok := openCacheDirectory(root, namespace, info)
	if !ok {
		return
	}
	defer func() { _ = opened.Close() }()
	visit(opened)
}

// listCacheFiles names only what agtlog itself writes, so that no other file in
// the directory is ever removed.
func listCacheFiles(root *os.Root, path string) (entries, temps []cachedFile, namespaces []string) {
	if path != "." {
		if info, err := root.Lstat(path); err != nil || !info.IsDir() {
			return nil, nil, nil
		}
	}
	directory, err := root.Open(path)
	if err != nil {
		return nil, nil, nil
	}
	defer func() { _ = directory.Close() }()
	names, _ := directory.Readdirnames(-1)
	for _, name := range names {
		isEntry := isCacheEntryName(name)
		isTemp := strings.HasPrefix(name, "summary-") && strings.HasSuffix(name, ".tmp")
		if !isEntry && !isTemp {
			if isCacheNamespaceName(name) {
				namespaces = append(namespaces, name)
			}
			continue
		}
		info, err := root.Lstat(filepath.Join(path, name))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		file := cachedFile{directory: path, name: name, size: diskBytes(info.Size()), used: info.ModTime()}
		if isEntry {
			entries = append(entries, file)
		} else {
			temps = append(temps, file)
		}
	}
	return entries, temps, namespaces
}

func isCacheEntryName(name string) bool {
	hash, ok := strings.CutSuffix(name, ".json")
	if !ok || len(hash) != 64 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}
