package source

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/claude"
	"github.com/motoki317/agtlog/internal/source/codex"
)

type cancelableRefreshSource struct {
	root        string
	path        string
	started     chan struct{}
	release     chan struct{}
	startedOnce sync.Once
}

type cancelableFingerprintSource struct {
	root        string
	path        string
	started     chan struct{}
	release     chan struct{}
	startedOnce sync.Once
}

type indexedFollowSource struct {
	root                string
	mu                  sync.Mutex
	sessions            map[string]*model.Session
	discoverReplacement *model.Session
	discovers           int
	parses              map[string]int
	failParses          map[string]int
}

type mirroredFollowSource struct {
	agent     model.AgentKind
	roots     []string
	mu        sync.Mutex
	sessions  map[string]*model.Session
	discovers int
	parses    map[string]int
}

type resumableFollowSource struct {
	root       string
	path       string
	mu         sync.Mutex
	inputs     []any
	failNext   bool
	nilNext    bool
	fullParses int
}

type resumableFollowCheckpoint struct {
	generation int
}

func (s *resumableFollowSource) Agent() model.AgentKind { return model.AgentCodex }
func (s *resumableFollowSource) Roots() []string        { return []string{s.root} }
func (*resumableFollowSource) FingerprintContext(context.Context, string) (string, error) {
	return "", nil
}
func (s *resumableFollowSource) CacheFingerprint() string { return "resumable-follow-v1" }
func (s *resumableFollowSource) Discover(context.Context) ([]model.Log, error) {
	return []model.Log{{Path: s.path}}, nil
}
func (s *resumableFollowSource) ParseContext(context.Context, string) (*model.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fullParses++
	return &model.Session{ID: "full", Agent: model.AgentCodex, Path: s.path, Messages: 1}, nil
}
func (s *resumableFollowSource) ParseResumableContext(ctx context.Context, path string, checkpoint any) (*model.Session, any, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputs = append(s.inputs, checkpoint)
	if s.failNext {
		s.failNext = false
		return nil, nil, errors.New("transient resumable failure")
	}
	if s.nilNext {
		s.nilNext = false
		return &model.Session{ID: "resume-without-checkpoint", Agent: model.AgentCodex, Path: path, Messages: 1}, nil, nil
	}
	next := &resumableFollowCheckpoint{generation: len(s.inputs)}
	return &model.Session{ID: fmt.Sprintf("resume-%d", next.generation), Agent: model.AgentCodex, Path: path, Messages: 1}, next, nil
}
func (s *resumableFollowSource) Reprice(*model.Session) {}
func (s *resumableFollowSource) lastInput() (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.inputs) == 0 {
		return nil, false
	}
	return s.inputs[len(s.inputs)-1], true
}

func (s *indexedFollowSource) Agent() model.AgentKind { return model.AgentCodex }
func (s *indexedFollowSource) Roots() []string        { return []string{s.root} }
func (*indexedFollowSource) FingerprintContext(context.Context, string) (string, error) {
	return "", nil
}
func (s *indexedFollowSource) CacheFingerprint() string { return "indexed-follow-v1" }
func (s *indexedFollowSource) Discover(ctx context.Context) ([]model.Log, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discovers++
	if s.discoverReplacement != nil {
		s.sessions[s.discoverReplacement.Path] = s.discoverReplacement
		s.discoverReplacement = nil
	}
	paths := make([]model.Log, 0, len(s.sessions))
	for path := range s.sessions {
		paths = append(paths, model.Log{Path: path})
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i].Path < paths[j].Path })
	return paths, nil
}
func (s *indexedFollowSource) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.parses[path]++
	if s.failParses[path] > 0 {
		s.failParses[path]--
		return nil, errors.New("transient parse failure")
	}
	session := s.sessions[path]
	if session == nil {
		return nil, os.ErrNotExist
	}
	copy := *session
	copy.Messages = 1
	copy.Subagents = append([]*model.Session(nil), session.Subagents...)
	return &copy, nil
}
func (s *indexedFollowSource) Reprice(*model.Session) {}
func (s *indexedFollowSource) set(session *model.Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[session.Path] = session
}
func (s *indexedFollowSource) remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, path)
}
func (s *indexedFollowSource) counts(path string) (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.discovers, s.parses[path]
}

func (s *mirroredFollowSource) Agent() model.AgentKind { return s.agent }
func (s *mirroredFollowSource) Roots() []string        { return append([]string(nil), s.roots...) }
func (*mirroredFollowSource) FingerprintContext(context.Context, string) (string, error) {
	return "", nil
}
func (s *mirroredFollowSource) CacheFingerprint() string { return "mirrored-follow-v1" }
func (s *mirroredFollowSource) Discover(ctx context.Context) ([]model.Log, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discovers++
	paths := make([]model.Log, 0, len(s.sessions))
	for path := range s.sessions {
		paths = append(paths, model.Log{Path: path})
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i].Path < paths[j].Path })
	return paths, nil
}
func (s *mirroredFollowSource) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.parses[path]++
	session := s.sessions[path]
	if session == nil {
		return nil, os.ErrNotExist
	}
	copy := *session
	copy.Messages = 1
	copy.Subagents = append([]*model.Session(nil), session.Subagents...)
	return &copy, nil
}
func (s *mirroredFollowSource) Reprice(*model.Session) {}
func (s *mirroredFollowSource) set(session *model.Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[session.Path] = session
}
func (s *mirroredFollowSource) remove(paths ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, path := range paths {
		delete(s.sessions, path)
	}
}
func (s *mirroredFollowSource) counts(path string) (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.discovers, s.parses[path]
}

func (s *cancelableFingerprintSource) Agent() model.AgentKind { return model.AgentClaude }
func (s *cancelableFingerprintSource) Roots() []string        { return []string{s.root} }
func (s *cancelableFingerprintSource) CacheFingerprint() string {
	return "cancelable-fingerprint-v1"
}
func (s *cancelableFingerprintSource) Discover(context.Context) ([]model.Log, error) {
	return []model.Log{{Path: s.path}}, nil
}
func (s *cancelableFingerprintSource) Parse(string) (*model.Session, error) {
	return &model.Session{Agent: model.AgentClaude, Path: s.path}, nil
}
func (s *cancelableFingerprintSource) ParseContext(context.Context, string) (*model.Session, error) {
	return &model.Session{Agent: model.AgentClaude, Path: s.path}, nil
}
func (s *cancelableFingerprintSource) Reprice(*model.Session) {}
func (s *cancelableFingerprintSource) FingerprintContext(ctx context.Context, _ string) (string, error) {
	s.startedOnce.Do(func() { close(s.started) })
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.release:
		return "released", nil
	}
}

type cancelableSnapshotSource struct {
	root        string
	path        string
	started     chan struct{}
	release     chan struct{}
	startedOnce sync.Once
	parses      atomic.Int32
}

func (s *cancelableSnapshotSource) Agent() model.AgentKind { return model.AgentCodex }
func (s *cancelableSnapshotSource) Roots() []string        { return []string{s.root} }
func (*cancelableSnapshotSource) FingerprintContext(context.Context, string) (string, error) {
	return "", nil
}
func (s *cancelableSnapshotSource) CacheFingerprint() string {
	return "cancelable-snapshot-v1"
}
func (s *cancelableSnapshotSource) Discover(context.Context) ([]model.Log, error) {
	return []model.Log{{Path: s.path}}, nil
}
func (s *cancelableSnapshotSource) Parse(string) (*model.Session, error) {
	s.startedOnce.Do(func() { close(s.started) })
	<-s.release
	return &model.Session{Agent: model.AgentCodex, Path: s.path}, nil
}
func (s *cancelableSnapshotSource) ParseContext(ctx context.Context, _ string) (*model.Session, error) {
	if s.parses.Add(1) == 1 {
		return &model.Session{Agent: model.AgentCodex, Path: s.path}, nil
	}
	s.startedOnce.Do(func() { close(s.started) })
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
		return &model.Session{Agent: model.AgentCodex, Path: s.path}, nil
	}
}
func (s *cancelableSnapshotSource) Reprice(*model.Session) {}

