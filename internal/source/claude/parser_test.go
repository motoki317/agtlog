package claude

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
)

func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
}

func testParser() Parser {
	return NewParser(cost.NewCalculator(cost.Table{
		"claude-opus-4-8": {Input: 1, Output: 2},
		"claude-fable-5":  {Input: 2, Output: 3},
		"claude-sonnet-5": {Input: 3, Output: 4},
	}))
}

func mainFixture() string {
	return filepath.Join("testdata", "project-alpha", "session-main.jsonl")
}

func workflowFixture() string {
	return filepath.Join("testdata", "workflow", "subagents", "session-workflow.jsonl")
}

func workflowTitleFixture() string {
	return filepath.Join("testdata", "workflow-titles", "subagents", "session-expedition.jsonl")
}

func flatSidecarFixture() string {
	return filepath.Join("testdata", "flat-sidecars", "subagents", "session-orchard.jsonl")
}

type titlePromptFixture struct {
	id      string
	prompt  string
	aiTitle string
	records []string
}

func parseTitlePromptFixture(t *testing.T, children []titlePromptFixture) *model.Session {
	t.Helper()
	session := parseTitlePromptSession(t, children, true)
	if len(session.Subagents) != 1 || !session.Subagents[0].Group {
		t.Fatalf("workflow groups = %#v, want one", session.Subagents)
	}
	return session.Subagents[0]
}

func parseDirectTitlePromptFixture(t *testing.T, children []titlePromptFixture) []*model.Session {
	t.Helper()
	return parseTitlePromptSession(t, children, false).Subagents
}

