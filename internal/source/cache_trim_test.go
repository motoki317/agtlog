package source

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func trimFixture(t *testing.T) (registry *Registry, adapter *countingSource, current, previous string) {
	t.Helper()
	cacheDir := t.TempDir()
	adapter = &countingSource{path: filepath.Join(t.TempDir(), "session.jsonl")}
	registry = NewRegistry([]Source{adapter}, Options{Workers: 1, CacheDir: cacheDir})
	current, ok := registry.cacheNamespaceDir(adapter)
	previous, previousOK := registry.cacheNamespaceDir(&countingSource{cacheFingerprint: "test-parser-previous"})
	if !ok || !previousOK {
		t.Fatal("cacheNamespaceDir() rejected a test fingerprint")
	}
	return registry, adapter, current, previous
}

func TestTrimCacheRemovesOtherParsersThenTheLeastRecentlyUsedBeyondTheLimit(t *testing.T) {
	registry, adapter, current, previous := trimFixture(t)
	now := time.Now()
	entry := func(namespace, log string, age time.Duration) string {
		path := filepath.Join(namespace, cacheEntryName(adapter, log))
		writeFileAt(t, path, 3*cacheBlockBytes-1, now.Add(-age))
		return path
	}
	other := entry(previous, "a", time.Minute)
	legacy := entry(filepath.Dir(current), "b", time.Minute) // From before the namespaces.
	oldest := entry(current, "c", 3*time.Hour)
	old := entry(current, "d", 2*time.Hour)
	recent := entry(current, "e", time.Hour)

	registry.trimCache(context.Background(), now, 6*cacheBlockBytes)

	kept := []bool{exists(other), exists(legacy), exists(oldest), exists(old), exists(recent)}
	if want := []bool{false, false, false, true, true}; !slices.Equal(kept, want) {
		t.Fatalf("kept other, legacy, oldest, old, recent = %t; want %t", kept, want)
	}
	if exists(previous) {
		t.Fatal("the empty namespace of the older parser is left")
	}
}

func TestTrimCacheRemovesEntriesOfDeletedAndUnusedLogs(t *testing.T) {
	registry, adapter, current, _ := trimFixture(t)
	now := time.Now()
	gone := filepath.Join(current, cacheEntryName(adapter, "/deleted/session.jsonl"))
	writeFileAt(t, gone, 1, now.Add(-cacheUnusedAge))
	if err := os.WriteFile(adapter.path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	used := filepath.Join(current, cacheEntryName(adapter, adapter.path))
	stamp := now.Add(-cacheUnusedAge)
	if err := os.Chtimes(used, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	// Reading an entry marks its use, however old it is.
	if _, err := registry.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}

	registry.trimCache(context.Background(), now, maxCacheBytes)

	if exists(gone) || !exists(used) {
		t.Fatalf("kept the unused and the used entry = %t, %t; want false, true", exists(gone), exists(used))
	}
	if adapter.parses != 1 {
		t.Fatalf("Parse() called %d times, want the entry reused", adapter.parses)
	}
}

func TestTrimCacheRemovesOnlyItsOwnFiles(t *testing.T) {
	registry, _, current, _ := trimFixture(t)
	cacheDir, long := filepath.Dir(current), time.Now().Add(-10*cacheUnusedAge)
	kept := []string{
		filepath.Join(cacheDir, "pricing.json"),
		filepath.Join(cacheDir, "notes", "0123.json"),
		filepath.Join(current, "notes.txt"),
	}
	for _, path := range kept {
		writeFileAt(t, path, 1, long)
	}

	registry.trimCache(context.Background(), time.Now(), 0)

	for _, path := range kept {
		if !exists(path) {
			t.Errorf("removed %s", path)
		}
	}
}

func TestTrimCacheWhileAnotherProcessDiscovers(t *testing.T) {
	registry, adapter, _, _ := trimFixture(t)
	if err := os.WriteFile(adapter.path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			for range 50 {
				registry.trimCache(context.Background(), time.Now(), 0)
			}
		})
	}
	for range 50 {
		other := NewRegistry([]Source{&countingSource{path: adapter.path}}, registry.options)
		sessions, err := other.Discover(context.Background())
		if err != nil || len(sessions) != 1 {
			t.Fatalf("Discover() = %d sessions, %v; want 1", len(sessions), err)
		}
	}
	group.Wait()
}
