package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
)

// tempRoot returns t.TempDir with symlinks resolved. NewSource stores canonical
// roots, and on macOS t.TempDir lies under the /var → /private/var symlink.
func tempRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSourceFingerprintExcludesPricingPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := NewSource(cost.NewCalculator(cost.Table{"fallback-a": {Input: 1}}), "fallback-a", nil)
	second := NewSource(cost.NewCalculator(cost.Table{"fallback-b": {Input: 2}}), "fallback-b", nil)

	firstFingerprint, err := first.FingerprintContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	secondFingerprint, err := second.FingerprintContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if firstFingerprint != secondFingerprint {
		t.Fatalf("pricing policy changed source fingerprint from %q to %q", firstFingerprint, secondFingerprint)
	}
}

func TestSourceFingerprintStopsForCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	source := testSource(filepath.Join("fictional", "sessions"))
	if _, err := source.FingerprintContext(ctx, filepath.Join("fictional", "rollout.jsonl")); !errors.Is(err, context.Canceled) {
		t.Fatalf("FingerprintContext() error = %v, want context canceled", err)
	}
}

func TestSourceDiscoverReturnsRolloutFiles(t *testing.T) {
	root := filepath.Join("testdata", "sessions")
	source := testSource(root)

	got, err := source.Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	want := []string{
		filepath.Join(root, "2026", "01", "02", "rollout-deltas-only.jsonl"),
		filepath.Join(root, "2026", "01", "02", "rollout-session-main.jsonl"),
	}
	if !slices.EqualFunc(got, want, func(log model.Log, path string) bool { return log.Path == path }) {
		t.Fatalf("Discover() = %v, want %v", got, want)
	}
}

func TestSourceDiscoverIgnoresSymlinkedRolloutFiles(t *testing.T) {
	root := tempRoot(t)
	target := filepath.Join(root, "rollout-target.jsonl")
	if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "rollout-linked.jsonl")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	got, err := testSource(root).Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	want := []string{target}
	if !slices.EqualFunc(got, want, func(log model.Log, path string) bool { return log.Path == path }) {
		t.Fatalf("Discover() = %v, want %v", got, want)
	}
}