func parseTitlePromptSession(t *testing.T, children []titlePromptFixture, grouped bool) *model.Session {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "session-expedition.jsonl")
	parent := `{"type":"user","sessionId":"session-expedition","message":{"content":"Coordinate the expedition"}}` + "\n"
	if err := os.WriteFile(path, []byte(parent), 0o600); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(dir, "session-expedition", "subagents")
	if grouped {
		runDir = filepath.Join(runDir, "workflows", "wf-expedition")
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, child := range children {
		lines := child.records
		if len(lines) == 0 {
			lines = []string{`{"type":"user","sessionId":"session-expedition","agentId":` + strconv.Quote(child.id) + `,"message":{"content":` + strconv.Quote(child.prompt) + `}}`}
			if child.aiTitle != "" {
				lines = append(lines, `{"type":"ai-title","sessionId":"session-expedition","agentId":`+strconv.Quote(child.id)+`,"aiTitle":`+strconv.Quote(child.aiTitle)+`}`)
			}
		}
		childPath := filepath.Join(runDir, "agent-"+child.id+".jsonl")
		if err := os.WriteFile(childPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func titlesByID(sessions []*model.Session) map[string]string {
	titles := make(map[string]string, len(sessions))
	for _, session := range sessions {
		titles[session.ID] = session.Title
	}
	return titles
}

func parseFlatSidecarBaseline(t *testing.T) *model.Session {
	t.Helper()
	sourcePath := flatSidecarFixture()
	targetDir := t.TempDir()
	targetPath := filepath.Join(targetDir, filepath.Base(sourcePath))
	content, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetPath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	sourceSubagents := filepath.Join(strings.TrimSuffix(sourcePath, filepath.Ext(sourcePath)), "subagents")
	targetSubagents := filepath.Join(strings.TrimSuffix(targetPath, filepath.Ext(targetPath)), "subagents")
	if err := os.MkdirAll(targetSubagents, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(sourceSubagents)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".jsonl" {
			continue
		}
		content, err := os.ReadFile(filepath.Join(sourceSubagents, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(targetSubagents, entry.Name()), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	session, err := testParser().ParseContext(t.Context(), targetPath)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestParseContextStopsForCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := testParser().ParseContext(ctx, mainFixture()); !errors.Is(err, context.Canceled) {
		t.Fatalf("ParseContext() error = %v, want context canceled", err)
	}
}

func TestParseReparentsFlatSubagentsFromSidecars(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), flatSidecarFixture())
	if err != nil {
		t.Fatal(err)
	}
	if got := session.DescendantAgentCount(); got != 7 {
		t.Fatalf("DescendantAgentCount() = %d, want all 7 flat transcripts", got)
	}
	if len(session.Subagents) != 3 {
		t.Fatalf("root subagents = %#v, want planner, filename-fallback parent, and observer", session.Subagents)
	}

	planner := subagentByID(session.Subagents, "route-planner")
	if planner == nil {
		t.Fatalf("root subagents = %#v, want transcript ID route-planner", session.Subagents)
	}
	if len(planner.Subagents) != 2 {
		t.Fatalf("planner children = %#v, want east and west", planner.Subagents)
	}
	if got := []string{planner.Subagents[0].ID, planner.Subagents[1].ID}; !reflect.DeepEqual(got, []string{"east", "west"}) {
		t.Fatalf("planner children = %#v, want east and west", got)
	}
	east := planner.Subagents[0]
	if len(east.Subagents) != 1 || east.Subagents[0].ID != "reviewer" {
		t.Fatalf("east children = %#v, want third-level reviewer", east.Subagents)
	}
	if got := titlesByID(planner.Subagents); !reflect.DeepEqual(got, map[string]string{
		"east": "Map eastern grove",
		"west": "Map western grove",
	}) {
		t.Fatalf("nested sibling titles = %#v, want collisions resolved within final parent", got)
	}

	var nameless *model.Session
	for _, child := range session.Subagents {
		if filepath.Base(child.Path) == "agent-nameless.jsonl" {
			nameless = child
			break
		}
	}
	if nameless == nil || nameless.ID != "" || len(nameless.Subagents) != 1 || nameless.Subagents[0].ID != "helper" {
		t.Fatalf("filename fallback parent = %#v, want nameless -> helper", nameless)
	}

	if got := east.TotalUsage().TotalTokens(); got != 7 {
		t.Errorf("east TotalUsage() = %d, want own plus reviewer 7", got)
	}
	if got := east.TotalCost().USD; got != 14 {
		t.Errorf("east TotalCost() = %v, want own plus reviewer 14", got)
	}
	if got := planner.TotalUsage().TotalTokens(); got != 15 {
		t.Errorf("planner TotalUsage() = %d, want all descendants 15", got)
	}
	if got := planner.TotalCost().USD; got != 30 {
		t.Errorf("planner TotalCost() = %v, want all descendants 30", got)
	}
	if got := nameless.TotalUsage().TotalTokens(); got != 4 {
		t.Errorf("filename parent TotalUsage() = %d, want own plus helper 4", got)
	}
	if got := nameless.TotalCost().USD; got != 6 {
		t.Errorf("filename parent TotalCost() = %v, want own plus helper 6", got)
	}
	if got := session.TotalUsage().TotalTokens(); got != 36 {
		t.Errorf("root TotalUsage() = %d, want every transcript once for 36", got)
	}
	if got := session.TotalCost().USD; got != 61 {
		t.Errorf("root TotalCost() = %v, want every transcript once for 61", got)
	}

	flat := parseFlatSidecarBaseline(t)
	if len(flat.Subagents) != 7 {
		t.Fatalf("metadata-free baseline subagents = %#v, want all 7 at root", flat.Subagents)
	}
	if got, want := session.TotalUsage(), flat.TotalUsage(); !reflect.DeepEqual(got, want) {
		t.Errorf("tree TotalUsage() = %#v, want unchanged flat total %#v", got, want)
	}
	if got, want := session.TotalCost(), flat.TotalCost(); !reflect.DeepEqual(got, want) {
		t.Errorf("tree TotalCost() = %#v, want unchanged flat total %#v", got, want)
	}

	if err := testParser().LoadNodeEvents(context.Background(), planner); err != nil {
		t.Fatal(err)
	}
	if len(planner.Events) != 2 || planner.Events[1].Kind != model.EventSubagent || planner.Events[1].Subagent != east {
		t.Fatalf("planner spawn event = %#v, want linked east child", planner.Events)
	}
	if err := testParser().LoadNodeEvents(context.Background(), east); err != nil {
		t.Fatal(err)
	}
	if len(east.Events) != 2 || east.Events[1].Kind != model.EventSubagent || east.Events[1].Subagent != east.Subagents[0] {
		t.Fatalf("east spawn event = %#v, want linked reviewer child", east.Events)
	}
}

func TestParseKeepsInvalidSidecarChildrenAtRoot(t *testing.T) {
	tests := []struct {
		name       string
		ids        []string
		sidecars   map[string]string
		unreadable bool
		wantRoots  int
	}{
		{name: "absent", ids: []string{"solo"}},
		{name: "malformed", ids: []string{"solo"}, sidecars: map[string]string{"solo": "{"}},
		{name: "wrong parent type", ids: []string{"solo"}, sidecars: map[string]string{"solo": `{"parentAgentId":12}`}},
		{name: "oversized", ids: []string{"solo"}, sidecars: map[string]string{"solo": strings.Repeat("x", maxClaudeSubagentMetadataBytes+1)}},
		{name: "dangling parent", ids: []string{"solo"}, sidecars: map[string]string{"solo": `{"parentAgentId":"missing"}`}},
		{name: "unreadable", ids: []string{"solo"}, sidecars: map[string]string{"solo": `{}`}, unreadable: true},
		{
			name: "two-node cycle",
			ids:  []string{"alpha", "beta", "gamma"},
			sidecars: map[string]string{
				"alpha": `{"parentAgentId":"beta"}`,
				"beta":  `{"parentAgentId":"alpha"}`,
				"gamma": `{"parentAgentId":"alpha"}`,
			},
			wantRoots: 2,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "session-garden.jsonl")
			subagentDir := filepath.Join(dir, "session-garden", "subagents")
			if err := os.MkdirAll(subagentDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"garden","message":{"content":"Tend the garden"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if test.unreadable {
				skipAsRoot(t)
			}
			for _, id := range test.ids {
				content := `{"type":"user","agentId":` + strconv.Quote(id) + `,"message":{"content":"Inspect seedlings"}}` + "\n"
				if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+id+".jsonl"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				if meta, ok := test.sidecars[id]; ok {
					mode := os.FileMode(0o600)
					if test.unreadable {
						mode = 0
					}
					if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+id+".meta.json"), []byte(meta), mode); err != nil {
						t.Fatal(err)
					}
				}
			}
			var diagnostics []string
			session, err := testParser().ParseWithDiagnosticsContext(t.Context(), path, func(path string, _ error) {
				diagnostics = append(diagnostics, path)
			})
			if err != nil {
				t.Fatalf("ParseWithDiagnostics() error = %v, want optional sidecar fallback", err)
			}
			if got := session.DescendantAgentCount(); got != len(test.ids) {
				t.Fatalf("DescendantAgentCount() = %d, want all %d transcripts retained", got, len(test.ids))
			}
			wantRoots := test.wantRoots
			if wantRoots == 0 {
				wantRoots = len(test.ids)
			}
			if len(session.Subagents) != wantRoots {
				t.Fatalf("root subagents = %#v, want every invalid-sidecar child at root", session.Subagents)
			}
			if len(diagnostics) != 0 {
				t.Fatalf("diagnostics = %#v, want optional metadata failures not misreported as unreadable sessions", diagnostics)
			}
		})
	}
}

func TestParseAcceptsMetadataAtSizeLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-garden.jsonl")
	subagentDir := filepath.Join(dir, "session-garden", "subagents")
	if err := os.MkdirAll(subagentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"garden","message":{"content":"Tend the garden"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"parent", "child"} {
		content := `{"type":"user","agentId":` + strconv.Quote(id) + `,"message":{"content":"Inspect seedlings"}}` + "\n"
		if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+id+".jsonl"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prefix := `{"parentAgentId":"parent","padding":"`
	suffix := `"}`
	metadata := prefix + strings.Repeat("x", maxClaudeSubagentMetadataBytes-len(prefix)-len(suffix)) + suffix
	if len(metadata) != maxClaudeSubagentMetadataBytes {
		t.Fatalf("metadata bytes = %d, want boundary %d", len(metadata), maxClaudeSubagentMetadataBytes)
	}
	if err := os.WriteFile(filepath.Join(subagentDir, "agent-child.meta.json"), []byte(metadata), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	parent := subagentByID(session.Subagents, "parent")
	if parent == nil || len(parent.Subagents) != 1 || parent.Subagents[0].ID != "child" {
		t.Fatalf("parent = %#v, want exact-limit sidecar accepted", parent)
	}
}

func TestReadClaudeSubagentMetadataDoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "outside.meta.json")
	link := filepath.Join(dir, "agent-child.meta.json")
	if err := os.WriteFile(target, []byte(`{"parentAgentId":"parent"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := readClaudeSubagentMetadata(link); err == nil {
		t.Fatal("readClaudeSubagentMetadata() followed symlink")
	}
}

func TestParseLeavesChildAtRootWhenParentIDIsAmbiguous(t *testing.T) {
	tests := []struct {
		name    string
		agents  map[string]string
		childID string
	}{
		{
			name:    "duplicate transcript IDs",
			agents:  map[string]string{"first": "shared", "second": "shared", "worker": "worker"},
			childID: "worker",
		},
		{
			name:    "transcript ID collides with filename fallback",
			agents:  map[string]string{"shared": "", "explicit": "shared", "worker": "worker"},
			childID: "worker",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "session-garden.jsonl")
			subagentDir := filepath.Join(dir, "session-garden", "subagents")
			if err := os.MkdirAll(subagentDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"garden","message":{"content":"Tend the garden"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			for filenameID, agentID := range test.agents {
				idField := ""
				if agentID != "" {
					idField = `,"agentId":` + strconv.Quote(agentID)
				}
				content := `{"type":"user"` + idField + `,"message":{"content":"Inspect seedlings"}}` + "\n"
				if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+filenameID+".jsonl"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			metadata := `{"parentAgentId":"shared"}`
			if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+test.childID+".meta.json"), []byte(metadata), 0o600); err != nil {
				t.Fatal(err)
			}

			var diagnostics []string
			session, err := testParser().ParseWithDiagnosticsContext(t.Context(), path, func(path string, _ error) {
				diagnostics = append(diagnostics, path)
			})
			if err != nil {
				t.Fatal(err)
			}
			if session.DescendantAgentCount() != 3 || len(session.Subagents) != 3 || subagentByID(session.Subagents, test.childID) == nil {
				t.Fatalf("subagents = %#v, want ambiguous parent candidates and child retained at root", session.Subagents)
			}
			if len(diagnostics) != 0 {
				t.Fatalf("diagnostics = %#v, want ambiguous metadata not misreported as an unreadable session", diagnostics)
			}
		})
	}
}

func TestParseDoesNotUseFilenameWhenTranscriptHasID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-garden.jsonl")
	subagentDir := filepath.Join(dir, "session-garden", "subagents")
	if err := os.MkdirAll(subagentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"garden","message":{"content":"Tend the garden"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"agent-alias.jsonl":      `{"type":"user","agentId":"canonical","message":{"content":"Inspect seedlings"}}` + "\n",
		"agent-worker.jsonl":     `{"type":"user","agentId":"worker","message":{"content":"Measure the rows"}}` + "\n",
		"agent-worker.meta.json": `{"parentAgentId":"alias"}`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(subagentDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if session.DescendantAgentCount() != 2 || len(session.Subagents) != 2 || subagentByID(session.Subagents, "worker") == nil {
		t.Fatalf("subagents = %#v, want filename reference unresolved when transcript ID exists", session.Subagents)
	}
}

func TestParseRerootsFlatSubagentBeyondDepthLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-garden.jsonl")
	subagentDir := filepath.Join(dir, "session-garden", "subagents")
	if err := os.MkdirAll(subagentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"garden","message":{"content":"Tend the garden"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for index := 1; index <= maxSubagentDepth+1; index++ {
		id := fmt.Sprintf("worker-%02d", index)
		content := `{"type":"user","agentId":` + strconv.Quote(id) + `,"message":{"content":"Inspect seedlings"}}` + "\n"
		if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+id+".jsonl"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		metadata := `{}`
		if index > 1 {
			metadata = `{"parentAgentId":` + strconv.Quote(fmt.Sprintf("worker-%02d", index-1)) + `}`
		}
		if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+id+".meta.json"), []byte(metadata), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var diagnostics []string
	parser := testParser()
	session, err := parser.ParseWithDiagnosticsContext(t.Context(), path, func(path string, _ error) {
		diagnostics = append(diagnostics, path)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := session.DescendantAgentCount(); got != maxSubagentDepth+1 {
		t.Fatalf("DescendantAgentCount() = %d, want all %d transcripts", got, maxSubagentDepth+1)
	}
	if len(session.Subagents) != 2 || len(diagnostics) != 0 {
		t.Fatalf("roots/diagnostics = %d/%#v, want one over-depth edge rerooted", len(session.Subagents), diagnostics)
	}
}

func TestParseRerootsFlatParentWhoseDirectorySubtreeWouldExceedDepthLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-garden.jsonl")
	subagentDir := filepath.Join(dir, "session-garden", "subagents")
	if err := os.MkdirAll(subagentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"garden","message":{"content":"Tend the garden"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	parentPath := filepath.Join(subagentDir, "agent-parent.jsonl")
	ancestorPath := filepath.Join(subagentDir, "agent-ancestor.jsonl")
	for childPath, id := range map[string]string{parentPath: "parent", ancestorPath: "ancestor"} {
		content := `{"type":"user","agentId":` + strconv.Quote(id) + `,"message":{"content":"Inspect seedlings"}}` + "\n"
		if err := os.WriteFile(childPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(subagentDir, "agent-parent.meta.json"), []byte(`{"parentAgentId":"ancestor"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	current := parentPath
	for index := 1; index < maxSubagentDepth; index++ {
		childDir := filepath.Join(strings.TrimSuffix(current, filepath.Ext(current)), "subagents")
		if err := os.MkdirAll(childDir, 0o700); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("nested-%02d", index)
		current = filepath.Join(childDir, "n.jsonl")
		content := `{"type":"user","agentId":` + strconv.Quote(id) + `,"message":{"content":"Inspect seedlings"}}` + "\n"
		if err := os.WriteFile(current, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	parser := testParser()
	session, err := parser.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Subagents) != 2 || session.DescendantAgentCount() != maxSubagentDepth+1 {
		t.Fatalf("root/count = %d/%d, want deep parent rerooted with all %d transcripts", len(session.Subagents), session.DescendantAgentCount(), maxSubagentDepth+1)
	}
	parent := subagentByID(session.Subagents, "parent")
	if parent == nil || subagentTreeHeight(parent) != maxSubagentDepth {
		t.Fatalf("parent = %#v, want directory subtree retained at height %d", parent, maxSubagentDepth)
	}
}

func TestParseResolvesMixedDirectoryAndSidecarSiblingTitles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-garden.jsonl")
	subagentDir := filepath.Join(dir, "session-garden", "subagents")
	parentPath := filepath.Join(subagentDir, "agent-parent.jsonl")
	directoryChildDir := filepath.Join(subagentDir, "agent-parent", "subagents")
	if err := os.MkdirAll(directoryChildDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		path:       `{"type":"user","sessionId":"garden","message":{"content":"Tend the garden"}}` + "\n",
		parentPath: `{"type":"user","agentId":"parent","message":{"content":"Coordinate workers"}}` + "\n",
		filepath.Join(directoryChildDir, "agent-directory.jsonl"): `{"type":"user","agentId":"directory","message":{"content":"# Shared assignment\n# Inspect directory grove"}}` + "\n",
		filepath.Join(subagentDir, "agent-flat.jsonl"): strings.Join([]string{
			`{"type":"user","agentId":"flat","message":{"content":"Shared assignment"}}`,
			`{"type":"ai-title","agentId":"flat","aiTitle":"Shared assignment"}`,
		}, "\n") + "\n",
		filepath.Join(subagentDir, "agent-flat.meta.json"): `{"parentAgentId":"parent"}`,
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	parent := subagentByID(session.Subagents, "parent")
	if parent == nil || len(parent.Subagents) != 2 {
		t.Fatalf("parent = %#v, want directory and sidecar children", parent)
	}
	want := map[string]string{"directory": "Inspect directory grove", "flat": "Shared assignment"}
	if got := titlesByID(parent.Subagents); !reflect.DeepEqual(got, want) {
		t.Fatalf("mixed sibling titles = %#v, want %#v", got, want)
	}
}

func TestParseUsesFirstUniqueWorkflowSiblingTitle(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), workflowTitleFixture())
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Subagents) != 1 || !session.Subagents[0].Group {
		t.Fatalf("workflow groups = %#v, want one", session.Subagents)
	}
	group := session.Subagents[0]
	wantTitles := map[string]string{
		"curator": "Shared expedition brief",
		"delta":   "Survey the delta marsh",
		"estuary": "Survey the estuary mouth",
	}
	if got := titlesByID(group.Subagents); !reflect.DeepEqual(got, wantTitles) {
		t.Fatalf("workflow titles = %#v, want %#v", got, wantTitles)
	}
	wantCosts := make(map[string]float64)
	for _, child := range group.Subagents {
		for name, childCost := range child.ModelCosts {
			wantCosts[name] += childCost
		}
	}
	if wantModels := []string{"claude-opus-4-8", "claude-fable-5"}; !reflect.DeepEqual(group.Models, wantModels) {
		t.Fatalf("workflow models = %#v, want %#v", group.Models, wantModels)
	}
	if !reflect.DeepEqual(group.ModelCosts, wantCosts) {
		t.Fatalf("workflow model costs = %#v, want %#v", group.ModelCosts, wantCosts)
	}
}

func TestParseLeavesDistinctSiblingTitlesUnchanged(t *testing.T) {
	children := parseDirectTitlePromptFixture(t, []titlePromptFixture{
		{id: "cartographer", prompt: "Map the western ridge\nLater cartography detail"},
		{id: "auditor", prompt: "Audit the eastern ridge\nLater audit detail"},
	})
	want := map[string]string{"cartographer": "Map the western ridge", "auditor": "Audit the eastern ridge"}
	if got := titlesByID(children); !reflect.DeepEqual(got, want) {
		t.Fatalf("distinct titles = %#v, want byte-identical %#v", got, want)
	}
}

func TestParseUsesFirstUniqueDirectSiblingTitle(t *testing.T) {
	children := parseDirectTitlePromptFixture(t, []titlePromptFixture{
		{id: "cartographer", prompt: "# Shared expedition brief\n# Map the western ridge"},
		{id: "auditor", prompt: "# Shared expedition brief\n# Audit the eastern ridge"},
	})
	want := map[string]string{"cartographer": "Map the western ridge", "auditor": "Audit the eastern ridge"}
	if got := titlesByID(children); !reflect.DeepEqual(got, want) {
		t.Fatalf("direct sibling titles = %#v, want %#v", got, want)
	}
}

func TestParseTitleIsUniqueAmongEverySibling(t *testing.T) {
	group := parseTitlePromptFixture(t, []titlePromptFixture{
		{id: "north", prompt: "# Shared expedition brief\n# Inspect the common inlet\n# Survey the northern shoal"},
		{id: "south", prompt: "# Shared expedition brief\n# Survey the southern shoal"},
		{id: "observer", prompt: "# Inspect the common inlet\n# Record tidal conditions"},
	})
	want := map[string]string{
		"north":    "Survey the northern shoal",
		"south":    "Survey the southern shoal",
		"observer": "Inspect the common inlet",
	}
	if got := titlesByID(group.Subagents); !reflect.DeepEqual(got, want) {
		t.Fatalf("globally unique titles = %#v, want %#v", got, want)
	}
}

func TestParseAITitleWinsInEveryRecordOrder(t *testing.T) {
	user := `{"type":"user","sessionId":"session-expedition","agentId":"captain","message":{"content":"# Shared expedition brief\n# Private captain instruction"}}`
	aiTitle := `{"type":"ai-title","sessionId":"session-expedition","agentId":"captain","aiTitle":"Shared expedition brief"}`
	for _, test := range []struct {
		name    string
		records []string
	}{
		{name: "before prompt", records: []string{aiTitle, user}},
		{name: "after prompt", records: []string{user, aiTitle}},
	} {
		t.Run(test.name, func(t *testing.T) {
			group := parseTitlePromptFixture(t, []titlePromptFixture{
				{id: "captain", records: test.records},
				{id: "observer", prompt: "# Shared expedition brief\n# Survey the eastern shoal"},
			})
			want := map[string]string{"captain": "Shared expedition brief", "observer": "Survey the eastern shoal"}
			if got := titlesByID(group.Subagents); !reflect.DeepEqual(got, want) {
				t.Fatalf("ai-title ordering titles = %#v, want %#v", got, want)
			}
		})
	}
}

func TestParseEmptyAITitleKeepsPromptFallback(t *testing.T) {
	children := make([]titlePromptFixture, 0, 2)
	for _, direction := range []string{"north", "south"} {
		children = append(children, titlePromptFixture{
			id: direction,
			records: []string{
				`{"type":"ai-title","sessionId":"session-expedition","agentId":` + strconv.Quote(direction) + `,"aiTitle":""}`,
				`{"type":"user","sessionId":"session-expedition","agentId":` + strconv.Quote(direction) + `,"message":{"content":"# Shared expedition brief\n# Survey ` + direction + `"}}`,
			},
		})
	}
	group := parseTitlePromptFixture(t, children)
	want := map[string]string{"north": "Survey north", "south": "Survey south"}
	if got := titlesByID(group.Subagents); !reflect.DeepEqual(got, want) {
		t.Fatalf("empty ai-title fallback = %#v, want %#v", got, want)
	}
}

func TestParseFallsBackWhenNoSiblingLineIsUnique(t *testing.T) {
	prompt := "# Shared expedition brief\nUse the verified nautical charts"
	group := parseTitlePromptFixture(t, []titlePromptFixture{
		{id: "north", prompt: prompt},
		{id: "south", prompt: prompt},
	})
	for id, title := range titlesByID(group.Subagents) {
		if title != "Shared expedition brief" {
			t.Errorf("%s title = %q, want existing shared title", id, title)
		}
	}
}

func TestParseFallsBackPastTitlePromptRetentionCaps(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
	}{
		{name: "bytes", prompt: "# Shared expedition brief\n" + strings.Repeat("x", maxRetainedTitlePromptBytes) + "\n# Survey the southern shoal"},
		{name: "lines", prompt: "# Shared expedition brief\n" + strings.Repeat("Use the verified chart\n", maxRetainedTitlePromptLines) + "# Survey the southern shoal"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			group := parseTitlePromptFixture(t, []titlePromptFixture{
				{id: "north", prompt: "# Shared expedition brief\n# Survey the northern shoal"},
				{id: "south", prompt: test.prompt},
			})
			want := map[string]string{"north": "Survey the northern shoal", "south": "Shared expedition brief"}
			if got := titlesByID(group.Subagents); !reflect.DeepEqual(got, want) {
				t.Fatalf("capped titles = %#v, want %#v", got, want)
			}
		})
	}
}

func TestParseRetainsIndividuallyBoundedSiblingPrompts(t *testing.T) {
	padding := strings.Repeat("x", maxRetainedTitlePromptBytes/2)
	const childCount = 132
	children := make([]titlePromptFixture, 0, childCount)
	for index := range childCount {
		children = append(children, titlePromptFixture{
			id:     fmt.Sprintf("observer-%03d", index),
			prompt: fmt.Sprintf("# Shared expedition brief\n%s\n# Survey sector %03d", padding, index),
		})
	}
	group := parseTitlePromptFixture(t, children)
	for id, title := range titlesByID(group.Subagents) {
		want := "Survey sector " + strings.TrimPrefix(id, "observer-")
		if title != want {
			t.Errorf("%s title = %q, want %q within per-child caps", id, title, want)
		}
	}
}

func TestRetainedTitlePromptBoundaries(t *testing.T) {
	exactBytes := strings.Repeat("x", maxRetainedTitlePromptBytes)
	overBytes := exactBytes + "x"
	exactLines := strings.Repeat("x\n", maxRetainedTitlePromptLines-1) + "x"
	overLines := exactLines + "\nx"
	for _, test := range []struct {
		name   string
		prompt string
		want   bool
	}{
		{name: "exact bytes", prompt: exactBytes, want: true},
		{name: "over bytes", prompt: overBytes, want: false},
		{name: "exact lines", prompt: exactLines, want: true},
		{name: "over lines", prompt: overLines, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := retainedTitlePrompt(test.prompt); (got != "") != test.want {
				t.Fatalf("retainedTitlePrompt() retained = %t, want %t", got != "", test.want)
			}
		})
	}
}

