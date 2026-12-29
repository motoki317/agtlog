package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/model"
)

type gatedSource struct {
	paths    []model.Log
	listErr  error
	sessions map[string]*model.Session
	gates    map[string]chan struct{}
}

func (gatedSource) Agent() model.AgentKind                                     { return model.AgentCodex }
func (gatedSource) Roots() []string                                            { return nil }
func (gatedSource) FingerprintContext(context.Context, string) (string, error) { return "", nil }
func (gatedSource) CacheFingerprint() string                                   { return "" }
func (gatedSource) Reprice(*model.Session)                                     {}
func (s gatedSource) Discover(context.Context) ([]model.Log, error) {
	return s.paths, s.listErr
}
func (s gatedSource) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	if gate := s.gates[path]; gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if session := s.sessions[path]; session != nil {
		session.Path = path
		return session, nil
	}
	return nil, errors.New("broken log")
}

func writeFileAt(t *testing.T, path string, size int, used time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, used, used); err != nil {
		t.Fatal(err)
	}
}

func identities(sessions []*model.Session) []string {
	var ids []string
	for _, session := range sessions {
		ids = append(ids, session.ID)
	}
	return ids
}

func TestDiscoveryShowsTheNewestLogsWhileOthersLoad(t *testing.T) {
	old, child, broken, newest := "db/old", "db/child", "db/bad", "db/newest"
	session := func(id, parent string) *model.Session {
		return &model.Session{ID: id, ParentID: parent, Agent: model.AgentCodex, Messages: 1}
	}
	gate := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	adapter := gatedSource{
		paths:    []model.Log{{Path: old}, {Path: child, Modified: time.Unix(1, 0)}, {Path: broken, Modified: time.Unix(2, 0)}, {Path: newest, Modified: time.Unix(3, 0)}},
		sessions: map[string]*model.Session{old: session("old", ""), child: session("child", "old"), newest: session("newest", "")},
		gates:    map[string]chan struct{}{old: gate},
	}
	var partials [][]string
	registry := NewRegistry([]Source{adapter}, Options{Workers: 1}).WithDiscoveryProgress(nil, func(sessions []*model.Session) {
		if partials = append(partials, identities(sessions)); len(partials) == 1 {
			close(gate)
		}
	})

	sessions, diagnostics, err := registry.DiscoverWithDiagnostics(ctx)

	if err != nil || len(diagnostics) != 1 {
		t.Fatalf("DiscoverWithDiagnostics() = %v, %v; want one diagnostic for the broken log", diagnostics, err)
	}
	// The child waits for its parent instead of showing as a session of its own.
	if len(partials) == 0 || !reflect.DeepEqual(partials[0], []string{"newest"}) {
		t.Fatalf("partial sessions = %v, want the newest one first", partials)
	}
	if got := identities(sessions); len(got) != 2 || len(sessions[0].Subagents)+len(sessions[1].Subagents) != 1 {
		t.Fatalf("sessions = %v, want both roots and the linked child", got)
	}
}

func TestSnapshotLinksAContestedChildTheSameInAnyOrder(t *testing.T) {
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}} {
		child := &model.Session{ID: "child", ParentID: "parent", Path: "child", Title: "read from its log", Agent: model.AgentCodex, Messages: 1}
		copyOf := func(path string) *model.Session {
			return &model.Session{ID: "parent", Path: path, Agent: model.AgentCodex, Messages: 1, Subagents: []*model.Session{{ID: "child", Agent: model.AgentCodex}}}
		}
		logs := []*model.Session{copyOf("a"), copyOf("b"), child}
		input := []*model.Session{logs[order[0]], logs[order[1]], logs[order[2]]}

		sessions, err := buildSessionSnapshotContext(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		for _, session := range sessions {
			if linked := session.Subagents[0].Title != ""; linked != (session.Path == "a") {
				t.Errorf("order %v: linked to %s = %t", order, session.Path, linked)
			}
		}
	}
}

func TestDiscoveryKeepsLogsBesideAnUnreadableDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	unreadable := func(path string) error { return &os.PathError{Op: "open", Path: path, Err: os.ErrPermission} }
	adapter := gatedSource{
		paths: []model.Log{{Path: path}}, listErr: errors.Join(unreadable("first"), unreadable("second")),
		sessions: map[string]*model.Session{path: {ID: "readable", Agent: model.AgentCodex, Messages: 1}},
	}
	sessions, diagnostics, err := NewRegistry([]Source{adapter}, Options{}).DiscoverWithDiagnostics(t.Context())
	if err != nil || len(sessions) != 1 || len(diagnostics) != 2 || diagnostics[0].Path != "first" || diagnostics[1].Path != "second" {
		t.Fatalf("DiscoverWithDiagnostics() = %v, %v, %v; want the session and both directories", identities(sessions), diagnostics, err)
	}
	nothing := gatedSource{listErr: unreadable("third")}
	sessions, diagnostics, err = NewRegistry([]Source{nothing, adapter}, Options{}).DiscoverWithDiagnostics(t.Context())
	if err != nil || len(sessions) != 1 || len(diagnostics) != 3 {
		t.Fatalf("DiscoverWithDiagnostics() = %v, %v, %v; want the session beside an agent without a readable directory", identities(sessions), diagnostics, err)
	}
	adapter.paths = nil
	if _, _, err := NewRegistry([]Source{adapter}, Options{}).DiscoverWithDiagnostics(t.Context()); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("DiscoverWithDiagnostics() error = %v, want the listing error", err)
	}
}

func BenchmarkSessionSnapshot(b *testing.B) {
	sessions := make([]*model.Session, 4000)
	for i := range sessions {
		id := fmt.Sprintf("session-%d", i)
		sessions[i] = &model.Session{ID: id, Path: id, Agent: model.AgentCodex, Requests: make([]model.RequestUsage, 100)}
	}
	for b.Loop() {
		if _, err := buildSessionSnapshotContext(b.Context(), sessions); err != nil {
			b.Fatal(err)
		}
	}
}