func (s *cancelableRefreshSource) Agent() model.AgentKind { return model.AgentClaude }
func (s *cancelableRefreshSource) Roots() []string        { return []string{s.root} }
func (*cancelableRefreshSource) FingerprintContext(context.Context, string) (string, error) {
	return "", nil
}
func (s *cancelableRefreshSource) CacheFingerprint() string {
	return "cancelable-refresh-v1"
}
func (s *cancelableRefreshSource) Discover(context.Context) ([]model.Log, error) {
	return []model.Log{{Path: s.path}}, nil
}
func (s *cancelableRefreshSource) Parse(string) (*model.Session, error) {
	s.startedOnce.Do(func() { close(s.started) })
	<-s.release
	return &model.Session{Agent: model.AgentClaude, Path: s.path}, nil
}
func (s *cancelableRefreshSource) ParseContext(ctx context.Context, _ string) (*model.Session, error) {
	s.startedOnce.Do(func() { close(s.started) })
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
		return &model.Session{Agent: model.AgentClaude, Path: s.path}, nil
	}
}
func (s *cancelableRefreshSource) Reprice(*model.Session) {}

func watchRoot(t *testing.T, root string) *logWatcher {
	t.Helper()
	registry := NewRegistry([]Source{&countingSource{path: filepath.Join(root, "session.jsonl")}}, Options{})
	watcher, err := newWatcher(context.Background(), registry.scanLogs, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watcher.Close)
	return watcher
}

func nextChange(t *testing.T, watcher *logWatcher) logChange {
	t.Helper()
	select {
	case change := <-watcher.events:
		return change
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a change")
		return logChange{}
	}
}

// The clock of a synctest bubble stands still during file access, so no scan
// sees a log between its creation and its first bytes.
func TestWatcherReportsNewGrownAndRemovedLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "session.jsonl")
		nested := filepath.Join(root, "session", "subagents", "agent.jsonl")
		write := func(path, text string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write(path, "{}\n")
		watcher := watchRoot(t, root)

		write(path+".lock", "")
		write(nested, "{}\n")
		if change := nextChange(t, watcher); !reflect.DeepEqual(change, logChange{Paths: watched(nested)}) {
			t.Fatalf("change = %+v, want only the new log", change)
		}
		write(path, "{}\n{}\n")
		if change := nextChange(t, watcher); !reflect.DeepEqual(change, logChange{Paths: watched(path)}) {
			t.Fatalf("change = %+v, want the grown log", change)
		}
		if err := os.RemoveAll(filepath.Join(root, "session")); err != nil {
			t.Fatal(err)
		}
		if change := nextChange(t, watcher); !reflect.DeepEqual(change, logChange{RemovedPaths: watched(nested)}) {
			t.Fatalf("change = %+v, want the removed log", change)
		}
	})
}

type brokenWalk struct{ *countingSource }

func (*brokenWalk) VisitLogs(context.Context, func(model.Log)) error { return os.ErrPermission }

func watched(paths ...string) []logPath {
	var logs []logPath
	for _, path := range paths {
		logs = append(logs, logPath{path: path})
	}
	return logs
}

func TestWatcherKeepsLogsThatAScanCannotRead(t *testing.T) {
	root := t.TempDir()
	kept, deleted := filepath.Join(root, "kept"), filepath.Join(root, "deleted")
	writeFileAt(t, kept, 1, time.Now())
	adapter := &brokenWalk{&countingSource{path: kept}}
	registry := NewRegistry([]Source{adapter}, Options{})
	known := logVersions{{path: kept}: {Size: 1}, {path: deleted}: {Size: 1}}
	current, err := registry.scanLogs(t.Context(), known)
	if change := known.changeTo(current); err == nil || !reflect.DeepEqual(change, logChange{RemovedPaths: watched(deleted)}) {
		t.Fatalf("change = %+v, want only the removal of the deleted log", change)
	}
}

func TestNewWatcherStopsInitialScanForCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	registry := NewRegistry([]Source{&countingSource{path: filepath.Join(t.TempDir(), "session.jsonl")}}, Options{})
	watcher, err := newWatcher(ctx, registry.scanLogs, 0)
	if watcher != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("newWatcher() = %#v, %v; want nil, context canceled", watcher, err)
	}
}

func TestFollowerReparsesChangedSession(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter := &countingSource{path: path}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1, CacheDir: t.TempDir()})
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("{}\n"); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case update := <-follower.Updates():
		if len(update.Sessions) != 1 || update.Sessions[0].ID != "cached-session" {
			t.Fatalf("update sessions = %#v", update.Sessions)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for parsed session update")
	}
}

