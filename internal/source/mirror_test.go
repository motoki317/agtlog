package source

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/motoki317/agtlog/internal/model"
)

func TestBuildSessionSnapshotCollapsesExactMirrorsBeforeLinking(t *testing.T) {
	directory := t.TempDir()
	content := []byte("shared fictional rollout\n")
	newSession := func(name string) *model.Session {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return &model.Session{
			ID: "thread-shared", Agent: model.AgentCodex, Path: path, SourceSize: int64(len(content)), Messages: 1,
			Events: []model.Event{{RecordRef: model.RecordRef{Path: path}}},
		}
	}
	first := newSession("a.jsonl")
	middle := newSession("m.jsonl")
	last := newSession("z.jsonl")
	orders := [][]*model.Session{
		{last, middle, first},
		{middle, first, last},
		{first, last, middle},
	}
	for _, order := range orders {
		sessions, err := buildSessionSnapshotContext(context.Background(), order)
		if err != nil {
			t.Fatal(err)
		}
		if len(sessions) != 1 || sessions[0].Path != first.Path {
			t.Fatalf("snapshot sessions = %#v, want lexical-path mirror winner", sessions)
		}
	}
}

func TestBuildSessionSnapshotKeepsSameIdentityWithDifferentBytes(t *testing.T) {
	directory := t.TempDir()
	newSession := func(name, content string) *model.Session {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return &model.Session{
			ID: "thread-shared", Agent: model.AgentCodex, Path: path, SourceSize: int64(len(content)), Title: "Same parsed state", Messages: 1,
		}
	}
	first := newSession("a.jsonl", "assistant text alpha\n")
	second := newSession("z.jsonl", "assistant text bravo\n")

	sessions, err := buildSessionSnapshotContext(context.Background(), []*model.Session{first, second})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Fatalf("snapshot sessions = %#v, want distinct source bytes retained", sessions)
	}
}

func TestLogicalMirrorsFollowNewCopies(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a.db", "one"), filepath.Join(root, "b.db", "one")
	first := &model.Session{Agent: "database", Path: a, ID: "one", SourceVersion: "v1", SourceDigest: [32]byte{1}}
	second := *first
	second.Path, second.SourceVersion = b, "v2"
	adapter := &mirroredFollowSource{agent: first.Agent, roots: []string{root}, sessions: map[string]*model.Session{a: first}, parses: make(map[string]int)}
	registry := NewRegistry([]Source{adapter}, Options{})
	if _, err := registry.Discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	f, err := registry.Follow(t.Context(), WatchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, tc := range []struct {
		digest  byte
		visible int
	}{{1, 1}, {2, 2}, {1, 1}} {
		copy := second
		copy.SourceDigest[0] = tc.digest
		adapter.set(&copy)
		f.watcher.events <- logChange{Paths: watched(b)}
		got := nextFollowerUpdate(t, f)
		if paths := sessionPathSet(got.Sessions); !paths[a] || len(paths) != tc.visible {
			t.Errorf("digest %d: visible %v", tc.digest, paths)
		}
	}
	if got, err := registry.Discover(t.Context()); err != nil || len(got) != 1 || got[0].Path != a {
		t.Fatalf("discovery did not agree with follow: %v %v", got, err)
	}
}