func TestParseGroupWithModelessChildrenKeepsEmptyModelMetadata(t *testing.T) {
	group := parseTitlePromptFixture(t, []titlePromptFixture{{id: "observer", prompt: "Observe the inlet"}})
	if len(group.Models) != 0 || len(group.ModelCosts) != 0 {
		t.Fatalf("modeless workflow metadata = %#v / %#v, want empty", group.Models, group.ModelCosts)
	}
}

func TestParseDiscoversWorkflowSubagentGroup(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), workflowFixture())
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Subagents) != 2 {
		t.Fatalf("subagents = %#v, want one direct child and one workflow group", session.Subagents)
	}
	direct, group := session.Subagents[0], session.Subagents[1]
	if direct.ID != "direct-scout" || direct.Group {
		t.Fatalf("direct child = %#v", direct)
	}
	if group.ID != "wf-river-run" || !group.Group || group.Path != workflowFixture()+"#wf-river-run" {
		t.Fatalf("workflow group = %#v", group)
	}
	if group.Title != "River survey" {
		t.Fatalf("workflow group title = %q, want summary metadata", group.Title)
	}
	if len(group.Subagents) != 1 || group.Subagents[0].ID != "nested-mapper" {
		t.Fatalf("workflow children = %#v", group.Subagents)
	}
	if nested := group.Subagents[0]; len(nested.Subagents) != 1 || nested.Subagents[0].ID != "deep-reviewer" {
		t.Fatalf("nested agent children = %#v, want one owned transcript", nested.Subagents)
	}
	wantStart := time.Date(2026, 2, 3, 4, 2, 30, 0, time.UTC)
	wantUpdate := time.Date(2026, 2, 3, 4, 4, 0, 0, time.UTC)
	if !group.StartedAt.Equal(wantStart) || !group.UpdatedAt.Equal(wantUpdate) {
		t.Fatalf("group timestamps = %s..%s, want %s..%s", group.StartedAt, group.UpdatedAt, wantStart, wantUpdate)
	}
	if got := session.TotalUsage().TotalTokens(); got != 10 {
		t.Fatalf("TotalUsage().TotalTokens() = %d, want every transcript once for 10", got)
	}
	if got := session.TotalCost().USD; got != 14 {
		t.Fatalf("TotalCost().USD = %v, want every transcript once for 14", got)
	}
}

func TestGroupTimestampsCoverEveryImmediateChild(t *testing.T) {
	later := &model.Session{StartedAt: time.Date(2026, 2, 3, 5, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 2, 3, 6, 0, 0, 0, time.UTC)}
	earlier := &model.Session{StartedAt: time.Date(2026, 2, 3, 3, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 2, 3, 4, 0, 0, 0, time.UTC)}
	group := &model.Session{Group: true}

	attachSubagent(group, later)
	attachSubagent(group, earlier)

	if !group.StartedAt.Equal(earlier.StartedAt) || !group.UpdatedAt.Equal(later.UpdatedAt) {
		t.Fatalf("group timestamps = %s..%s, want %s..%s", group.StartedAt, group.UpdatedAt, earlier.StartedAt, later.UpdatedAt)
	}
}

func TestParseExcludesWorkflowJournal(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), workflowFixture())
	if err != nil {
		t.Fatal(err)
	}
	group := session.Subagents[1]
	if len(group.Subagents) != 1 || group.Subagents[0].ID == "journal-entry" {
		t.Fatalf("workflow children = %#v, want only agent transcripts", group.Subagents)
	}
}

func TestParseKeepsDepthOneJSONLWithoutAgentPrefix(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-main.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"session-main","message":{"content":"Start"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	subagentDir := filepath.Join(dir, "session-main", "subagents")
	if err := os.MkdirAll(subagentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	child := []byte(`{"type":"user","agentId":"legacy-child","message":{"content":"Work"}}` + "\n")
	if err := os.WriteFile(filepath.Join(subagentDir, "legacy-child.jsonl"), child, 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Subagents) != 1 || session.Subagents[0].ID != "legacy-child" || session.Subagents[0].Group {
		t.Fatalf("direct children = %#v, want ungrouped legacy transcript", session.Subagents)
	}
}

func TestParseKeysGroupsByImmediateParentDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-main.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"session-main","message":{"content":"Start"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for index, branch := range []string{"branch-a", "branch-b"} {
		runDir := filepath.Join(dir, "session-main", "subagents", branch, "wf-river-run")
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		child := fmt.Sprintf(`{"type":"user","agentId":"worker-%d","message":{"content":"Work"}}`, index) + "\n"
		if err := os.WriteFile(filepath.Join(runDir, fmt.Sprintf("agent-worker-%d.jsonl", index)), []byte(child), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Subagents) != 2 || !session.Subagents[0].Group || !session.Subagents[1].Group ||
		len(session.Subagents[0].Subagents) != 1 || len(session.Subagents[1].Subagents) != 1 {
		t.Fatalf("workflow groups = %#v, want one group per immediate parent", session.Subagents)
	}
}

func TestLoadEventsPopulatesClaudeRecordRef(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-raw.jsonl")
	token := "gAAAA" + strings.Repeat("A", 70)
	line := `{"type":"user","timestamp":"2026-01-02T03:04:05Z","message":{"content":` + strconv.Quote("Inspect "+token+strings.Repeat(" route", 900)) + `}}`
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path}
	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	if len(session.Events) != 1 {
		t.Fatalf("LoadNodeEvents().Events = %#v, want one", session.Events)
	}
	want := model.RecordRef{Path: path, Length: int64(len(line)), Digest: sha256.Sum256([]byte(line))}
	if got := session.Events[0].RecordRef; got != want {
		t.Fatalf("Event.RecordRef = %#v, want %#v", got, want)
	}
}

func TestLoadEventsPreservesFullClaudeMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-long-message.jsonl")
	text := "first-" + strings.Repeat("x", 5_000) + "-last"
	line := `{"type":"user","timestamp":"2026-01-02T03:04:05Z","message":{"content":` + strconv.Quote(text) + `}}`
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Text != text {
		t.Fatalf("LoadNodeEvents().Events[0].Text has %d runes, want %d", len([]rune(session.Events[0].Text)), len([]rune(text)))
	}
}

func TestUserTextJoinsClaudeTextBlocks(t *testing.T) {
	content := json.RawMessage(`[
		{"type":"text","text":"Survey the ridge"},
		{"type":"tool_result","text":"ignored"},
		{"type":"text","text":"Then map the basin"}
	]`)

	if got, want := userText(content), "Survey the ridge\nThen map the basin"; got != want {
		t.Fatalf("userText() = %q, want %q", got, want)
	}
}

func TestParseUsesAITitle(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), mainFixture())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.Title != "Launch analysis" {
		t.Fatalf("Parse().Title = %q, want %q", session.Title, "Launch analysis")
	}
}

func TestParseCleansAndCapsAITitle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-title.jsonl")
	title := "  " + strings.Repeat("L", 120) + "\nignored"
	line := `{"type":"ai-title","timestamp":"2026-01-02T03:04:05Z","sessionId":"session-title","aiTitle":` + strconv.Quote(title) + `}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	want := strings.Repeat("L", 95) + "…"
	if session.Title != want {
		t.Fatalf("Parse().Title = %q, want %q", session.Title, want)
	}
}

func TestParseFallsBackToFirstUserText(t *testing.T) {
	path := filepath.Join("testdata", "project-alpha", "session-main", "subagents", "agent-scout.jsonl")
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.Title != "Inspect telemetry" {
		t.Fatalf("Parse().Title = %q, want %q", session.Title, "Inspect telemetry")
	}
}

func TestParseReadsUserTextBlocks(t *testing.T) {
	path := filepath.Join("testdata", "project-alpha", "session-main", "subagents", "agent-builder.jsonl")
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.Title != "Prepare the vehicle" {
		t.Fatalf("Parse().Title = %q, want %q", session.Title, "Prepare the vehicle")
	}
}

func TestParseFlagsAPIErrorSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-error.jsonl")
	line := `{"type":"assistant","timestamp":"2026-01-02T03:04:05Z","sessionId":"session-error","isApiErrorMessage":true,"apiErrorStatus":529,"error":{"message":"overloaded"},"message":{"id":"msg-error","model":"claude-opus-4-8","usage":{"input_tokens":1,"output_tokens":1}}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if !session.HasError {
		t.Fatalf("Parse().HasError = false for API error record")
	}
}

func TestParseBuildsDeduplicatedBillableUsage(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), mainFixture())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	wantModels := []string{"claude-opus-4-8", "claude-fable-5"}
	wantUsage := model.Usage{
		InputTokens:           130,
		OutputTokens:          30,
		CacheCreation5mTokens: 13,
		CacheCreation1hTokens: 2,
		CacheReadTokens:       5,
	}
	var ownUsage model.Usage
	for _, request := range session.Requests {
		ownUsage = ownUsage.Add(request.Usage)
	}
	if !reflect.DeepEqual(session.Models, wantModels) {
		t.Errorf("Parse().Models = %v, want %v", session.Models, wantModels)
	}
	if len(session.Requests) != 2 || !reflect.DeepEqual(ownUsage, wantUsage) {
		t.Errorf("Parse().Requests = %#v, total %#v, want two records totaling %#v", session.Requests, ownUsage, wantUsage)
	}
	wantRequests := []model.RequestUsage{
		{
			MessageID: "message-main-1", RequestID: "request-main-1",
			Usage: model.Usage{
				Model: "claude-opus-4-8", InputTokens: 100, OutputTokens: 20,
				CacheCreation5mTokens: 10, CacheReadTokens: 5,
			},
			USD:  153,
			Unix: time.Date(2026, 1, 2, 3, 5, 0, 0, time.UTC).Unix(),
		},
		{
			MessageID: "message-main-2", RequestID: "request-main-2",
			Usage: model.Usage{
				Model: "claude-fable-5", InputTokens: 30, OutputTokens: 10,
				CacheCreation5mTokens: 3, CacheCreation1hTokens: 2,
			},
			USD:  105.5,
			Unix: time.Date(2026, 1, 2, 3, 6, 0, 0, time.UTC).Unix(),
		},
	}
	if !reflect.DeepEqual(session.Requests, wantRequests) {
		t.Errorf("Parse().Requests = %#v, want %#v", session.Requests, wantRequests)
	}
}

func TestParseCalculatesOwnCostPerMessageModel(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), mainFixture())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	want := 258.5
	if math.Abs(session.Cost.USD-want) > 1e-12 {
		t.Fatalf("Parse().Cost.USD = %v, want %v", session.Cost.USD, want)
	}
	wantBreakdowns := map[string]model.CostBreakdown{
		"claude-opus-4-8": {
			Input: model.CostBuckets{{RatePerToken: 1, Tokens: 100}}, Output: model.CostBuckets{{RatePerToken: 2, Tokens: 20}},
			CacheWrite: model.CostBuckets{{RatePerToken: 1.25, Tokens: 10}}, CacheRead: model.CostBuckets{{RatePerToken: 0.1, Tokens: 5}},
		},
		"claude-fable-5": {
			Input: model.CostBuckets{{RatePerToken: 2, Tokens: 30}}, Output: model.CostBuckets{{RatePerToken: 3, Tokens: 10}},
			CacheWrite: model.CostBuckets{{RatePerToken: 2.5, Tokens: 3}, {RatePerToken: 4, Tokens: 2}},
		},
	}
	if !reflect.DeepEqual(session.ModelCostBreakdowns, wantBreakdowns) {
		t.Fatalf("Parse().ModelCostBreakdowns = %#v, want %#v", session.ModelCostBreakdowns, wantBreakdowns)
	}
}