func TestFollowerListsTranscriptOnlyWhileItHasMessage(t *testing.T) {
	calculator := cost.NewCalculator(cost.Table{})
	tests := []struct {
		agent                model.AgentKind
		newSource            func(root string) Source
		emptyLog, messageLog string
	}{
		{
			agent: model.AgentClaude,
			newSource: func(root string) Source {
				return claude.NewSource(claude.NewParser(calculator), []string{root})
			},
			emptyLog:   `{"type":"ai-title","aiTitle":"Chart tides","sessionId":"session-tide"}`,
			messageLog: `{"type":"user","timestamp":"2026-01-02T00:00:00Z","sessionId":"session-tide","cwd":"/workspace/harbor","message":{"content":"Chart the tides"}}`,
		},
		{
			agent: model.AgentCodex,
			newSource: func(root string) Source {
				return codex.NewSource(calculator, "gpt-5", []string{root})
			},
			emptyLog:   `{"timestamp":"2026-01-02T00:00:00Z","type":"session_meta","payload":{"id":"thread-tide","cwd":"/workspace/harbor"}}`,
			messageLog: `{"timestamp":"2026-01-02T00:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"Chart the tides"}}`,
		},
	}
	for _, test := range tests {
		t.Run(string(test.agent), func(t *testing.T) {
			root := t.TempDir()
			write := func(name string, lines ...string) string {
				t.Helper()
				path := filepath.Join(root, name)
				if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			path := write("tide.jsonl", test.emptyLog)
			neighbor := write("neighbor.jsonl", test.messageLog)
			registry := NewRegistry([]Source{test.newSource(root)}, Options{Workers: 1})
			if _, err := registry.Discover(t.Context()); err != nil {
				t.Fatal(err)
			}
			follower, err := registry.Follow(t.Context(), WatchOptions{Interval: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			defer follower.Close()

			follower.watcher.events <- logChange{Paths: watched(neighbor, path)}
			update := nextFollowerUpdate(t, follower)
			if listed := sessionPathSet(update.Sessions); !listed[neighbor] || listed[path] || len(update.RemovedPaths) != 0 {
				t.Fatalf("update without a message = %+v, want the neighbor only", update)
			}

			write("tide.jsonl", test.emptyLog, test.messageLog)
			follower.watcher.events <- logChange{Paths: watched(path)}
			if update := nextFollowerUpdate(t, follower); !sessionPathSet(update.Sessions)[path] {
				t.Fatalf("update with the first message = %+v, want the session", update)
			}

			write("tide.jsonl", test.emptyLog)
			// The TUI can discard a manual refresh and keep the row.
			if _, err := registry.Discover(t.Context()); err != nil {
				t.Fatal(err)
			}
			follower.watcher.events <- logChange{Paths: watched(path)}
			update = nextFollowerUpdate(t, follower)
			if sessionPathSet(update.Sessions)[path] || !slices.Equal(update.RemovedPaths, []string{path}) {
				t.Fatalf("update without the message = %+v, want the session removed", update)
			}
		})
	}
}

func TestFollowerReconcilesChangedClaudeMirror(t *testing.T) {
	firstRoot := filepath.Join(t.TempDir(), "a-home")
	secondRoot := filepath.Join(t.TempDir(), "z-home")
	for _, root := range []string{firstRoot, secondRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	firstPath := filepath.Join(firstRoot, "session.jsonl")
	secondPath := filepath.Join(secondRoot, "session.jsonl")
	contents := []byte("identical claude transcript\n")
	for _, path := range []string{firstPath, secondPath} {
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	adapter := &mirroredFollowSource{
		agent: model.AgentClaude,
		roots: []string{firstRoot, secondRoot},
		sessions: map[string]*model.Session{
			firstPath:  {ID: "session-mirror", Agent: model.AgentClaude, Path: firstPath, SourceSize: int64(len(contents)), Cost: model.Cost{USD: 3}},
			secondPath: {ID: "session-mirror", Agent: model.AgentClaude, Path: secondPath, SourceSize: int64(len(contents)), Cost: model.Cost{USD: 3}},
		},
		parses: make(map[string]int),
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	initialDiscoveryDone := make(chan struct{})
	follower, err := registry.Follow(context.Background(), WatchOptions{
		Interval: time.Hour, InitialDiscoveryDone: initialDiscoveryDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()
	follower.watcher.events <- logChange{Paths: watched(secondPath)}
	initial, err := registry.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	close(initialDiscoveryDone)
	if len(initial) != 1 || initial[0].Path != firstPath {
		t.Fatalf("initial sessions = %#v, want lexical mirror winner %s", initial, firstPath)
	}

	update := nextFollowerUpdate(t, follower)
	if len(update.Sessions) != 1 || update.Sessions[0].Path != firstPath || update.Sessions[0].TotalCost().USD != 3 {
		t.Fatalf("mirror refresh = %#v, want one lexical winner with full cost", update.Sessions)
	}
	if discovers, firstParses := adapter.counts(firstPath); discovers != 1 || firstParses != 1 {
		t.Fatalf("mirror refresh calls = %d discoveries, %d winner parses; want 1 and 1", discovers, firstParses)
	}
	if _, secondParses := adapter.counts(secondPath); secondParses != 2 {
		t.Fatalf("changed mirror parses = %d, want initial plus refresh", secondParses)
	}
}

func TestFollowerReconcilesClaudeMirrorAfterDivergenceCycle(t *testing.T) {
	firstRoot := filepath.Join(t.TempDir(), "a-home")
	secondRoot := filepath.Join(t.TempDir(), "z-home")
	for _, root := range []string{firstRoot, secondRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	firstPath := filepath.Join(firstRoot, "session.jsonl")
	secondPath := filepath.Join(secondRoot, "session.jsonl")
	initialContents := []byte("identical claude transcript\n")
	for _, path := range []string{firstPath, secondPath} {
		if err := os.WriteFile(path, initialContents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	newLine := []byte("new mirrored event\n")
	adapter := &mirroredFollowSource{
		agent: model.AgentClaude,
		roots: []string{firstRoot, secondRoot},
		sessions: map[string]*model.Session{
			firstPath:  {ID: "session-mirror", Agent: model.AgentClaude, Path: firstPath, SourceSize: int64(len(initialContents)), Cost: model.Cost{USD: 3}},
			secondPath: {ID: "session-mirror", Agent: model.AgentClaude, Path: secondPath, SourceSize: int64(len(initialContents)), Cost: model.Cost{USD: 3}},
		},
		parses: make(map[string]int),
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	initial, err := registry.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(initial) != 1 || initial[0].Path != firstPath || initial[0].TotalCost().USD != 3 {
		t.Fatalf("initial sessions = %#v, want one lexical winner costing $3", initial)
	}
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()
	visible := map[string]*model.Session{initial[0].Path: initial[0]}

	appendFollowBytes(t, secondPath, newLine)
	adapter.set(&model.Session{
		ID: "session-mirror", Agent: model.AgentClaude, Path: secondPath,
		SourceSize: int64(len(initialContents) + len(newLine)), Cost: model.Cost{USD: 5},
	})
	follower.watcher.events <- logChange{Paths: watched(secondPath)}
	diverged := nextFollowerUpdate(t, follower)
	applyFollowUpdate(visible, diverged)
	if len(visible) != 2 || visible[secondPath] == nil || followCost(visible) != 8 {
		t.Fatalf("diverged visible sessions = %#v costing $%v, want both paths costing $8", visible, followCost(visible))
	}

	appendFollowBytes(t, firstPath, newLine)
	adapter.set(&model.Session{
		ID: "session-mirror", Agent: model.AgentClaude, Path: firstPath,
		SourceSize: int64(len(initialContents) + len(newLine)), Cost: model.Cost{USD: 5},
	})
	follower.watcher.events <- logChange{Paths: watched(firstPath)}
	reconciled := nextFollowerUpdate(t, follower)
	firstBytes, err := os.ReadFile(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	secondBytes, err := os.ReadFile(secondPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstBytes) != string(secondBytes) {
		t.Fatalf("reconciled files differ: %q != %q", firstBytes, secondBytes)
	}
	applyFollowUpdate(visible, reconciled)
	if !reflect.DeepEqual(reconciled.RemovedPaths, []string{secondPath}) {
		t.Fatalf("reconciled removed paths = %v, want collapsed loser %v", reconciled.RemovedPaths, []string{secondPath})
	}
	if len(visible) != 1 || visible[firstPath] == nil || followCost(visible) != 5 {
		t.Fatalf("reconciled visible sessions = %#v costing $%v, want one winner costing $5", visible, followCost(visible))
	}

	secondNewLine := []byte("another distinct event\n")
	appendFollowBytes(t, secondPath, secondNewLine)
	adapter.set(&model.Session{
		ID: "session-mirror", Agent: model.AgentClaude, Path: secondPath,
		SourceSize: int64(len(initialContents) + len(newLine) + len(secondNewLine)), Cost: model.Cost{USD: 7},
	})
	follower.watcher.events <- logChange{Paths: watched(secondPath)}
	rediverged := nextFollowerUpdate(t, follower)
	applyFollowUpdate(visible, rediverged)
	if len(visible) != 2 || visible[secondPath] == nil || followCost(visible) != 12 {
		t.Fatalf("re-diverged visible sessions = %#v costing $%v, want collapsed path restored and total $12", visible, followCost(visible))
	}
}

func TestFollowerPromotesSurvivingClaudeMirrorAfterWinnerRemoval(t *testing.T) {
	firstRoot := filepath.Join(t.TempDir(), "a-home")
	secondRoot := filepath.Join(t.TempDir(), "z-home")
	for _, root := range []string{firstRoot, secondRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	firstPath := filepath.Join(firstRoot, "session.jsonl")
	secondPath := filepath.Join(secondRoot, "session.jsonl")
	contents := []byte("identical claude transcript\n")
	for _, path := range []string{firstPath, secondPath} {
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	adapter := &mirroredFollowSource{
		agent: model.AgentClaude,
		roots: []string{firstRoot, secondRoot},
		sessions: map[string]*model.Session{
			firstPath:  {ID: "session-mirror", Agent: model.AgentClaude, Path: firstPath, SourceSize: int64(len(contents)), Cost: model.Cost{USD: 3}},
			secondPath: {ID: "session-mirror", Agent: model.AgentClaude, Path: secondPath, SourceSize: int64(len(contents)), Cost: model.Cost{USD: 3}},
		},
		parses: make(map[string]int),
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	initialDiscoveryDone := make(chan struct{})
	follower, err := registry.Follow(context.Background(), WatchOptions{
		Interval: time.Hour, InitialDiscoveryDone: initialDiscoveryDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()
	if _, err := registry.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}

	adapter.remove(firstPath)
	if err := os.Remove(firstPath); err != nil {
		t.Fatal(err)
	}
	follower.watcher.events <- logChange{RemovedPaths: watched(firstPath)}
	close(initialDiscoveryDone)
	update := nextFollowerUpdate(t, follower)
	if !reflect.DeepEqual(update.RemovedPaths, []string{firstPath}) {
		t.Fatalf("removed paths = %v, want %v", update.RemovedPaths, []string{firstPath})
	}
	if len(update.Sessions) != 1 || update.Sessions[0].Path != secondPath || update.Sessions[0].TotalCost().USD != 3 {
		t.Fatalf("post-removal sessions = %#v, want promoted survivor with full cost", update.Sessions)
	}
	if discovers, survivorParses := adapter.counts(secondPath); discovers != 1 || survivorParses != 1 {
		t.Fatalf("promotion calls = %d discoveries, %d survivor parses; want 1 and 1", discovers, survivorParses)
	}
}

func TestFollowerPromotesMirroredCodexSidecarGraphAfterWinnerRemoval(t *testing.T) {
	firstRoot := filepath.Join(t.TempDir(), "a#home")
	secondRoot := filepath.Join(t.TempDir(), "z#home")
	for _, root := range []string{firstRoot, secondRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	firstParent := filepath.Join(firstRoot, "parent.jsonl")
	firstChild := filepath.Join(firstRoot, "child.jsonl")
	secondParent := filepath.Join(secondRoot, "parent.jsonl")
	secondChild := filepath.Join(secondRoot, "child.jsonl")
	parentContents := []byte("identical codex parent\n")
	childContents := []byte("identical codex child\n")
	for _, item := range []struct {
		path     string
		contents []byte
	}{
		{firstParent, parentContents}, {secondParent, parentContents},
		{firstChild, childContents}, {secondChild, childContents},
	} {
		if err := os.WriteFile(item.path, item.contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	parent := func(path string) *model.Session {
		return &model.Session{ID: "parent", Agent: model.AgentCodex, Path: path, SourceSize: int64(len(parentContents)), Cost: model.Cost{USD: 4}}
	}
	child := func(path string) *model.Session {
		return &model.Session{ID: "child", ParentID: "parent", Agent: model.AgentCodex, Path: path, SourceSize: int64(len(childContents)), Cost: model.Cost{USD: 2}}
	}
	adapter := &mirroredFollowSource{
		agent: model.AgentCodex,
		roots: []string{firstRoot, secondRoot},
		sessions: map[string]*model.Session{
			firstParent: parent(firstParent), firstChild: child(firstChild),
			secondParent: parent(secondParent), secondChild: child(secondChild),
		},
		parses: make(map[string]int),
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	initialDiscoveryDone := make(chan struct{})
	follower, err := registry.Follow(context.Background(), WatchOptions{
		Interval: time.Hour, InitialDiscoveryDone: initialDiscoveryDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()
	initial, err := registry.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(initial) != 1 || initial[0].Path != firstParent || len(initial[0].Subagents) != 1 || initial[0].TotalCost().USD != 6 {
		t.Fatalf("initial Codex graph = %#v, want one complete lexical winner", initial)
	}
	adapter.remove(firstParent, firstChild)
	for _, path := range []string{firstParent, firstChild} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	follower.watcher.events <- logChange{RemovedPaths: watched(firstChild, firstParent)}
	close(initialDiscoveryDone)
	update := nextFollowerUpdate(t, follower)
	root := sessionWithID(update.Sessions, "parent")
	if len(update.Sessions) != 1 || root == nil || root.Path != secondParent || len(root.Subagents) != 1 || root.Subagents[0].Path != secondChild || root.TotalCost().USD != 6 {
		t.Fatalf("promoted Codex graph = %#v, want one complete surviving graph", update.Sessions)
	}
}

func TestFollowerKeepsNonMirroredClaudeRefreshIncremental(t *testing.T) {
	firstRoot := filepath.Join(t.TempDir(), "a-home")
	secondRoot := filepath.Join(t.TempDir(), "z-home")
	for _, root := range []string{firstRoot, secondRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	changedPath := filepath.Join(firstRoot, "changed.jsonl")
	unrelatedPath := filepath.Join(secondRoot, "unrelated.jsonl")
	for _, path := range []string{changedPath, unrelatedPath} {
		if err := os.WriteFile(path, []byte("unique transcript\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	adapter := &mirroredFollowSource{
		agent: model.AgentClaude,
		roots: []string{firstRoot, secondRoot},
		sessions: map[string]*model.Session{
			changedPath:   {ID: "changed", Agent: model.AgentClaude, Path: changedPath},
			unrelatedPath: {ID: "unrelated", Agent: model.AgentClaude, Path: unrelatedPath},
		},
		parses: make(map[string]int),
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	if _, err := registry.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()

	follower.watcher.events <- logChange{Paths: watched(changedPath)}
	update := nextFollowerUpdate(t, follower)
	if len(update.Sessions) != 1 || update.Sessions[0].Path != changedPath {
		t.Fatalf("incremental update = %#v, want changed session only", update.Sessions)
	}
	if discovers, changedParses := adapter.counts(changedPath); discovers != 1 || changedParses != 2 {
		t.Fatalf("incremental calls = %d discoveries, %d changed parses; want 1 and 2", discovers, changedParses)
	}
	if _, unrelatedParses := adapter.counts(unrelatedPath); unrelatedParses != 1 {
		t.Fatalf("unrelated parses = %d, want initial parse only", unrelatedParses)
	}
}

func TestFollowerKeepsLiveRowAfterStaleMirrorSnapshot(t *testing.T) {
	for _, agent := range []model.AgentKind{model.AgentClaude, model.AgentCodex} {
		t.Run(string(agent), func(t *testing.T) {
			roots := []string{t.TempDir(), t.TempDir()}
			mirror := filepath.Join(roots[0], "mirror.jsonl")
			copyPath := filepath.Join(roots[1], "mirror.jsonl")
			live := filepath.Join(roots[0], "live.jsonl")
			const contents = "{}\n"
			adapter := &mirroredFollowSource{
				agent: agent, roots: roots, parses: make(map[string]int),
				sessions: make(map[string]*model.Session),
			}
			for _, path := range []string{mirror, copyPath} {
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
				adapter.set(&model.Session{Agent: agent, Path: path, ID: "mirror", SourceSize: int64(len(contents))})
			}
			registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
			if sessions, err := registry.Discover(t.Context()); err != nil || len(sessions) != 1 {
				t.Fatalf("initial mirror discovery = %v, %v, want one session", sessions, err)
			}
			follower, err := registry.Follow(t.Context(), WatchOptions{Interval: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			defer follower.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			scanned, release := make(chan struct{}), make(chan struct{})
			manual := registry.WithDiscoveryProgress(func(completed, total int) {
				if total > 0 && completed == total {
					close(scanned)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
			}, nil)
			refreshErr := make(chan error, 1)
			go func() {
				_, err := manual.Discover(ctx)
				refreshErr <- err
			}()
			select {
			case <-scanned:
			case <-ctx.Done():
				t.Fatal("manual refresh did not finish scanning")
			}

			adapter.set(&model.Session{Agent: agent, Path: live, ID: "live"})
			if err := os.WriteFile(live, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			follower.watcher.events <- logChange{Paths: watched(live)}
			if update := nextFollowerUpdate(t, follower); !sessionPathSet(update.Sessions)[live] {
				t.Fatalf("follow did not deliver the new live row: %+v", update)
			}

			close(release)
			if err := <-refreshErr; err != nil {
				t.Fatal(err)
			}
			if registry.followMirrors.current.Load().visiblePaths[live] {
				t.Fatal("manual refresh unexpectedly included the live row")
			}
			follower.watcher.events <- logChange{Paths: watched(mirror)}
			update := nextFollowerUpdate(t, follower)
			if len(update.Sessions) == 0 || slices.Contains(update.RemovedPaths, live) {
				t.Fatalf("mirror rebuild = %+v, want an update without removing the live row", update)
			}
		})
	}
}

func TestFollowerIndexIgnoresConsumerEditsToDeliveredSessions(t *testing.T) {
	firstRoot := filepath.Join(t.TempDir(), "a-home")
	secondRoot := filepath.Join(t.TempDir(), "z-home")
	for _, root := range []string{firstRoot, secondRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	firstMirror := filepath.Join(firstRoot, "mirror.jsonl")
	secondMirror := filepath.Join(secondRoot, "mirror.jsonl")
	soloPath := filepath.Join(firstRoot, "solo.jsonl")
	mirrorContents := []byte("identical claude transcript\n")
	for _, path := range []string{firstMirror, secondMirror} {
		if err := os.WriteFile(path, mirrorContents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(soloPath, []byte("solo transcript\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter := &mirroredFollowSource{
		agent: model.AgentClaude,
		roots: []string{firstRoot, secondRoot},
		sessions: map[string]*model.Session{
			firstMirror:  {ID: "session-mirror", Agent: model.AgentClaude, Path: firstMirror, SourceSize: int64(len(mirrorContents))},
			secondMirror: {ID: "session-mirror", Agent: model.AgentClaude, Path: secondMirror, SourceSize: int64(len(mirrorContents))},
			soloPath:     {ID: "solo", Agent: model.AgentClaude, Path: soloPath, Title: "parsed title"},
		},
		parses: make(map[string]int),
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	if _, err := registry.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()

	follower.watcher.events <- logChange{Paths: watched(soloPath)}
	incremental := nextFollowerUpdate(t, follower)
	if len(incremental.Sessions) != 1 || incremental.Sessions[0].Path != soloPath {
		t.Fatalf("incremental update = %#v, want the solo session only", incremental.Sessions)
	}
	incremental.Sessions[0].Title = "consumer edit"
	incremental.Sessions[0].Path = filepath.Join(firstRoot, "consumer.jsonl")

	follower.watcher.events <- logChange{Paths: watched(secondMirror)}
	snapshot := nextFollowerUpdate(t, follower)
	solo := sessionWithID(snapshot.Sessions, "solo")
	if solo == nil || solo.Title != "parsed title" {
		t.Fatalf("snapshot solo session = %#v, want the parsed title unaffected by the consumer", solo)
	}
}

func TestRefreshMaintainsOpaqueResumableCheckpoints(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter := &resumableFollowSource{root: root, path: path}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1, CacheDir: t.TempDir()})
	followed := make(followedLogs)

	sessions, failed := registry.refresh(context.Background(), watched(path), followed)
	if len(sessions) != 1 || len(failed) != 0 || len(adapter.inputs) != 1 || adapter.inputs[0] != nil || adapter.fullParses != 0 {
		t.Fatalf("first refresh = sessions %#v, failed %v, inputs %#v, full parses %d", sessions, failed, adapter.inputs, adapter.fullParses)
	}
	first, ok := followed[path].checkpoint.(*resumableFollowCheckpoint)
	if !ok {
		t.Fatalf("first checkpoint = %#v", followed[path])
	}
	fingerprint, err := sourceFingerprint(adapter, path)
	if err != nil {
		t.Fatal(err)
	}
	if cached, _, ok := registry.loadCached(adapter, path, fingerprint); !ok || cached.ID != "resume-1" {
		t.Fatalf("resumable cache write-through = session %#v, hit %t", cached, ok)
	}

	sessions, failed = registry.refresh(context.Background(), watched(path), followed)
	if len(sessions) != 1 || len(failed) != 0 || adapter.inputs[1] != first {
		t.Fatalf("second refresh = sessions %#v, failed %v, checkpoint input %#v", sessions, failed, adapter.inputs[1])
	}

	adapter.failNext = true
	sessions, failed = registry.refresh(context.Background(), watched(path), followed)
	if len(sessions) != 0 || !reflect.DeepEqual(failed, watched(path)) {
		t.Fatalf("failed refresh = sessions %#v, failed %v", sessions, failed)
	}
	if followed[path].checkpoint != nil {
		t.Fatal("failed refresh retained its checkpoint")
	}

	sessions, failed = registry.refresh(context.Background(), watched(path), followed)
	if len(sessions) != 1 || len(failed) != 0 || adapter.inputs[len(adapter.inputs)-1] != nil {
		t.Fatalf("retry refresh = sessions %#v, failed %v, checkpoint input %#v", sessions, failed, adapter.inputs[len(adapter.inputs)-1])
	}
	seeded := followed[path].checkpoint
	adapter.nilNext = true
	sessions, failed = registry.refresh(context.Background(), watched(path), followed)
	if len(sessions) != 1 || len(failed) != 0 || adapter.inputs[len(adapter.inputs)-1] != seeded {
		t.Fatalf("checkpointless success = sessions %#v, failed %v, checkpoint input %#v", sessions, failed, adapter.inputs[len(adapter.inputs)-1])
	}
	if followed[path].checkpoint != nil {
		t.Fatal("checkpointless success retained its previous checkpoint")
	}
	followed.drop(watched(path))
	if _, exists := followed[path]; exists {
		t.Fatal("removed path retained its checkpoint")
	}
}

func TestFollowerDropsResumableCheckpointWhenPathIsRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "session.jsonl")
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		adapter := &resumableFollowSource{root: root, path: path}
		registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
		follower, err := registry.Follow(context.Background(), WatchOptions{Interval: 10 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = follower.Close() }()

		appendFollowLog(t, path)
		_ = nextFollowerUpdate(t, follower)
		if input, parsed := adapter.lastInput(); !parsed || input != nil {
			t.Fatalf("first refresh checkpoint input = %#v (parsed %t), want nil", input, parsed)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		removed := nextFollowerUpdate(t, follower)
		if !reflect.DeepEqual(removed.RemovedPaths, []string{path}) {
			t.Fatalf("removed paths = %v, want %v", removed.RemovedPaths, []string{path})
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = nextFollowerUpdate(t, follower)
		if input, _ := adapter.lastInput(); input != nil {
			t.Fatalf("recreated path received stale checkpoint %#v", input)
		}
	})
}

type preparedRefreshSource struct {
	*indexedFollowSource
	targets  map[string]string
	batches  int
	observed []int
}

func (s *preparedRefreshSource) PrepareDiscoveryContext(ctx context.Context) (context.Context, error) {
	if ctx.Value(s) != nil {
		return ctx, nil
	}
	s.batches++
	return context.WithValue(ctx, s, s.batches), nil
}

func (s *preparedRefreshSource) observe(ctx context.Context) {
	batch, _ := ctx.Value(s).(int)
	s.observed = append(s.observed, batch)
}

func (s *preparedRefreshSource) AffectedPathContext(ctx context.Context, path string) (string, error) {
	s.observe(ctx)
	if target := s.targets[path]; target != "" {
		return target, nil
	}
	return path, nil
}

func (s *preparedRefreshSource) FingerprintContext(ctx context.Context, _ string) (string, error) {
	s.observe(ctx)
	return "unchanged", nil
}

func (s *preparedRefreshSource) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	s.observe(ctx)
	return s.indexedFollowSource.ParseContext(ctx, path)
}

func (s *preparedRefreshSource) Discover(ctx context.Context) ([]model.Log, error) {
	s.observe(ctx)
	return s.indexedFollowSource.Discover(ctx)
}

func TestFollowerSharesOnePreparedContextPerBatch(t *testing.T) {
	root := t.TempDir()
	parentPath, childPath := filepath.Join(root, "parent.jsonl"), filepath.Join(root, "child.jsonl")
	removedPath, copyPath := filepath.Join(root, "removed.jsonl"), filepath.Join(root, "copy.jsonl")
	parent := model.Session{Agent: model.AgentCodex, ID: "parent", Path: parentPath}
	child := model.Session{Agent: model.AgentCodex, ID: "child", Path: childPath}
	adapter := &preparedRefreshSource{
		indexedFollowSource: &indexedFollowSource{
			root: root, parses: make(map[string]int),
			sessions: map[string]*model.Session{
				parentPath:  &parent,
				childPath:   &child,
				removedPath: {Agent: model.AgentCodex, ID: "removed", Path: removedPath},
			},
		},
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	follower, err := registry.Follow(t.Context(), WatchOptions{Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer follower.Close()

	follower.watcher.events <- logChange{Paths: watched(parentPath)}
	initial := nextFollowerUpdate(t, follower)
	if paths := sessionPathSet(initial.Sessions); !paths[parentPath] || !paths[childPath] || !paths[removedPath] {
		t.Fatalf("initial paths = %v, want parent and unclaimed child plus the row to remove", paths)
	}
	if adapter.batches != 1 || slices.ContainsFunc(adapter.observed, func(batch int) bool { return batch != 1 }) {
		t.Fatalf("initial discovery and refresh used contexts %v across %d preparations", adapter.observed, adapter.batches)
	}
	adapter.observed = nil

	child.ParentID = parent.ID
	adapter.set(&model.Session{Agent: model.AgentCodex, ID: parent.ID, Path: parentPath, Subagents: []*model.Session{&child}})
	adapter.remove(removedPath)
	adapter.targets = map[string]string{childPath: parentPath, copyPath: parentPath}
	follower.watcher.events <- logChange{Paths: watched(parentPath, copyPath), RemovedPaths: watched(removedPath)}
	update := nextFollowerUpdate(t, follower)
	if !slices.Contains(update.RemovedPaths, childPath) || !slices.Contains(update.RemovedPaths, removedPath) {
		t.Fatalf("batch removals = %v, want both claimed child and removed transcript", update.RemovedPaths)
	}
	if adapter.batches != 2 || slices.ContainsFunc(adapter.observed, func(batch int) bool { return batch != 2 }) {
		t.Fatalf("batch contexts = %v across %d preparations, want only 2 across 2", adapter.observed, adapter.batches)
	}
}

type claimingFollowSource struct {
	*indexedFollowSource
	parent, child string
	claimed       atomic.Bool
}

func (s *claimingFollowSource) Agent() model.AgentKind { return model.AgentAgy }

func (s *claimingFollowSource) AffectedPathContext(_ context.Context, path string) (string, error) {
	if path == s.child && s.claimed.Load() {
		return s.parent, nil
	}
	return path, nil
}

func (s *claimingFollowSource) Discover(ctx context.Context) ([]model.Log, error) {
	paths, err := s.indexedFollowSource.Discover(ctx)
	if s.claimed.Load() {
		paths = slices.DeleteFunc(paths, func(log model.Log) bool { return log.Path == s.child })
	}
	return paths, err
}

func TestFollowerRemovesClaimedChildFromSnapshot(t *testing.T) {
	for _, name := range []string{"codex-index", "manual-refresh-with-codex-index", "mirror-index"} {
		t.Run(name, func(t *testing.T) {
			mirrored := name == "mirror-index"
			manual := name == "manual-refresh-with-codex-index"
			codexRoot, agyRoot := t.TempDir(), t.TempDir()
			codexPath := filepath.Join(codexRoot, "codex.jsonl")
			parentPath, childPath := filepath.Join(agyRoot, "parent.jsonl"), filepath.Join(agyRoot, "child.jsonl")
			mirrorPath := filepath.Join(agyRoot, "mirror.jsonl")
			for _, path := range []string{codexPath, parentPath, childPath, mirrorPath} {
				if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			parent := model.Session{ID: "parent", Agent: model.AgentAgy, Path: parentPath, Cost: model.Cost{USD: 1}}
			child := model.Session{ID: "child", Agent: model.AgentAgy, Path: childPath, Cost: model.Cost{USD: 2}}
			agy := &claimingFollowSource{
				indexedFollowSource: &indexedFollowSource{
					root: agyRoot, sessions: map[string]*model.Session{parentPath: &parent, childPath: &child},
					parses: make(map[string]int),
				},
				parent: parentPath, child: childPath,
			}
			adapters := []Source{agy}
			if mirrored {
				copy := child
				copy.Path = mirrorPath
				agy.set(&copy)
			} else {
				adapters = append(adapters, &indexedFollowSource{
					root: codexRoot, parses: make(map[string]int),
					sessions: map[string]*model.Session{
						codexPath: {ID: "codex", Agent: model.AgentCodex, Path: codexPath},
					},
				})
			}
			registry := NewRegistry(adapters, Options{Workers: 1})
			follower, err := registry.Follow(t.Context(), WatchOptions{Interval: 10 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			defer follower.Close()

			var initial []*model.Session
			if mirrored {
				initial, err = registry.Discover(t.Context())
				if err != nil {
					t.Fatal(err)
				}
			} else {
				appendFollowLog(t, codexPath)
				initial = nextFollowerUpdate(t, follower).Sessions
			}
			initialPaths := sessionPathSet(initial)
			if !initialPaths[parentPath] || !initialPaths[childPath] || initialPaths[mirrorPath] || initialPaths[codexPath] == mirrored {
				t.Fatalf("initial top-level paths = %v", initialPaths)
			}

			attachedParent, attachedChild := parent, child
			attachedChild.ParentID = parent.ID
			attachedParent.Subagents = []*model.Session{&attachedChild}
			agy.set(&attachedParent)
			agy.claimed.Store(true)
			wantDiscoveries := 1
			wantRemovals := []string{childPath}
			if manual {
				current, err := registry.Discover(t.Context())
				if err != nil || sessionPathSet(current)[childPath] {
					t.Fatalf("manual discovery left the claimed child top-level: %v, %v", current, err)
				}
				wantDiscoveries++
			}

			appendFollowLog(t, parentPath)
			update := nextFollowerUpdate(t, follower)
			paths := sessionPathSet(update.Sessions)
			if paths[childPath] || paths[mirrorPath] != mirrored || paths[codexPath] == mirrored || !slices.Equal(update.RemovedPaths, wantRemovals) {
				t.Fatalf("top-level paths = %v, removals = %v, want removals %v", paths, update.RemovedPaths, wantRemovals)
			}
			got := sessionWithID(update.Sessions, parent.ID)
			if got == nil || len(got.Subagents) != 1 || got.Subagents[0].Path != childPath || got.TotalCost().USD != 3 {
				t.Fatalf("parent = %+v, want nested child and total cost 3", got)
			}
			if discovers, _ := agy.counts(childPath); discovers != wantDiscoveries {
				t.Fatalf("agy discoveries = %d, want %d", discovers, wantDiscoveries)
			}
		})
	}
}

func TestFollowerReusesIndexedSessionsForCodexSnapshots(t *testing.T) {
	root := t.TempDir()
	parentPath := filepath.Join(root, "root.jsonl")
	childPath := filepath.Join(root, "child.jsonl")
	for _, path := range []string{parentPath, childPath} {
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	parentUpdated := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	childUpdated := parentUpdated.Add(time.Minute)
	adapter := &indexedFollowSource{
		root: root,
		sessions: map[string]*model.Session{
			parentPath: {ID: "root", Agent: model.AgentCodex, Path: parentPath, Title: "root", UpdatedAt: parentUpdated, Cost: model.Cost{USD: 1}},
			childPath:  {ID: "child", ParentID: "root", Agent: model.AgentCodex, Path: childPath, Title: "child", UpdatedAt: childUpdated, Cost: model.Cost{USD: 2}},
		},
		discoverReplacement: &model.Session{
			ID: "root", Agent: model.AgentCodex, Path: parentPath, Title: "discovered root", UpdatedAt: parentUpdated, Cost: model.Cost{USD: 1},
		},
		parses: make(map[string]int),
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 2})
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()

	appendFollowLog(t, parentPath)
	update := nextFollowerUpdate(t, follower)
	parent := sessionWithID(update.Sessions, "root")
	if parent == nil || parent.Title != "discovered root" || len(parent.Subagents) != 1 || parent.Subagents[0].ID != "child" {
		t.Fatalf("first indexed snapshot = %#v, want child nested under root", update.Sessions)
	}
	if !parent.UpdatedAt.Equal(childUpdated) || parent.TotalCost().USD != 3 {
		t.Fatalf("first root roll-up = updated %v, cost %v", parent.UpdatedAt, parent.TotalCost())
	}

	adapter.set(&model.Session{
		ID: "root", Agent: model.AgentCodex, Path: parentPath, Title: "updated root", UpdatedAt: parentUpdated,
		Cost: model.Cost{USD: 1}, Events: []model.Event{{Kind: model.EventAssistantText, Text: "fresh detail"}},
	})
	appendFollowLog(t, parentPath)
	update = nextFollowerUpdate(t, follower)
	parent = sessionWithID(update.Sessions, "root")
	if parent == nil || parent.Title != "updated root" || len(parent.Events) != 1 || len(parent.Subagents) != 1 {
		t.Fatalf("repeated indexed snapshot = %#v, want refreshed root with one child", update.Sessions)
	}
	if !parent.UpdatedAt.Equal(childUpdated) {
		t.Fatalf("repeated root UpdatedAt = %v, want stable child roll-up %v", parent.UpdatedAt, childUpdated)
	}
	if discovers, childParses := adapter.counts(childPath); discovers != 1 || childParses != 1 {
		t.Fatalf("repeated snapshot calls = %d discoveries, %d child parses, want 1 and 1", discovers, childParses)
	}

	newPath := filepath.Join(root, "new-root.jsonl")
	newUpdated := childUpdated.Add(time.Minute)
	adapter.set(&model.Session{ID: "new-root", Agent: model.AgentCodex, Path: newPath, Title: "new root", UpdatedAt: newUpdated, Cost: model.Cost{USD: 4}})
	if err := os.WriteFile(newPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	update = nextFollowerUpdate(t, follower)
	if sessionWithID(update.Sessions, "new-root") == nil {
		t.Fatalf("new session snapshot = %#v, want new root", update.Sessions)
	}
	if discovers, newParses := adapter.counts(newPath); discovers != 1 || newParses != 1 {
		t.Fatalf("new session calls = %d discoveries, %d parses, want 1 and 1", discovers, newParses)
	}

	adapter.remove(childPath)
	if err := os.Remove(childPath); err != nil {
		t.Fatal(err)
	}
	update = nextFollowerUpdate(t, follower)
	parent = sessionWithID(update.Sessions, "root")
	if parent == nil || len(parent.Subagents) != 0 || !parent.UpdatedAt.Equal(parentUpdated) {
		t.Fatalf("post-removal root = %#v, want child removed and parser timestamp restored", parent)
	}
	if !reflect.DeepEqual(update.RemovedPaths, []string{childPath}) {
		t.Fatalf("removed paths = %v, want %v", update.RemovedPaths, []string{childPath})
	}
	if discovers, _ := adapter.counts(childPath); discovers != 1 {
		t.Fatalf("post-removal discoveries = %d, want one initial discovery", discovers)
	}

	adapter.remove(newPath)
	if err := os.Remove(newPath); err != nil {
		t.Fatal(err)
	}
	update = nextFollowerUpdate(t, follower)
	if sessionWithID(update.Sessions, "new-root") != nil || !reflect.DeepEqual(update.RemovedPaths, []string{newPath}) {
		t.Fatalf("removed root update = %#v, want new root absent and its path removed", update)
	}
	if discovers, _ := adapter.counts(newPath); discovers != 1 {
		t.Fatalf("post-root-removal discoveries = %d, want one initial discovery", discovers)
	}
}

func TestFollowerRetriesFailedInitialIndexPaths(t *testing.T) {
	root := t.TempDir()
	parentPath := filepath.Join(root, "root.jsonl")
	childPath := filepath.Join(root, "child.jsonl")
	for _, path := range []string{parentPath, childPath} {
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	adapter := &indexedFollowSource{
		root: root,
		sessions: map[string]*model.Session{
			parentPath: {ID: "root", Agent: model.AgentCodex, Path: parentPath},
			childPath:  {ID: "child", ParentID: "root", Agent: model.AgentCodex, Path: childPath},
		},
		parses:     make(map[string]int),
		failParses: map[string]int{childPath: 1},
	}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()

	appendFollowLog(t, parentPath)
	first := nextFollowerUpdate(t, follower)
	if parent := sessionWithID(first.Sessions, "root"); parent == nil || len(parent.Subagents) != 0 {
		t.Fatalf("initial partial snapshot = %#v, want root without failed child", first.Sessions)
	}

	second := nextFollowerUpdate(t, follower)
	parent := sessionWithID(second.Sessions, "root")
	if parent == nil || len(parent.Subagents) != 1 || parent.Subagents[0].ID != "child" {
		t.Fatalf("retried snapshot = %#v, want recovered child nested under root", second.Sessions)
	}
	if discovers, childParses := adapter.counts(childPath); discovers != 1 || childParses != 2 {
		t.Fatalf("retry calls = %d discoveries, %d child parses, want 1 and 2", discovers, childParses)
	}
}

func TestFollowerRetriesFailedRefreshBeforeInitialIndex(t *testing.T) {
	codexRoot := t.TempDir()
	codexPath := filepath.Join(codexRoot, "rollout.jsonl")
	writeFileAt(t, codexPath, 1, time.Now())
	codex := &indexedFollowSource{
		root: codexRoot,
		sessions: map[string]*model.Session{
			codexPath: {ID: "rollout", Agent: model.AgentCodex, Path: codexPath},
		},
		parses:     make(map[string]int),
		failParses: map[string]int{codexPath: 1},
	}
	registry := NewRegistry([]Source{codex}, Options{Workers: 1})
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()

	follower.watcher.events <- logChange{Paths: watched(codexPath)}
	update := nextFollowerUpdate(t, follower)
	if sessionWithID(update.Sessions, "rollout") == nil {
		t.Fatalf("retried snapshot = %#v, want recovered rollout", update.Sessions)
	}
	if _, parses := codex.counts(codexPath); parses != 3 {
		t.Fatalf("rollout parses = %d, want failed refresh, retry, and discovery", parses)
	}
}

func TestFollowerInitialDiscoverySupersedesRefreshFailures(t *testing.T) {
	codexRoot := t.TempDir()
	failedPath := filepath.Join(codexRoot, "failed.jsonl")
	changedPath := filepath.Join(codexRoot, "changed.jsonl")
	claudeRoot := t.TempDir()
	claudePath := filepath.Join(claudeRoot, "session.jsonl")
	for _, path := range []string{failedPath, changedPath, claudePath} {
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	codex := &indexedFollowSource{
		root: codexRoot,
		sessions: map[string]*model.Session{
			failedPath:  {ID: "failed", Agent: model.AgentCodex, Path: failedPath},
			changedPath: {ID: "changed", Agent: model.AgentCodex, Path: changedPath},
		},
		parses:     make(map[string]int),
		failParses: map[string]int{failedPath: 1},
	}
	claude := &countingSource{path: claudePath}
	registry := NewRegistry([]Source{codex, claude}, Options{Workers: 1})
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()

	follower.watcher.events <- logChange{Paths: watched(failedPath, changedPath)}
	first := nextFollowerUpdate(t, follower)
	if sessionWithID(first.Sessions, "failed") == nil {
		t.Fatalf("initial snapshot = %#v, want failed refresh recovered by discovery", first.Sessions)
	}
	if _, parses := codex.counts(failedPath); parses != 2 {
		t.Fatalf("initial failed path parses = %d, want failed refresh plus discovery", parses)
	}

	follower.watcher.events <- logChange{Paths: []logPath{{source: 1, path: claudePath}}}
	second := nextFollowerUpdate(t, follower)
	if sessionWithID(second.Sessions, "failed") == nil {
		t.Fatalf("later snapshot = %#v, want discovered session retained", second.Sessions)
	}
	if _, parses := codex.counts(failedPath); parses != 2 {
		t.Fatalf("later failed path parses = %d, want no retry after successful discovery", parses)
	}
}

func appendFollowLog(t *testing.T, path string) {
	t.Helper()
	appendFollowBytes(t, path, []byte("{}\n"))
}

func appendFollowBytes(t *testing.T, path string, contents []byte) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func applyFollowUpdate(sessions map[string]*model.Session, update SessionUpdate) {
	for _, path := range update.RemovedPaths {
		delete(sessions, path)
	}
	for _, session := range update.Sessions {
		sessions[session.Path] = session
	}
}

func followCost(sessions map[string]*model.Session) float64 {
	var usd float64
	for _, session := range sessions {
		usd += session.TotalCost().USD
	}
	return usd
}

func nextFollowerUpdate(t *testing.T, follower *Follower) SessionUpdate {
	t.Helper()
	select {
	case update, ok := <-follower.Updates():
		if !ok {
			t.Fatal("follower updates closed")
		}
		return update
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for follower update")
		return SessionUpdate{}
	}
}

func sessionWithID(sessions []*model.Session, id string) *model.Session {
	for _, session := range sessions {
		if session.ID == id {
			return session
		}
	}
	return nil
}

func TestFollowerCloseCancelsRefreshBeforeClosingUpdates(t *testing.T) {
	testFollowerCloseCancellation(t, func(root, path string, started, release chan struct{}) Source {
		return &cancelableRefreshSource{root: root, path: path, started: started, release: release}
	})
}

func TestFollowerCloseCancelsCodexReconciliationBeforeClosingUpdates(t *testing.T) {
	testFollowerCloseCancellation(t, func(root, path string, started, release chan struct{}) Source {
		return &cancelableSnapshotSource{root: root, path: path, started: started, release: release}
	})
}

func TestFollowerCloseCancelsRefreshFingerprintBeforeClosingUpdates(t *testing.T) {
	testFollowerCloseCancellation(t, func(root, path string, started, release chan struct{}) Source {
		return &cancelableFingerprintSource{root: root, path: path, started: started, release: release}
	})
}

func testFollowerCloseCancellation(t *testing.T, newAdapter func(string, string, chan struct{}, chan struct{}) Source) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startedParse := make(chan struct{})
	releaseParse := make(chan struct{})
	adapter := newAdapter(root, path, startedParse, releaseParse)
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()
	defer close(releaseParse)

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("{}\n"); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-startedParse:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for refresh parse")
	}

	closed := make(chan error, 1)
	started := time.Now()
	go func() { closed <- follower.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed >= 100*time.Millisecond {
			t.Fatalf("Follower.Close() took %v, want less than 100ms", elapsed)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Follower.Close() did not cancel follower work within 100ms")
	}
	select {
	case _, ok := <-follower.Updates():
		if ok {
			t.Fatal("Updates() remained open after Follower.Close()")
		}
	default:
		t.Fatal("Updates() was not closed before Follower.Close() returned")
	}
}

func TestFollowerDeliversRemovalOnlyUpdate(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter := &countingSource{path: path}
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1})
	follower, err := registry.Follow(context.Background(), WatchOptions{Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = follower.Close() }()

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	select {
	case update := <-follower.Updates():
		if len(update.Sessions) != 0 || !reflect.DeepEqual(update.RemovedPaths, []string{path}) {
			t.Fatalf("update = %#v, want removal-only update", update)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for removal update")
	}
}

func TestFollowerRetriesWhileIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "rollout.jsonl")
		writeFileAt(t, path, 1, time.Now())
		adapter := &indexedFollowSource{root: root, parses: make(map[string]int), failParses: map[string]int{path: 8},
			sessions: map[string]*model.Session{path: {ID: "rollout", Agent: model.AgentCodex, Path: path}}}
		registry := NewRegistry([]Source{adapter}, Options{})
		done := make(chan struct{})
		follower, err := registry.Follow(t.Context(), WatchOptions{InitialDiscoveryDone: done})
		if err != nil {
			t.Fatal(err)
		}
		defer follower.Close()
		if _, err := registry.Discover(t.Context()); err != nil {
			t.Fatal(err)
		}
		close(done)
		for i, delay := range []int{1, 2, 4, 8, 16, 32, 60, 60} {
			time.Sleep(time.Duration(delay)*time.Second - time.Millisecond)
			synctest.Wait()
			if _, n := adapter.counts(path); n != i+1 {
				t.Fatalf("after %d failures, got %d attempts", i+1, n)
			}
			time.Sleep(time.Millisecond)
		}
		if update := nextFollowerUpdate(t, follower); sessionWithID(update.Sessions, "rollout") == nil {
			t.Fatal("no recovered session")
		}
		_, attempts := adapter.counts(path)
		time.Sleep(2 * time.Minute)
		if _, n := adapter.counts(path); n != attempts {
			t.Fatal("continued retry after recovery")
		}
	})
}

type revisionSource struct {
	*countingSource
	revision atomic.Int64
	fail     atomic.Bool
	gone     atomic.Bool
}

func (s *revisionSource) VisitLogs(ctx context.Context, visit func(model.Log)) error {
	if s.fail.Load() {
		return errors.New("unavailable")
	}
	visit(model.Log{Path: s.path, Revision: fmt.Sprint(s.revision.Load())})
	return ctx.Err()
}

func TestPollComparesLogicalRevision(t *testing.T) {
	adapter := &revisionSource{countingSource: &countingSource{path: "db/entry"}}
	registry := NewRegistry([]Source{adapter}, Options{})
	before, _ := registry.scanLogs(t.Context(), nil)
	adapter.revision.Add(1)
	after, _ := registry.scanLogs(t.Context(), nil)
	if len(before.changeTo(after).Paths) != 1 || len(after.changeTo(after).Paths) != 0 {
		t.Fatal("expected only the revision change to trigger a refresh")
	}
}

func (s *revisionSource) LogRemoved(context.Context, string) bool { return s.gone.Load() }

func TestFollowerKeepsLogicalLogsDuringPartialScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		adapter := &revisionSource{countingSource: &countingSource{path: filepath.Join(t.TempDir(), "db", "one")}}
		registry := NewRegistry([]Source{adapter}, Options{})
		f, err := registry.Follow(t.Context(), WatchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		adapter.fail.Store(true)
		time.Sleep(1500 * time.Millisecond)
		select {
		case update := <-f.Updates():
			t.Fatalf("false removal %+v", update)
		default:
		}
		adapter.gone.Store(true)
		if got := nextFollowerUpdate(t, f).RemovedPaths; !slices.Equal(got, []string{adapter.path}) {
			t.Fatalf("removals: %v", got)
		}
	})
}

func TestFollowerRoutesChangesByReportingAdapter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		other := &countingSource{path: filepath.Join(root, "other.jsonl")}
		adapter := &revisionSource{countingSource: &countingSource{path: filepath.Join(root, "db", "one")}}
		registry := NewRegistry([]Source{other, adapter}, Options{})
		f, err := registry.Follow(t.Context(), WatchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		adapter.revision.Add(1)
		if got := nextFollowerUpdate(t, f); len(got.Sessions) != 1 || adapter.parses != 1 || other.parses != 0 {
			t.Fatalf("parsed by owner: %d, neighbor: %d", adapter.parses, other.parses)
		}
	})
}

// A format that shares an extension with other files can decline a log
// after inspecting its header.
type skippedLogSource struct{ *countingSource }

func (*skippedLogSource) ParseContext(context.Context, string) (*model.Session, error) {
	return nil, nil
}

func TestRefreshOfNonSessionClearsPreviousRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "entry.jsonl")
	s := &skippedLogSource{&countingSource{path: path}}
	r := NewRegistry([]Source{s}, Options{})
	r.followMirrors.current.Store(&mirrorFollowSnapshot{visiblePaths: map[string]bool{path: true}})
	f, err := r.Follow(t.Context(), WatchOptions{Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.watcher.events <- logChange{Paths: watched(path)}
	if got := nextFollowerUpdate(t, f); len(got.Sessions) != 0 || !slices.Equal(got.RemovedPaths, []string{path}) {
		t.Fatalf("expected a removal, got %+v", got)
	}
}

type mappedRetrySource struct {
	*countingSource
	attempts int
}

func (s *mappedRetrySource) AffectedPathContext(_ context.Context, path string) (string, error) {
	s.attempts++
	if s.attempts == 1 {
		return "", os.ErrPermission
	}
	return s.path, nil
}
func TestRetryStopsWhenLogMapsToAnotherPath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &mappedRetrySource{countingSource: &countingSource{path: filepath.Join(t.TempDir(), "parent")}}
		r := NewRegistry([]Source{s}, Options{})
		f, err := r.Follow(t.Context(), WatchOptions{Interval: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.watcher.events <- logChange{Paths: watched("sidecar")}
		if got := nextFollowerUpdate(t, f); len(got.Sessions) != 1 || got.Sessions[0].Path != s.path {
			t.Fatalf("missing parent: %v", got)
		}
		select {
		case <-time.After(2 * time.Minute):
		case <-f.Updates():
			t.Error("sidecar retried after parent was read")
		}
	})
}