func TestParseDoesNotInventBreakdownForRecordedCostWithoutPricing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-recorded-cost.jsonl")
	line := `{"type":"assistant","sessionId":"session-recorded-cost","costUSD":1.23,"message":{"id":"msg-recorded","model":"unknown-model","usage":{"input_tokens":10,"output_tokens":2}}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if session.Cost.USD != 1.23 || session.ModelCosts["unknown-model"] != 1.23 {
		t.Fatalf("Parse() recorded cost = %#v / %#v, want 1.23", session.Cost, session.ModelCosts)
	}
	if _, ok := session.ModelCostBreakdowns["unknown-model"]; ok {
		t.Fatalf("Parse().ModelCostBreakdowns = %#v, want no unavailable breakdown", session.ModelCostBreakdowns)
	}
	if len(session.Requests) != 1 {
		t.Fatalf("Parse().Requests = %#v, want recorded-cost request", session.Requests)
	}
	request := session.Requests[0]
	if request.MessageID != "msg-recorded" || request.RequestID != "" ||
		request.Usage.Model != "unknown-model" || request.Usage.InputTokens != 10 ||
		request.Usage.OutputTokens != 2 || request.USD != 1.23 {
		t.Fatalf("Parse().Requests[0] = %#v, want complete recorded-cost ledger entry", request)
	}
}

func TestParseBreakdownTotalMatchesMultiRowModelCostToDisplayedPrecision(t *testing.T) {
	calculator := cost.NewCalculator(cost.Table{"model-a": {
		Input: 5e-6, Output: 3e-5,
		Tiers: []cost.PriceTier{{Threshold: 272_000, Input: 1e-5, Output: new(4.5e-5)}},
	}})
	path := filepath.Join(t.TempDir(), "session-multi-row.jsonl")
	lines := []string{
		`{"type":"assistant","sessionId":"session-multi-row","requestId":"req-a","message":{"id":"msg-a","model":"model-a","usage":{"input_tokens":15224662,"output_tokens":47117160,"cache_creation_input_tokens":20882115,"cache_read_input_tokens":95037078,"cache_creation":{"ephemeral_1h_input_tokens":56166500}}}}`,
		`{"type":"assistant","sessionId":"session-multi-row","requestId":"req-b","message":{"id":"msg-b","model":"model-a","usage":{"input_tokens":15224663,"output_tokens":47117161,"cache_creation_input_tokens":20882116,"cache_read_input_tokens":95037079,"cache_creation":{"ephemeral_1h_input_tokens":56166501}}}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := NewParser(calculator).ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	breakdown := session.ModelCostBreakdowns["model-a"]
	if math.Abs(breakdown.Total()-session.ModelCosts["model-a"]) > 1e-9 {
		t.Fatalf("breakdown total %.17g differs visibly from model cost %.17g", breakdown.Total(), session.ModelCosts["model-a"])
	}
}

func TestParseBuildsUnifiedSessionMetadata(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), mainFixture())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	updated := time.Date(2026, 1, 2, 3, 7, 0, 0, time.UTC)
	if session.ID != "session-main" || session.CWD != "/workspace/starship" || session.Project != "starship" {
		t.Errorf("Parse() identity = ID %q, CWD %q, project %q", session.ID, session.CWD, session.Project)
	}
	if session.GitBranch != "orbit/alpha" || !session.StartedAt.Equal(started) || !session.UpdatedAt.Equal(updated) {
		t.Errorf("Parse() metadata = branch %q, started %v, updated %v", session.GitBranch, session.StartedAt, session.UpdatedAt)
	}
	if session.Messages != 1 {
		t.Errorf("Parse().Messages = %d, want 1", session.Messages)
	}
}

func TestParseCountsMessagesAndToolCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-count.jsonl")
	lines := []string{
		`{"type":"user","timestamp":"2026-01-02T03:00:00Z","sessionId":"s","message":{"role":"user","content":"First question"}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:10Z","sessionId":"s","message":{"id":"a1","model":"claude-opus-4-8","content":[{"type":"text","text":"Answer one"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:20Z","sessionId":"s","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"file.txt"}]}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:30Z","sessionId":"s","message":{"id":"a2","model":"claude-opus-4-8","content":[{"type":"text","text":"Answer two"}],"usage":{"input_tokens":12,"output_tokens":6}}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:40Z","sessionId":"s","message":{"id":"a3","model":"claude-opus-4-8","content":[{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"x"}}],"usage":{"input_tokens":8,"output_tokens":4}}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:50Z","sessionId":"s","message":{"content":[{"type":"tool_use","id":"t3","name":"Agent","input":{}},{"type":"tool_use","id":"t4","name":"Task","input":{}},{"type":"tool_use","id":"t5","name":"Workflow","input":{}},{"type":"thinking","thinking":"Plan"},{"type":"text","text":" "},{"type":"server_tool_use","name":"advisor"}]}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	// One user prompt and two assistant text replies. A tool result, a tool
	// call, and blank text are not messages.
	if session.Messages != 3 {
		t.Errorf("Parse().Messages = %d, want 3", session.Messages)
	}
	if session.ToolCalls != 5 {
		t.Errorf("Parse().ToolCalls = %d, want 5", session.ToolCalls)
	}
}

func TestParseLinksSubagentFiles(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), mainFixture())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if len(session.Subagents) != 2 {
		t.Fatalf("Parse().Subagents = %#v, want two", session.Subagents)
	}
	if session.Subagents[0].ID != "builder" || session.Subagents[1].ID != "scout" {
		t.Errorf("subagent IDs = %q, %q, want builder, scout", session.Subagents[0].ID, session.Subagents[1].ID)
	}
	if session.Subagents[0].Title != "Prepare the vehicle" || session.Subagents[1].Title != "Inspect telemetry" {
		t.Errorf("subagent titles = %q, %q", session.Subagents[0].Title, session.Subagents[1].Title)
	}
}

func TestParsePropagatesSubagentUpdateTime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-main.jsonl")
	subagentDir := filepath.Join(dir, "session-main", "subagents")
	if err := os.MkdirAll(subagentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","timestamp":"2026-01-02T03:00:00Z","sessionId":"session-main","message":{"content":"Start"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subagentDir, "agent-scout.jsonl"), []byte(`{"type":"user","timestamp":"2026-01-02T04:00:00Z","agentId":"scout","message":{"content":"Scout"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	want := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	if !session.UpdatedAt.Equal(want) {
		t.Fatalf("Parse().UpdatedAt = %v, want %v", session.UpdatedAt, want)
	}
}

func TestParseDoesNotFollowSymlinkedSubagentDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-main.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"session-main","message":{"content":"Start"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(dir, "external")
	if err := os.MkdirAll(external, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(external, "agent-linked.jsonl"), []byte(`{"type":"user","agentId":"linked","message":{"content":"Linked"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	companion := filepath.Join(dir, "session-main")
	if err := os.MkdirAll(companion, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(companion, "subagents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(session.Subagents) != 0 {
		t.Fatalf("Parse().Subagents = %#v, want symlink ignored", session.Subagents)
	}
}

func TestParseReportsNestedWalkErrorAndKeepsHealthyChildren(t *testing.T) {
	skipAsRoot(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "session-main.jsonl")
	subagentDir := filepath.Join(dir, "session-main", "subagents")
	blockedDir := filepath.Join(subagentDir, "blocked")
	if err := os.MkdirAll(blockedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"session-main","message":{"content":"Start"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subagentDir, "agent-healthy.jsonl"), []byte(`{"type":"user","agentId":"healthy","message":{"content":"Work"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blockedDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blockedDir, 0o700) })
	var diagnostics []string
	session, err := testParser().ParseWithDiagnosticsContext(t.Context(), path, func(path string, _ error) {
		diagnostics = append(diagnostics, path)
	})
	if err != nil {
		t.Fatalf("ParseWithDiagnostics() error = %v, want partial session", err)
	}
	if len(diagnostics) != 1 || diagnostics[0] != blockedDir {
		t.Fatalf("diagnostics = %#v, want the unreadable directory", diagnostics)
	}
	if len(session.Subagents) != 1 || session.Subagents[0].ID != "healthy" {
		t.Fatalf("healthy children = %#v, want retained sibling", session.Subagents)
	}
}

func TestParseSkipsOversizedRecordAndContinues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-oversized.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"type":"user","timestamp":"2026-01-02T03:00:00Z","sessionId":"session-main","message":{"content":"Start"}}` + "\n",
		`{"type":"progress","data":"` + strings.Repeat("x", 17*1024*1024) + `"}` + "\n",
		`{"type":"assistant","timestamp":"2026-01-02T03:01:00Z","sessionId":"session-main","requestId":"request-a","message":{"id":"message-a","model":"claude-opus-4-8","usage":{"input_tokens":3}}}` + "\n",
	}
	for _, line := range lines {
		if _, err := file.WriteString(line); err != nil {
			file.Close()
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(session.Requests) != 1 || session.Requests[0].Usage.InputTokens != 3 {
		t.Fatalf("Parse().Requests = %#v, want later usage record", session.Requests)
	}
}

func TestParseSkipsNegativeUsageRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-negative.jsonl")
	content := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-01-02T03:00:00Z","requestId":"request-bad","message":{"id":"message-bad","model":"claude-opus-4-8","usage":{"input_tokens":-1}}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:01:00Z","requestId":"request-good","message":{"id":"message-good","model":"claude-opus-4-8","usage":{"input_tokens":3}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(session.Requests) != 1 || session.Requests[0].Usage.InputTokens != 3 {
		t.Fatalf("Parse().Requests = %#v, want only valid usage", session.Requests)
	}
}

// Claude Code logs fast mode at message.usage.speed, the field the Messages API returns.
func TestParseAndLoadEventsPriceFastModeFromMessageUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-fast.jsonl")
	line := `{"type":"assistant","sessionId":"session-fast","requestId":"request-fast","message":{"id":"message-fast","model":"model-a","content":[{"type":"text","text":"Course plotted"}],"usage":{"input_tokens":2,"speed":"fast"}}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	pricing := cost.Pricing{Input: 1}
	pricing.ProviderSpecificEntry.Fast = 3
	parser := NewParser(cost.NewCalculator(cost.Table{"model-a": pricing}))

	session, err := parser.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if got := session.Cost.USD; got != 6 {
		t.Fatalf("Parse().Cost.USD = %v, want 6 at the fast multiplier", got)
	}
	if err := parser.LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Cost.Total() != 6 {
		t.Fatalf("LoadNodeEvents().Events = %#v, want one event costing 6", session.Events)
	}
}

// A request without a message ID is never merged, so the advisor usage that it
// carries must not be merged either.
func TestParseKeepsAdvisorUsageWithoutMessageIDSeparate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-advisor-no-id.jsonl")
	line := func(advisorInput int) string {
		return `{"type":"assistant","message":{"model":"claude-opus-4-8","usage":{"input_tokens":1,"iterations":[` +
			`{"type":"advisor_message","model":"claude-fable-5","input_tokens":` + strconv.Itoa(advisorInput) + `}]}}}`
	}
	content := line(1000) + "\n" + line(2000) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if got := session.ModelCosts["claude-fable-5"]; got != 6000 {
		t.Fatalf("advisor model cost = %v, want 6000 from both requests", got)
	}
	for _, request := range session.Requests {
		if request.MessageID != "" {
			t.Fatalf("Requests = %#v, want no synthetic message ID that cross-session dedup could match", session.Requests)
		}
	}
}

func TestLoadEventsBuildsLinkedClaudeTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-detail.jsonl")
	content := strings.Join([]string{
		`{"type":"user","timestamp":"2026-01-02T03:00:00Z","message":{"content":"Inspect the engine"}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"model":"claude-opus-4-8","content":[{"type":"thinking","thinking":"Check the engine state"},{"type":"tool_use","id":"tool-read","name":"Read","input":{"file_path":"/workspace/starship/engine.go"}}]}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:03Z","message":{"content":[{"type":"tool_result","tool_use_id":"tool-read","content":"engine ready"}]}}`,
		`{"type":"system","timestamp":"2026-01-02T03:00:04Z","message":{"content":"<system-reminder>ignore this</system-reminder>"}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:05Z","message":{"model":"claude-opus-4-8","content":[{"type":"text","text":"The engine is ready."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	wantKinds := []model.EventKind{model.EventUser, model.EventThinking, model.EventToolCall, model.EventToolResult, model.EventAssistantText}
	gotKinds := make([]model.EventKind, 0, len(session.Events))
	for _, event := range session.Events {
		gotKinds = append(gotKinds, event.Kind)
	}
	if !reflect.DeepEqual(gotKinds, wantKinds) {
		t.Fatalf("LoadNodeEvents() kinds = %v, want %v", gotKinds, wantKinds)
	}
	call := session.Events[2]
	if call.ToolName != "Read" || call.ToolInput != "/workspace/starship/engine.go" || call.ResultSummary != "engine ready" || call.Duration != 2*time.Second {
		t.Fatalf("linked tool call = %#v", call)
	}
}

func TestLoadEventsAttachesRequestUsageToAssistantTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-usage.jsonl")
	content := strings.Join([]string{
		`{"type":"user","timestamp":"2026-01-02T03:00:00Z","message":{"content":"Inspect the engine"}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"model":"claude-opus-4-8","content":[{"type":"thinking","thinking":"Check the state"},{"type":"text","text":"The engine is ready."}],"usage":{"input_tokens":3000,"output_tokens":4000,"cache_read_input_tokens":37000,"cache_creation_input_tokens":500}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	var withUsage []int
	for index, event := range session.Events {
		if event.Usage != nil {
			withUsage = append(withUsage, index)
		}
	}
	if len(withUsage) != 1 || session.Events[withUsage[0]].Kind != model.EventThinking {
		t.Fatalf("events carrying usage = %v, want the single thinking block", withUsage)
	}
	usage := session.Events[withUsage[0]].Usage
	if usage.PromptTokens() != 40_500 || usage.FlowTokens() != 7_500 {
		t.Fatalf("attached usage prompt=%d flow=%d, want 40500 and 7500", usage.PromptTokens(), usage.FlowTokens())
	}
}

func TestLoadEventsAttributesStreamedRequestOnceAtMaxUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-stream.jsonl")
	content := strings.Join([]string{
		`{"type":"user","timestamp":"2026-01-02T03:00:00Z","message":{"content":"Chart the route"}}`,
		`{"type":"assistant","requestId":"req-a","timestamp":"2026-01-02T03:00:01Z","message":{"id":"msg-a","model":"claude-opus-4-8","content":[{"type":"text","text":"Working on it."}],"usage":{"input_tokens":2,"output_tokens":5,"cache_read_input_tokens":1000}}}`,
		`{"type":"assistant","requestId":"req-a","timestamp":"2026-01-02T03:00:02Z","message":{"id":"msg-a","model":"claude-opus-4-8","content":[{"type":"tool_use","id":"tool-read","name":"Read","input":{"file_path":"/workspace/map.go"}}],"usage":{"input_tokens":2,"output_tokens":339,"cache_read_input_tokens":1000}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	var withUsage []int
	for index, event := range session.Events {
		if event.Usage != nil {
			withUsage = append(withUsage, index)
		}
	}
	if len(withUsage) != 1 || session.Events[withUsage[0]].Kind != model.EventAssistantText {
		t.Fatalf("events carrying usage = %v, want the single text head", withUsage)
	}
	if got := session.Events[withUsage[0]].Usage.OutputTokens; got != 339 {
		t.Fatalf("attached output = %d, want the streamed maximum 339", got)
	}
}

func TestLoadEventsLinksSubagentAtSpawn(t *testing.T) {
	parentPath := filepath.Join(t.TempDir(), "session-detail.jsonl")
	parent := strings.Join([]string{
		`{"type":"user","timestamp":"2026-01-02T03:00:00Z","message":{"content":"Survey the route"}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"model":"claude-opus-4-8","content":[{"type":"tool_use","id":"tool-agent","name":"Agent","input":{"description":"Scout terrain","subagent_type":"Explore"}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(parentPath, []byte(parent), 0o600); err != nil {
		t.Fatal(err)
	}
	subagent := &model.Session{ID: "scout", Title: "Scout terrain", Agent: model.AgentClaude}
	session := &model.Session{Path: parentPath, Agent: model.AgentClaude, Subagents: []*model.Session{subagent}}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	if len(session.Events) != 2 || session.Events[1].Kind != model.EventSubagent || session.Events[1].Subagent != subagent {
		t.Fatalf("spawn event = %#v", session.Events)
	}
}

func TestLoadEventsTaskFallbackSkipsWorkflowGroup(t *testing.T) {
	parsed, err := testParser().ParseContext(t.Context(), workflowFixture())
	if err != nil {
		t.Fatal(err)
	}
	direct, group := parsed.Subagents[0], parsed.Subagents[1]
	parsed.Subagents = []*model.Session{group, direct}

	if err := testParser().LoadNodeEvents(context.Background(), parsed); err != nil {
		t.Fatal(err)
	}
	for _, event := range parsed.Events {
		if event.Kind == model.EventSubagent && event.ToolName == "Task" {
			if event.Subagent != direct {
				t.Fatalf("Task fallback linked to %#v, want direct child", event.Subagent)
			}
			return
		}
	}
	t.Fatal("Task event not found")
}

func TestLoadEventsLinksWorkflowByRunIDAndNamesGroup(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), workflowFixture())
	if err != nil {
		t.Fatal(err)
	}
	target := session.Subagents[1]
	target.Title = target.ID
	decoy := &model.Session{ID: "wf-decoy-run", Agent: model.AgentClaude, Path: session.Path + "#wf-decoy-run", Title: "Decoy", Group: true}
	session.Subagents = append([]*model.Session{decoy}, session.Subagents...)
	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	for _, event := range session.Events {
		if event.Kind == model.EventSubagent && event.ToolName == "Workflow" {
			if event.Subagent == nil || event.Subagent.ID != "wf-river-run" || event.AgentID != "wf-river-run" {
				t.Fatalf("Workflow event = %#v, want matching run group", event)
			}
			if event.Subagent.Title != "River survey" {
				t.Fatalf("workflow title = %q, want River survey", event.Subagent.Title)
			}
			if event.Subagent != target || decoy.Title != "Decoy" {
				t.Fatalf("run ID binding target = %#v, decoy title = %q", event.Subagent, decoy.Title)
			}
			if err := testParser().LoadNodeEvents(context.Background(), event.Subagent.Subagents[0]); err != nil {
				t.Fatal(err)
			}
			if rows := event.Subagent.Subagents[0].Events; len(rows) != 2 || rows[0].Text != "Map the river channels" || rows[1].Kind != model.EventUsage {
				t.Fatalf("nested workflow events = %#v, want loaded child timeline", event.Subagent.Subagents[0].Events)
			}
			return
		}
	}
	t.Fatal("Workflow event not found")
}

func TestLoadEventsKeepsInflightWorkflowEventWithoutGroup(t *testing.T) {
	path := filepath.Join("testdata", "workflow", "subagents", "session-workflow", "subagents", "workflows", "fixture-inflight.jsonl")
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	for _, event := range session.Events {
		if event.Kind == model.EventSubagent && event.ToolName == "Workflow" {
			if event.Subagent != nil || event.AgentID != "" || event.ResultSummary != "launched" {
				t.Fatalf("in-flight Workflow event = %#v, want associated result without group", event)
			}
			return
		}
	}
	t.Fatalf("in-flight events = %#v, want Workflow subagent event", session.Events)
}

func TestLoadEventsMatchesSpawnPastNonStringToolInput(t *testing.T) {
	dir := t.TempDir()
	parentPath := filepath.Join(dir, "session-detail.jsonl")
	for _, name := range []string{"builder", "scout"} {
		path := filepath.Join(dir, "agent-"+name+".jsonl")
		if err := os.WriteFile(path, []byte(`{"type":"user","message":{"content":"Work"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	parent := `{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"content":[{"type":"tool_use","id":"tool-agent","name":"Agent","input":{"run_in_background":true,"max_turns":12,"subagent_type":"Scout"}}]}}` + "\n"
	if err := os.WriteFile(parentPath, []byte(parent), 0o600); err != nil {
		t.Fatal(err)
	}
	builder := &model.Session{ID: "builder", Title: "Build", Path: filepath.Join(dir, "agent-builder.jsonl"), Agent: model.AgentClaude}
	scout := &model.Session{ID: "scout", Title: "Scout", Path: filepath.Join(dir, "agent-scout.jsonl"), Agent: model.AgentClaude}
	session := &model.Session{Path: parentPath, Agent: model.AgentClaude, Subagents: []*model.Session{builder, scout}}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if session.Events[0].Subagent != scout {
		t.Fatalf("spawn linked to %#v, want scout matched by subagent_type", session.Events[0].Subagent)
	}
}

func TestLoadEventsUsesAgentIDToDisambiguateSpawn(t *testing.T) {
	dir := t.TempDir()
	parentPath := filepath.Join(dir, "session-detail.jsonl")
	for _, name := range []string{"builder", "scout"} {
		path := filepath.Join(dir, "agent-"+name+".jsonl")
		if err := os.WriteFile(path, []byte(`{"type":"user","message":{"content":"Work"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	parent := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"content":[{"type":"tool_use","id":"tool-agent","name":"Agent","input":{"description":"Investigate"}}]}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:02Z","toolUseResult":{"agentId":"scout"},"message":{"content":[{"type":"tool_result","tool_use_id":"tool-agent","content":"done"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(parentPath, []byte(parent), 0o600); err != nil {
		t.Fatal(err)
	}
	builder := &model.Session{ID: "builder", Title: "Build", Path: filepath.Join(dir, "agent-builder.jsonl"), Agent: model.AgentClaude}
	scout := &model.Session{ID: "scout", Title: "Scout", Path: filepath.Join(dir, "agent-scout.jsonl"), Agent: model.AgentClaude}
	session := &model.Session{Path: parentPath, Agent: model.AgentClaude, Subagents: []*model.Session{builder, scout}}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if session.Events[0].Subagent != scout {
		t.Fatalf("spawn linked to %#v, want scout", session.Events[0].Subagent)
	}
}

// writeSpawnFixture writes a session whose flat subagents carry the given
// sidecars, keyed by agent ID. An empty sidecar writes no file.
func writeSpawnFixture(t *testing.T, parentLines []string, sidecars map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "session-garden.jsonl")
	subagentDir := filepath.Join(dir, "session-garden", "subagents")
	if err := os.MkdirAll(subagentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(parentLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for id, sidecar := range sidecars {
		content := `{"type":"user","agentId":` + strconv.Quote(id) + `,"message":{"content":"Walk the ` + id + ` path"}}` + "\n"
		if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+id+".jsonl"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if sidecar == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(subagentDir, "agent-"+id+".meta.json"), []byte(sidecar), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func spawnLine(callID, description string) string {
	return `{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"content":[{"type":"tool_use","id":` + strconv.Quote(callID) + `,"name":"Agent","input":{"description":` + strconv.Quote(description) + `}}]}}`
}

// spawnAgentIDs returns the agent ID that each spawn event links, in
// transcript order. An unlinked spawn yields "".
func spawnAgentIDs(t *testing.T, path string) (*model.Session, []string) {
	t.Helper()
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, event := range session.Events {
		if event.Kind != model.EventSubagent {
			continue
		}
		if event.Subagent != nil && event.Subagent.ID != event.AgentID {
			t.Fatalf("spawn %s links %q as %q, want matching IDs", event.CallID, event.Subagent.ID, event.AgentID)
		}
		ids = append(ids, event.AgentID)
	}
	return session, ids
}

func TestLoadEventsLinksSpawnByMetadataToolUseID(t *testing.T) {
	path := writeSpawnFixture(t, []string{
		spawnLine("call-hedge", "Trim hedges"),
		spawnLine("call-pond", "Clear pond"),
	}, map[string]string{
		"alpha": `{"toolUseId":"call-pond"}`,
		"beta":  `{"toolUseId":"call-hedge"}`,
	})
	if _, got := spawnAgentIDs(t, path); !reflect.DeepEqual(got, []string{"beta", "alpha"}) {
		t.Fatalf("spawn links = %q, want call-hedge -> beta and call-pond -> alpha", got)
	}
}

func TestLoadEventsKeepsClaimedSubagentFromUnmatchedSpawn(t *testing.T) {
	// The rejected call-lost names beta, and the walk visits beta before
	// omega, so either guess would take beta if it did not skip claimed
	// subagents.
	path := writeSpawnFixture(t, []string{
		spawnLine("call-pond", "Clear pond"),
		spawnLine("call-lost", "beta"),
		`{"type":"user","timestamp":"2026-01-02T03:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"call-lost","content":"unknown agent type","is_error":true}]}}`,
		spawnLine("call-hedge", "Trim hedges"),
	}, map[string]string{
		"alpha": `{"toolUseId":"call-pond"}`,
		"beta":  `{"toolUseId":"call-hedge"}`,
		"omega": "",
	})
	if _, got := spawnAgentIDs(t, path); !reflect.DeepEqual(got, []string{"alpha", "omega", "beta"}) {
		t.Fatalf("spawn links = %q, want call-pond -> alpha, call-lost -> sidecar-free omega, call-hedge -> beta", got)
	}
}

func TestLoadEventsIgnoresEmptySpawnCallID(t *testing.T) {
	path := writeSpawnFixture(t, []string{
		spawnLine("call-hedge", "alpha"),
		spawnLine("", "Unnamed"),
	}, map[string]string{"alpha": "", "beta": ""})
	if _, got := spawnAgentIDs(t, path); !reflect.DeepEqual(got, []string{"alpha", "beta"}) {
		t.Fatalf("spawn links = %q, want the ID-less spawn to take the free beta", got)
	}
}

func TestParseDecodesEachSidecarFieldAlone(t *testing.T) {
	t.Run("malformed toolUseId keeps parentAgentId", func(t *testing.T) {
		path := writeSpawnFixture(t, []string{spawnLine("call-hedge", "Trim hedges")}, map[string]string{
			"alpha": `{"toolUseId":"call-hedge"}`,
			"beta":  `{"toolUseId":7,"parentAgentId":"alpha"}`,
		})
		session, got := spawnAgentIDs(t, path)
		if len(session.Subagents) != 1 || len(session.Subagents[0].Subagents) != 1 || session.Subagents[0].Subagents[0].ID != "beta" {
			t.Fatalf("root subagents = %#v, want beta nested under alpha", session.Subagents)
		}
		if !reflect.DeepEqual(got, []string{"alpha"}) {
			t.Fatalf("spawn links = %q, want call-hedge -> alpha", got)
		}
	})
	t.Run("malformed parentAgentId keeps toolUseId", func(t *testing.T) {
		path := writeSpawnFixture(t, []string{spawnLine("call-hedge", "Trim hedges")}, map[string]string{
			"alpha": "",
			"beta":  `{"parentAgentId":7,"toolUseId":"call-hedge"}`,
		})
		session, got := spawnAgentIDs(t, path)
		if len(session.Subagents) != 2 {
			t.Fatalf("root subagents = %#v, want alpha and beta at root", session.Subagents)
		}
		if !reflect.DeepEqual(got, []string{"beta"}) {
			t.Fatalf("spawn links = %q, want call-hedge -> beta", got)
		}
	})
}

func TestLoadEventsDropsHardNoise(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-noise.jsonl")
	content := strings.Join([]string{
		`{"type":"user","timestamp":"2026-01-02T03:00:00Z","message":{"content":"Warmup"}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:01Z","message":{"content":"<system-reminder>hidden metadata</system-reminder>"}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:02Z","message":{"content":"<permission-preamble>hidden policy</permission-preamble>"}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:03Z","message":{"content":"Plot the trajectory"}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:04Z","message":{"content":[{"type":"text","text":"<system-reminder>hidden metadata</system-reminder>"},{"type":"text","text":"Confirm the orbit"}]}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:05Z","message":{"model":"claude-opus-4-8","content":[{"type":"text","text":"Trajectory ready\n<system-reminder>hidden metadata</system-reminder>"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	want := []string{"Plot the trajectory", "Confirm the orbit", "Trajectory ready"}
	if len(session.Events) != len(want) {
		t.Fatalf("LoadNodeEvents() = %#v, want %d meaningful events", session.Events, len(want))
	}
	for index, text := range want {
		if session.Events[index].Text != text {
			t.Fatalf("event %d text = %q, want %q", index, session.Events[index].Text, text)
		}
	}
	if session.Events[1].Kind != model.EventUser || session.Events[2].Kind != model.EventAssistantText {
		t.Fatalf("mixed-content event kinds = %q, %q", session.Events[1].Kind, session.Events[2].Kind)
	}
}

func TestLoadEventsDropsLocalCommandCaveat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-caveat.jsonl")
	record := `{"type":"user","message":{"content":"<local-command-caveat>Caveat: fictional notice.</local-command-caveat>"}}` + "\n"
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	if len(session.Events) != 0 {
		t.Fatalf("LoadNodeEvents().Events = %#v, want caveat suppressed", session.Events)
	}
}

func TestLoadEventsCleansLocalCommandCaveatBeforeProse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-caveat-prose.jsonl")
	record := `{"type":"user","message":{"content":"<local-command-caveat>Caveat: fictional notice.</local-command-caveat>\nContinue the survey"}}` + "\n"
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	if len(session.Events) != 1 {
		t.Fatalf("LoadNodeEvents().Events = %#v, want one prose event", session.Events)
	}
	event := session.Events[0]
	if event.Text != "Continue the survey" || event.Harness {
		t.Fatalf("event = %#v, want cleaned human prose", event)
	}
}

func TestLoadEventsClassifiesClaudeUserTurns(t *testing.T) {
	tests := []struct {
		name        string
		record      string
		wantHarness bool
	}{
		{name: "meta", record: `{"type":"user","isMeta":true,"message":{"content":"Injected skill body"}}`, wantHarness: true},
		{name: "compact summary", record: `{"type":"user","isCompactSummary":true,"message":{"content":"Prior conversation summary"}}`, wantHarness: true},
		{name: "system prompt source", record: `{"type":"user","promptSource":"system","message":{"content":"Runtime instructions"}}`, wantHarness: true},
		{name: "non-human origin", record: `{"type":"user","origin":{"kind":"task-notification"},"message":{"content":"Background task completed"}}`, wantHarness: true},
		{name: "missing slash", record: `{"type":"user","message":{"content":"<command-name>survey</command-name>"}}`, wantHarness: true},
		{name: "command wrapper after hard noise", record: `{"type":"user","message":{"content":"<system-reminder>Hidden metadata</system-reminder>\n<command-name>/survey</command-name>"}}`},
		{name: "bash output wrapper", record: `{"type":"user","message":{"content":"<bash-stdout>route clear</bash-stdout>"}}`, wantHarness: true},
		{name: "interruption notice", record: `{"type":"user","message":{"content":"[Request interrupted by user]"}}`, wantHarness: true},
		{name: "typed prompt", record: `{"type":"user","promptSource":"typed","origin":{"kind":"human"},"message":{"content":"Survey the northern ridge"}}`},
		{name: "missing origin", record: `{"type":"user","message":{"content":"Survey the southern ridge"}}`},
		{name: "malformed marker fields", record: `{"type":"user","isMeta":"true","isCompactSummary":[],"promptSource":7,"origin":{"kind":"human"},"message":{"content":"Survey the eastern ridge"}}`},
		{name: "malformed origin", record: `{"type":"user","origin":"human","message":{"content":"Survey the western ridge"}}`},
		{name: "marker precedes human origin", record: `{"type":"user","isMeta":true,"origin":{"kind":"human"},"message":{"content":"Base directory for this skill: /workspace/skills/survey"}}`, wantHarness: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, []byte(test.record+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session := &model.Session{Path: path, Agent: model.AgentClaude}

			if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
				t.Fatalf("LoadNodeEvents() error = %v", err)
			}
			if len(session.Events) != 1 || session.Events[0].Kind != model.EventUser {
				t.Fatalf("LoadNodeEvents().Events = %#v, want one user event", session.Events)
			}
			if got := session.Events[0].Harness; got != test.wantHarness {
				t.Errorf("Event.Harness = %t, want %t", got, test.wantHarness)
			}
		})
	}
}

func TestSlashCommandText(t *testing.T) {
	tests := []struct {
		name, text, markers, want string
		harness                   bool
	}{
		{name: "built-in with args", text: "<command-name>\u00a0/goal\u00a0</command-name>\n   <command-message>goal</command-message>\n   <command-args>  compare a < b &amp; c  </command-args>", want: "/goal compare a < b &amp; c"},
		{name: "built-in with empty args", text: "<command-name>/compact</command-name>\n<command-message>compact</command-message>\n<command-args> </command-args>", want: "/compact"},
		{name: "skill with args", text: "<command-message>survey</command-message>\n<command-name>/survey</command-name>\n<command-args>inspect\nthe grove</command-args>", want: "/survey inspect\nthe grove"},
		{name: "skill without args", text: "<command-message>survey</command-message>\n<command-name>/survey</command-name>", want: "/survey"},
		{name: "missing name", text: "<command-message>survey</command-message>", harness: true},
		{name: "empty name", text: "<command-name> </command-name>", harness: true},
		{name: "unclosed name", text: "<command-name>/survey", harness: true},
		{name: "quoted markup", text: "Explain <command-name>/survey</command-name>"},
		{name: "meta", text: "<command-name>/survey</command-name>", markers: `"isMeta":true,`, want: "/survey", harness: true},
		{name: "peer", text: "<command-name>/survey</command-name>", markers: `"origin":{"kind":"peer"},`, want: "/survey", harness: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			line := `{"type":"user",` + test.markers + `"message":{"content":` + strconv.Quote(test.text) + `}}`
			if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session := &model.Session{Path: path}
			if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
				t.Fatal(err)
			}
			want := test.want
			if want == "" {
				want = test.text
			}
			if len(session.Events) != 1 {
				t.Fatalf("got %d events, want one", len(session.Events))
			}
			event := session.Events[0]
			if event.Kind != model.EventUser || event.Text != want || event.Harness != test.harness {
				t.Errorf("got (%s, %q, harness %t), want user %q, harness %t", event.Kind, event.Text, event.Harness, want, test.harness)
			}
		})
	}
}

func TestSlashCommandTwins(t *testing.T) {
	const plain = `"message":{"content":"/compact"}`
	const wrapped = `"message":{"content":"<command-name>/compact</command-name>"}`
	const queued = `"attachment":{"type":"queued_command","prompt":"<command-name>/compact</command-name>"}`
	record := func(kind, stamp, body string) string {
		return `{"type":"` + kind + `","timestamp":"` + stamp + `",` + body + `}`
	}
	const start = "2026-01-02T03:00:00Z"
	tests := []struct {
		name      string
		lines     []string
		wantLines []int
	}{
		{"compaction between twins", []string{
			record("user", start, plain),
			record("system", "2026-01-02T03:05:00Z", `"subtype":"compact_boundary"`),
			record("user", "2026-01-02T03:05:01Z", `"isCompactSummary":true,"message":{"content":"Survey summary"}`),
			record("user", "2026-01-02T03:00:00.074Z", wrapped),
		}, []int{0, 1, 2}},
		{"inclusive second across input paths", []string{
			record("user", start, plain), record("attachment", "2026-01-02T03:00:01Z", queued),
		}, []int{0}},
		{"outside window", []string{
			record("user", start, plain), record("user", "2026-01-02T03:00:01.001Z", wrapped),
		}, []int{0, 1}},
		{"consecutive wrappers", []string{
			record("user", start, wrapped), record("attachment", start, queued),
		}, []int{0, 1}},
		{"plain marked as harness", []string{
			record("user", start, `"isMeta":true,`+plain), record("user", start, wrapped),
		}, []int{0, 1}},
		{"different command at same time", []string{
			record("user", start, `"message":{"content":"/compact the grove"}`), record("user", start, wrapped),
		}, []int{0, 1}},
		{"tool result beside twin", []string{
			record("user", start, plain),
			record("user", start, `"message":{"content":[{"type":"text","text":"<command-name>/compact</command-name>"},{"type":"tool_result","content":"route clear"}]}`),
		}, []int{0, 1}},
		{"earlier record stamped later", []string{
			record("user", "2026-01-02T03:00:00.001Z", plain), record("user", start, wrapped),
		}, []int{0, 1}},
		{"equal timestamp despite intervening plain command", []string{
			record("user", start, plain), record("user", "2026-01-02T03:02:00Z", plain),
			record("user", start, wrapped),
		}, []int{0, 1}},
		{"missing timestamps", []string{
			record("user", "", plain), record("user", "", wrapped),
		}, []int{0, 1}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(test.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session := &model.Session{Path: path}
			if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
				t.Fatal(err)
			}
			if len(session.Events) != len(test.wantLines) {
				t.Fatalf("got %d events, want %d", len(session.Events), len(test.wantLines))
			}
			for i, line := range test.wantLines {
				if session.Events[i].RecordRef.Digest != sha256.Sum256([]byte(test.lines[line])) {
					t.Errorf("event %d should point to fixture record %d", i, line)
				}
				if strings.Contains(test.lines[line], `"tool_result"`) && session.Events[i].Kind != model.EventToolResult {
					t.Errorf("event %d = %s, want tool result", i, session.Events[i].Kind)
				}
			}
		})
	}
}

func QueuedCommandFixtureLines() []string {
	return []string{
		`{"type":"user","timestamp":"2026-01-02T03:00:00Z","sessionId":"session-grove","message":{"content":"Survey the grove"}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"id":"message-survey","model":"claude-opus-4-8","content":[{"type":"tool_use","id":"call-survey","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
		`{"type":"attachment","timestamp":"2026-01-02T03:00:02Z","attachment":{"type":"queued_command","prompt":"Mark the amber trail","isMeta":false,"origin":{"kind":"human"},"commandMode":"prompt"}}`,
		`{"type":"attachment","timestamp":"2026-01-02T03:00:03Z","attachment":{"type":"queued_command","prompt":[{"type":"text","text":"The grove scout finished"},{"type":"text","text":"Check the eastern gate"}],"origin":{"kind":"task-notification"}}}`,
		`{"type":"assistant","timestamp":"2026-01-02T03:00:04Z","message":{"content":[{"type":"text","text":"Trail marked"}]}}`,
	}
}

func TestQueuedCommandsAppearAsUserTurns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-grove.jsonl")
	lines := QueuedCommandFixtureLines()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	parser := testParser()
	session, err := parser.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	parts := newMemoryParts()
	assertPartsParity(t, parser, path, parts)
	session = assertResumedPartsParity(t, parser, path, parts)
	if session.Messages != 4 || session.ToolCalls != 1 || session.Title != "Survey the grove" {
		t.Fatalf("summary = messages %d, tools %d, title %q, want 4, 1, original prompt", session.Messages, session.ToolCalls, session.Title)
	}
	if err := parser.LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	wantKinds := []model.EventKind{model.EventUser, model.EventToolCall, model.EventUser, model.EventUser, model.EventAssistantText}
	if len(session.Events) != len(wantKinds) {
		t.Fatalf("events = %#v, want %d events", session.Events, len(wantKinds))
	}
	var offset int64
	for i, event := range session.Events {
		if event.Kind != wantKinds[i] {
			t.Errorf("event %d kind = %s, want %s", i, event.Kind, wantKinds[i])
		}
		wantTime := time.Date(2026, 1, 2, 3, 0, i, 0, time.UTC)
		if !event.Timestamp.Equal(wantTime) {
			t.Errorf("event %d timestamp = %s, want %s", i, event.Timestamp, wantTime)
		}
		wantRef := model.RecordRef{Path: path, Offset: offset, Length: int64(len(lines[i])), Digest: sha256.Sum256([]byte(lines[i]))}
		if event.RecordRef != wantRef {
			t.Errorf("event %d record = %#v, want %#v", i, event.RecordRef, wantRef)
		}
		offset += int64(len(lines[i]) + 1)
	}
	if event := session.Events[2]; event.Text != "Mark the amber trail" || event.Harness || event.Usage != nil {
		t.Errorf("human queued event = %#v, want human prompt without usage", event)
	}
	if event := session.Events[3]; event.Text != "The grove scout finished\nCheck the eastern gate" || !event.Harness || event.Usage != nil {
		t.Errorf("notification queued event = %#v, want harness prompt without usage", event)
	}
	if got := session.TotalUsage().TotalTokens(); got != 15 || session.Events[1].Usage == nil || session.Events[1].Usage.TotalTokens() != got {
		t.Errorf("usage = %d, tool event = %#v, want original request's 15 tokens", got, session.Events[1])
	}
}

func TestQueuedCommandTextAndHarness(t *testing.T) {
	tests := []struct {
		name        string
		attachment  string
		wantText    string
		wantTitle   string
		wantHarness bool
	}{
		{name: "absent origin", attachment: `{"type":"queued_command","prompt":"Survey the northern grove"}`, wantText: "Survey the northern grove"},
		{name: "notification mode without origin", attachment: `{"type":"queued_command","commandMode":"task-notification","prompt":"Grove survey complete"}`, wantText: "Grove survey complete", wantHarness: true},
		{name: "notification mode with human origin", attachment: `{"type":"queued_command","commandMode":"task-notification","origin":{"kind":"human"},"prompt":"Soil survey complete"}`, wantText: "Soil survey complete", wantHarness: true},
		{name: "prompt mode without origin", attachment: `{"type":"queued_command","commandMode":"prompt","prompt":"<task-notification>Check the grove"}`, wantText: "<task-notification>Check the grove"},
		{name: "malformed mode before prompt", attachment: `{"commandMode":{},"type":"queued_command","prompt":"Check the canopy"}`, wantText: "Check the canopy"},
		{name: "human origin", attachment: `{"type":"queued_command","prompt":"Survey the southern grove","origin":{"kind":"human"}}`, wantText: "Survey the southern grove"},
		{name: "peer origin", attachment: `{"type":"queued_command","prompt":"Survey the western grove","origin":{"kind":"peer"}}`, wantText: "Survey the western grove", wantHarness: true},
		{name: "coordinator origin", attachment: `{"type":"queued_command","prompt":"Survey the eastern grove","origin":{"kind":"coordinator"}}`, wantText: "Survey the eastern grove", wantHarness: true},
		{name: "meta", attachment: `{"type":"queued_command","prompt":"Inspect the seedlings","isMeta":true,"origin":{"kind":"human"}}`, wantText: "Inspect the seedlings", wantHarness: true},
		{name: "malformed meta before prompt", attachment: `{"isMeta":{},"type":"queued_command","prompt":"Inspect the saplings"}`, wantText: "Inspect the saplings"},
		{name: "valid origin after malformed meta", attachment: `{"isMeta":"true","type":"queued_command","prompt":"Inspect the canopy","origin":{"kind":"peer"}}`, wantText: "Inspect the canopy", wantHarness: true},
		{name: "malformed origin before prompt", attachment: `{"origin":[],"type":"queued_command","prompt":"Inspect the roots"}`, wantText: "Inspect the roots"},
		{name: "malformed origin kind", attachment: `{"origin":{"kind":[]},"type":"queued_command","prompt":"Inspect the soil"}`, wantText: "Inspect the soil"},
		{name: "valid meta after malformed origin", attachment: `{"origin":"human","prompt":"Inspect the clearing","type":"queued_command","isMeta":true}`, wantText: "Inspect the clearing", wantHarness: true},
		{name: "wrapper after cleaning", attachment: `{"type":"queued_command","prompt":[{"type":"text","text":"<system-reminder>Hidden metadata</system-reminder>"},{"type":"text","text":"<command-name>/survey</command-name>\n<command-args>the grove</command-args>"}]}`, wantText: "/survey the grove", wantTitle: "/survey"},
		{name: "empty", attachment: `{"type":"queued_command","prompt":" "}`},
		{name: "missing", attachment: `{"type":"queued_command"}`},
		{name: "null", attachment: `{"type":"queued_command","prompt":null}`},
		{name: "non-text blocks", attachment: `{"type":"queued_command","prompt":[{"type":"image","source":{}}]}`},
		{name: "hard noise", attachment: `{"type":"queued_command","prompt":"<system-reminder>Hidden metadata</system-reminder>"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session-grove.jsonl")
			line := `{"type":"attachment","isMeta":true,"isCompactSummary":true,"promptSource":"system","origin":{"kind":"peer"},"timestamp":"2026-01-02T03:00:00Z","attachment":` + test.attachment + `}`
			if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			parser := testParser()
			session, err := parser.ParseContext(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			parts := newMemoryParts()
			assertPartsParity(t, parser, path, parts)
			session = assertResumedPartsParity(t, parser, path, parts)
			assertChunkedPartsParity(t, []byte(line+"\n"))
			wantMessages := 0
			if test.wantText != "" {
				wantMessages = 1
			}
			wantTitle := test.wantTitle
			if wantTitle == "" {
				wantTitle = model.CleanTitle(test.wantText)
			}
			if session.Messages != wantMessages || session.Title != wantTitle {
				t.Errorf("summary = %d messages, title %q, want %d, %q", session.Messages, session.Title, wantMessages, wantTitle)
			}
			if err := parser.LoadNodeEvents(context.Background(), session); err != nil {
				t.Fatal(err)
			}
			if len(session.Events) != wantMessages {
				t.Fatalf("events = %#v, want %d", session.Events, wantMessages)
			}
			if wantMessages > 0 {
				event := session.Events[0]
				if event.Kind != model.EventUser || event.Text != test.wantText || event.Harness != test.wantHarness {
					t.Errorf("event = %#v, want user text %q, harness %t", event, test.wantText, test.wantHarness)
				}
			}
		})
	}
}

func TestInvalidAttachmentKeepsTimestampsAndNormalRecords(t *testing.T) {
	attachments := []struct {
		raw        string
		queuedText string
	}{
		{raw: `{"type":"image","prompt":{},"origin":"camera","isMeta":[],"note":"queued_command"}`},
		{raw: `{"type":"image","prompt":"Not a queued prompt"}`},
		{raw: `{"type":"queued_command","prompt":{}}`},
		{raw: `{"type":"queued_command","prompt":"Unreadable marker","origin":[]}`, queuedText: "Unreadable marker"},
		{raw: `{"type":"queued_command","prompt":"Unreadable marker","isMeta":{}}`, queuedText: "Unreadable marker"},
		{raw: `{"type":[],"prompt":"queued_command"}`},
		{raw: `"queued_command"`},
	}
	for _, attachment := range attachments {
		t.Run(attachment.raw, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session-grove.jsonl")
			lines := []string{
				`{"attachment":` + attachment.raw + `,"type":"user","timestamp":"2026-01-02T03:00:00Z","message":{"content":"Survey the grove"}}`,
				`{"attachment":` + attachment.raw + `,"type":"assistant","timestamp":"2026-01-02T03:01:00Z","message":{"id":"message-survey","model":"claude-opus-4-8","content":[{"type":"text","text":"Survey underway"},{"type":"tool_use","id":"call-survey","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":5,"output_tokens":2}}}`,
				`{"attachment":` + attachment.raw + `,"type":"attachment","timestamp":"2026-01-02T03:02:00Z"}`,
			}
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			parser := testParser()
			session, err := parser.ParseContext(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			parts := newMemoryParts()
			assertPartsParity(t, parser, path, parts)
			session = assertResumedPartsParity(t, parser, path, parts)
			assertChunkedPartsParity(t, []byte(strings.Join(lines, "\n")+"\n"))
			wantMessages := 2
			if attachment.queuedText != "" {
				wantMessages++
			}
			if session.Messages != wantMessages || session.ToolCalls != 1 || session.TotalUsage().TotalTokens() != 7 || session.Title != "Survey the grove" {
				t.Errorf("summary = %#v, want %d messages and normal usage/tool counts", session, wantMessages)
			}
			start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
			if !session.StartedAt.Equal(start) || !session.UpdatedAt.Equal(start.Add(2*time.Minute)) {
				t.Errorf("timestamps = %s..%s, want %s..%s", session.StartedAt, session.UpdatedAt, start, start.Add(2*time.Minute))
			}
			if err := parser.LoadNodeEvents(context.Background(), session); err != nil {
				t.Fatal(err)
			}
			if len(session.Events) != wantMessages+1 || session.Events[0].Kind != model.EventUser || session.Events[1].Kind != model.EventAssistantText || session.Events[2].Kind != model.EventToolCall {
				t.Fatalf("events = %#v, want normal user, assistant text, tool call, plus readable queued text", session.Events)
			}
			if attachment.queuedText != "" {
				event := session.Events[3]
				if event.Kind != model.EventUser || event.Text != attachment.queuedText || event.Harness {
					t.Errorf("queued event = %#v, want human prompt %q", event, attachment.queuedText)
				}
			}
		})
	}
}

func TestClaudeToolInputSummarizesEditDiff(t *testing.T) {
	input := json.RawMessage(`{"file_path":"/workspace/starship/engine.go","old_string":"old one\nold two","new_string":"new one\nnew two\nnew three"}`)
	if got := claudeToolInput("Edit", input); got != "/workspace/starship/engine.go · +3 −2" {
		t.Fatalf("claudeToolInput() = %q, want terse diff stat", got)
	}
}

func TestLoadEventsExtractsClaudeEditDetail(t *testing.T) {
	session := &model.Session{Path: filepath.Join("testdata", "tool-detail", "subagents", "session-tool-detail.jsonl"), Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[0]
	if call.ToolInput != "/workspace/lunar-lab/route.txt · +2 −2" {
		t.Fatalf("ToolInput = %q, want unchanged collapsed summary", call.ToolInput)
	}
	if call.Detail == nil || call.Detail.Diff != "-ridge one\n-ridge two\n+valley one\n+valley two" {
		t.Fatalf("Detail = %#v, want old-to-new replace block", call.Detail)
	}
}

func TestLoadEventsExtractsClaudeMultiEditDetail(t *testing.T) {
	session := &model.Session{Path: filepath.Join("testdata", "tool-detail", "subagents", "session-tool-detail.jsonl"), Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	want := "-scan ridge\n+scan valley\n\n-mark north\n-mark south\n+mark east\n+mark west"
	if detail := session.Events[2].Detail; detail == nil || detail.Diff != want {
		t.Fatalf("Detail = %#v, want separated replace blocks", detail)
	}
}

func TestLoadEventsExtractsClaudeWriteDetail(t *testing.T) {
	session := &model.Session{Path: filepath.Join("testdata", "tool-detail", "subagents", "session-tool-detail.jsonl"), Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[4]
	if call.ToolInput != "/workspace/lunar-lab/beacon.txt" {
		t.Fatalf("ToolInput = %q, want unchanged file path", call.ToolInput)
	}
	if call.Detail == nil || call.Detail.Diff != "+beacon alpha\n+beacon beta" {
		t.Fatalf("Detail = %#v, want all-added block", call.Detail)
	}
}

func TestLoadEventsPreservesClaudeBashInputDetail(t *testing.T) {
	session := &model.Session{Path: filepath.Join("testdata", "tool-detail", "subagents", "session-tool-detail.jsonl"), Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	want := "survey-route --all\nprintf 'done\\n'"
	call := session.Events[6]
	if call.ToolInput != want {
		t.Fatalf("ToolInput = %q, want existing command", call.ToolInput)
	}
	if call.Detail == nil || call.Detail.Input != want {
		t.Fatalf("Detail = %#v, want multiline command", call.Detail)
	}
}

func TestLoadEventsPreservesClaudeBashOutputDetail(t *testing.T) {
	session := &model.Session{Path: filepath.Join("testdata", "tool-detail", "subagents", "session-tool-detail.jsonl"), Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[6]
	if call.ResultSummary != "exit 7" {
		t.Fatalf("ResultSummary = %q, want unchanged exit summary", call.ResultSummary)
	}
	want := "Error: Exit code 7\nroute blocked\nretry advised"
	if call.Detail == nil || call.Detail.Output != want {
		t.Fatalf("Detail = %#v, want newline-preserving output", call.Detail)
	}
}

func TestClaudeResultTextJoinsTextBlocksWithNewlines(t *testing.T) {
	content := json.RawMessage(`[{"type":"text","text":"first line\nsecond line"},{"type":"text","text":"third line"}]`)
	if got := claudeResultText(content); got != "first line\nsecond line\nthird line" {
		t.Fatalf("claudeResultText() = %q, want joined text blocks", got)
	}
}

func TestLoadEventsExtractsClaudeReadDetail(t *testing.T) {
	session := &model.Session{Path: filepath.Join("testdata", "tool-detail", "subagents", "session-tool-detail.jsonl"), Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[8]
	if call.ToolInput != "/workspace/lunar-lab/map.txt" {
		t.Fatalf("ToolInput = %q, want unchanged file path", call.ToolInput)
	}
	want := "/workspace/lunar-lab/map.txt · offset 4 · limit 8"
	if call.Detail == nil || call.Detail.Input != want {
		t.Fatalf("Detail = %#v, want bounded read range", call.Detail)
	}
}

func TestClaudeToolDetailPrettyPrintsOtherInputs(t *testing.T) {
	input := json.RawMessage(`{"query":"ridge","limit":2}`)
	detail := claudeToolDetail("Grep", input)
	want := "{\n  \"query\": \"ridge\",\n  \"limit\": 2\n}"
	if detail == nil || detail.Input != want {
		t.Fatalf("claudeToolDetail() = %#v, want pretty multiline input", detail)
	}
}

func TestClaudeToolDetailOmitsSubagentTools(t *testing.T) {
	for _, name := range []string{"Agent", "Task"} {
		if detail := claudeToolDetail(name, json.RawMessage(`{"description":"Survey the ridge"}`)); detail != nil {
			t.Errorf("claudeToolDetail(%q) = %#v, want nil", name, detail)
		}
	}
}

func TestClaudeToolDetailPreservesEveryField(t *testing.T) {
	value := "start\n" + strings.Repeat("界", 5000) + "\nend"
	bashInput, err := json.Marshal(map[string]string{"command": value})
	if err != nil {
		t.Fatal(err)
	}
	writeInput, err := json.Marshal(map[string]string{"content": value})
	if err != nil {
		t.Fatal(err)
	}
	if got := claudeToolDetail("Bash", bashInput).Input; got != value {
		t.Fatalf("Input has %d runes, want %d", len([]rune(got)), len([]rune(value)))
	}
	unboundedDiff := "+" + strings.ReplaceAll(value, "\n", "\n+")
	if got := claudeToolDetail("Write", writeInput).Diff; got != unboundedDiff {
		t.Fatalf("Diff has %d runes, want %d", len([]rune(got)), len([]rune(unboundedDiff)))
	}

	path := filepath.Join(t.TempDir(), "session-bounded-output.jsonl")
	call := map[string]any{
		"type": "assistant",
		"message": map[string]any{"content": []any{map[string]any{
			"type": "tool_use", "id": "tool-read", "name": "Read",
			"input": map[string]any{"file_path": "/workspace/lunar-lab/map.txt"},
		}}},
	}
	result := map[string]any{
		"type": "user",
		"message": map[string]any{"content": []any{map[string]any{
			"type": "tool_result", "tool_use_id": "tool-read", "content": value,
		}}},
	}
	callLine, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	resultLine, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(append(callLine, '\n'), append(resultLine, '\n')...), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}
	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if got := session.Events[0].Detail.Output; got != value {
		t.Fatalf("Output has %d runes, want %d", len([]rune(got)), len([]rune(value)))
	}
}

func TestLoadEventsDoesNotAttachClaudeDetailWithoutCallID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-missing-call-id.jsonl")
	content := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"survey-route"}}]}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:02Z","message":{"content":[{"type":"tool_result","content":"unrelated output"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if output := session.Events[0].Detail.Output; output != "" {
		t.Fatalf("Detail.Output = %q, want unlinked result", output)
	}
}

func TestLoadEventsSummarizesBashExit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-bash.jsonl")
	content := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-01-02T03:00:01Z","message":{"content":[{"type":"tool_use","id":"tool-bash","name":"Bash","input":{"command":"check-route"}}]}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"tool-bash","content":"Error: Exit code 7\nroute blocked"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if session.Events[0].ResultSummary != "exit 7" {
		t.Fatalf("ResultSummary = %q, want exit 7", session.Events[0].ResultSummary)
	}
}

func TestLoadEventsKeepsCompactionBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-compact.jsonl")
	line := `{"type":"system","subtype":"compact_boundary","timestamp":"2026-01-02T03:00:00Z","content":"Context compacted","compactMetadata":{"trigger":"manual","preTokens":181900,"postTokens":8389}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventCompact || session.Events[0].Text != "Context compacted" {
		t.Fatalf("events = %#v, want compact boundary", session.Events)
	}
	if got := session.Events[0]; got.CompactTrigger != "manual" || got.ContextBefore != 181900 || got.ContextAfter != 8389 {
		t.Fatalf("compact metadata = %q %d → %d, want manual 181900 → 8389", got.CompactTrigger, got.ContextBefore, got.ContextAfter)
	}
}

func TestLoadEventsCostsAdvisorSubInference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-advisor.jsonl")
	const exec = `"input_tokens":100,"output_tokens":50`
	msgLine := func(content, iterations string) string {
		return `{"type":"assistant","requestId":"req1","message":{"id":"msg1","model":"claude-opus-4-8","content":[` +
			content + `],"usage":{` + exec + `,"iterations":[` + iterations + `]}}}`
	}
	execIter := `{"type":"message","input_tokens":100,"output_tokens":50}`
	advIter := `{"type":"advisor_message","model":"claude-fable-5","input_tokens":1000,"output_tokens":500}`
	lines := strings.Join([]string{
		msgLine(`{"type":"thinking","thinking":"weigh it"}`, execIter),                          // opens the turn
		msgLine(`{"type":"server_tool_use","id":"srv1","name":"advisor","input":{}}`, execIter), // advisor call, usage not yet complete
		msgLine(`{"type":"text","text":"done"}`, execIter+","+advIter),                          // advisor usage completes here
		msgLine(`{"type":"text","text":"done"}`, execIter+","+advIter),                          // re-log must not double count
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	p := testParser()
	session, err := p.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	// Executor opus (100*1 + 50*2 = 200) plus advisor fable (1000*2 + 500*3 = 3500),
	// each counted exactly once across the four lines.
	if got := session.TotalCost().USD; got != 3700 {
		t.Fatalf("TotalCost = %v, want 3700 (executor 200 + advisor 3500)", got)
	}
	if got := session.ModelCosts["claude-fable-5"]; got != 3500 {
		t.Fatalf("advisor model cost = %v, want 3500 priced at the advisor model", got)
	}
	if got := session.TotalUsage(); got.InputTokens != 1100 || got.OutputTokens != 550 {
		t.Fatalf("TotalUsage = %d/%d, want 1100/550", got.InputTokens, got.OutputTokens)
	}
	wantRequests := []model.RequestUsage{
		{MessageID: "msg1", RequestID: "req1", Usage: model.Usage{Model: "claude-opus-4-8", InputTokens: 100, OutputTokens: 50}, USD: 200},
		{MessageID: "msg1\x00advisor\x000", RequestID: "req1", Usage: model.Usage{Model: "claude-fable-5", InputTokens: 1000, OutputTokens: 500}, USD: 3500},
	}
	if !reflect.DeepEqual(session.Requests, wantRequests) {
		t.Fatalf("Requests = %#v, want executor and synthetic advisor ledgers %#v", session.Requests, wantRequests)
	}

	if err := p.LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	var advisors []model.Event
	for _, event := range session.Events {
		if event.Kind == model.EventAdvisor {
			advisors = append(advisors, event)
		}
	}
	if len(advisors) != 1 {
		t.Fatalf("advisor events = %d, want 1", len(advisors))
	}
	got := advisors[0]
	if got.Model != "claude-fable-5" || got.Usage == nil || got.Usage.InputTokens != 1000 || got.Usage.OutputTokens != 500 {
		t.Fatalf("advisor row = model %q usage %+v, want fable-5 1000/500", got.Model, got.Usage)
	}
	if !got.Priced || got.Cost.Total() != 3500 {
		t.Fatalf("advisor row cost = %v (priced=%v), want 3500", got.Cost.Total(), got.Priced)
	}
}

// Claude Code often logs a thinking block with empty text, and the timeline
// drops it. The advisor block can then be the first row of its request.
func TestLoadEventsKeepsExecutorUsageOffAdvisorRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-advisor-first.jsonl")
	line := func(content, iterations string) string {
		return `{"type":"assistant","requestId":"req1","message":{"id":"msg1","model":"claude-opus-4-8","content":[` +
			content + `],"usage":{"input_tokens":100,"output_tokens":50,"iterations":[` + iterations + `]}}}`
	}
	executor := `{"type":"message","input_tokens":100,"output_tokens":50}`
	advisor := `{"type":"advisor_message","model":"claude-fable-5","input_tokens":1000,"output_tokens":500}`
	content := strings.Join([]string{
		line(`{"type":"thinking","thinking":"","signature":"sig"}`, executor),
		line(`{"type":"server_tool_use","id":"srv1","name":"advisor","input":{}}`, executor),
		line(`{"type":"text","text":"done"}`, executor+","+advisor),
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}

	if err := testParser().LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadNodeEvents() error = %v", err)
	}
	var total model.Usage
	for _, event := range session.Events {
		if event.Usage != nil {
			total = total.Add(*event.Usage)
		}
	}
	if total.InputTokens != 1100 || total.OutputTokens != 550 {
		t.Fatalf("timeline usage = %d/%d, want executor plus advisor 1100/550", total.InputTokens, total.OutputTokens)
	}
}

func TestBashResultSummary(t *testing.T) {
	for _, test := range []struct {
		output string
		failed bool
		want   string
	}{
		{"Exit code 7\nroute blocked", true, "exit 7"},
		{"Error: Exit code 7\nroute blocked", true, "exit 7"},
		{"The probe reports: Exit code 7", false, "exit 0"},
		{"The probe was interrupted", true, "error"},
	} {
		if got := claudeResultSummary("Bash", test.output, test.failed); got != test.want {
			t.Errorf("summary of %q = %q, want %q", test.output, got, test.want)
		}
	}
}

func TestTimelineUsesBilledClaudeRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stream.jsonl")
	lines := []string{
		`{"type":"assistant","isSidechain":true,"message":{"id":"r","model":"m","content":[{"type":"text","text":"first"}],"usage":{"output_tokens":7}}}`,
		`{"type":"assistant","requestId":"a","message":{"id":"r","model":"m","content":[{"type":"text","text":"second"}],"usage":{"output_tokens":3}}}`,
		`{"type":"assistant","requestId":"a","costUSD":2,"message":{"id":"r","model":"m","content":[],"usage":{"output_tokens":3,"speed":"fast"}}}`,
		`{"type":"assistant","message":{"model":"claude-opus-4-8","content":[],"usage":{"output_tokens":3}}}`,
		`{"type":"assistant","content":[],"costUSD":1,"message":{"model":"m","usage":{}}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	p := testParser()
	session, err := p.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Requests) != 3 || len(session.Events) != 4 || session.Events[1].Usage != nil {
		t.Fatalf("requests=%d events=%d", len(session.Requests), len(session.Events))
	}
	for i, index := range []int{0, 2, 3} {
		e := session.Events[index]
		r := session.Requests[i]
		if !reflect.DeepEqual(e.Usage, &r.Usage) || (r.Usage.CostUSD == nil && e.Cost.Total() != r.USD) {
			t.Errorf("event %d usage=%+v cost=%v want %+v", index, e.Usage, e.Cost.Total(), r)
		}
		if i > 0 && (e.Kind != model.EventUsage || e.RecordRef.Offset != int64(len(strings.Join(lines[:index+1], "\n"))+1)) {
			t.Errorf("missing usage record at line %d", index+2)
		}
	}
}

func TestAdvisorUsageCanPrecedeBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "advisor.jsonl")
	lines := `{"type":"assistant","message":{"id":"r","model":"m","usage":{"input_tokens":1,"iterations":[{"type":"advisor_message","model":"a","input_tokens":2}]}}}
{"type":"assistant","message":{"id":"r","model":"m","content":[{"type":"server_tool_use","id":"call","name":"advisor"}]}}`
	if err := os.WriteFile(path, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path}
	if err := testParser().LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 2 || session.Events[0].Kind != model.EventUsage || session.Events[1].Kind != model.EventAdvisor || session.Events[1].Model != "a" {
		t.Fatalf("want separate executor and advisor events, got %d rows", len(session.Events))
	}
}

func TestDetailStopsAtEachTranscriptSnapshot(t *testing.T) {
	path := writeSpawnFixture(t, []string{spawnLine("spawn", "garden")}, map[string]string{"scout": ""})
	child := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", "agent-scout.jsonl")
	if err := os.WriteFile(child, []byte(`{"type":"user","agentId":"scout","message":{"content":"look"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	p := testParser()
	root, err := p.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range []*model.Session{root, root.Subagents[0]} {
		data, err := os.ReadFile(node.Path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(node.Path, append(data, "\n"+`{"type":"user","message":{"content":"later"}}`...), 0600); err != nil {
			t.Fatal(err)
		}
		if err := p.LoadNodeEvents(t.Context(), node); err != nil {
			t.Fatal(err)
		}
		if node.SourceSize != int64(len(data)) || len(node.Events) != 1 {
			t.Errorf("snapshot=%d want %d, events=%d want 1", node.SourceSize, len(data), len(node.Events))
		}
	}
}

func TestMissingCallTimeHasNoDuration(t *testing.T) {
	path := writeSpawnFixture(t, []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Read","input":{}}]}}`,
		`{"type":"user","timestamp":"2026-01-02T03:00:03Z","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"ready"}]}}`,
	}, nil)
	s := &model.Session{Path: path}
	if err := testParser().LoadNodeEvents(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if call := s.Events[0]; call.ResultSummary != "ready" || call.Duration != 0 {
		t.Fatalf("summary=%q duration=%v", call.ResultSummary, call.Duration)
	}
}
