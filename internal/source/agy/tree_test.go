package agy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

const rootSteps = `{"type":"USER_INPUT","step_index":0,"created_at":"2026-08-05T01:30:00Z","content":"Survey the navigation relay."}
{"type":"PLANNER_RESPONSE","step_index":1,"created_at":"2026-08-05T01:30:01Z","model":"gemini-4-hydrogen-high","input_tokens":8,"tool_calls":[{"name":"read_sensor","args":{}},{"name":"invoke_subagent","args":{}}]}
{"type":"GENERIC","step_index":2,"created_at":"2026-08-05T01:30:02Z","content":"Sensor ready"}
{"type":"GENERIC","step_index":3,"created_at":"2026-08-05T01:30:03Z","content":"Survey complete"}
`

const childSteps = `{"type":"SYSTEM_MESSAGE","step_index":0,"created_at":"2026-08-05T01:30:04Z","content":"Check the relay wiring."}
{"type":"PLANNER_RESPONSE","step_index":4,"created_at":"2026-08-05T01:30:05Z","model":"gemini-4-hydrogen-tiered-high","input_tokens":4,"output_tokens":2,"tool_calls":[{"name":"invoke_subagent","args":{}}]}
{"type":"GENERIC","step_index":5,"created_at":"2026-08-05T01:30:06Z","content":"Gauge checked"}
`

const grandchildSteps = `{"type":"SYSTEM_MESSAGE","step_index":0,"created_at":"2026-08-05T01:30:07Z","content":"Read the pressure gauge."}
{"type":"PLANNER_RESPONSE","step_index":1,"created_at":"2026-08-05T01:30:08Z","model":"gemini-4-hydrogen-high","input_tokens":2,"content":"Gauge steady."}
`

func writeTreeFixture(t *testing.T, brain string) (root, child, grandchild string) {
	t.Helper()
	root = writeFixture(t, brain, filepath.Join("survey", transcriptName), rootSteps)
	child = writeFixture(t, brain, filepath.Join("wiring", transcriptName), childSteps)
	grandchild = writeFixture(t, brain, filepath.Join("gauge", transcriptName), grandchildSteps)
	writeSidecar(t, brain, "survey", "wiring", "Wiring inspector", 3, "file:///workspace/relay%20bay", "file:///workspace/other")
	writeSidecar(t, brain, "wiring", "gauge", "", 5, "file:///workspace/gauges")
	return root, child, grandchild
}

func writeSidecar(t *testing.T, brain, parent, child, role string, resultStep int, workspaces ...string) string {
	t.Helper()
	line, err := json.Marshal(map[string]any{
		"conversationId": child, "subagentDescriptor": map[string]string{"typeName": "research", "role": role},
		"state": "SUBAGENT_STATE_KILLED", "spawnStepIndex": resultStep, "workspaceUris": workspaces,
	})
	if err != nil {
		t.Fatal(err)
	}
	return writeFixture(t, brain, filepath.Join(parent, ".system_generated", "subagents", child+".json"), string(line))
}

func TestAgySubagentTree(t *testing.T) {
	home := fixtureHome(t)
	brain := filepath.Join(home, "brain")
	rootPath, childPath, grandchildPath := writeTreeFixture(t, brain)
	orphanPath := writeFixture(t, brain, filepath.Join("orphan", transcriptName), `{"type":"USER_INPUT","content":"Check the spare relay."}`)
	writeSidecar(t, brain, "missing-parent", "orphan", "Ignored role", 2, "file:///workspace/other")
	writeSidecar(t, brain, "survey", "missing-child", "Missing child", 3)
	writeFixture(t, home, annotationName("wiring"), `title:"Standalone title"`)

	adapter := NewSource(cost.NewCalculator(cost.Table{
		"gemini/gemini-4-hydrogen": {Input: 0.25, Output: 1},
	}), []string{brain})
	paths, err := adapter.Discover(t.Context())
	if err != nil || len(paths) != 2 || paths[0].Path != orphanPath || paths[1].Path != rootPath {
		t.Fatalf("discover = %v, %v, want survey and orphan", paths, err)
	}
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{Workers: 4, CacheDir: t.TempDir()})
	roots, err := registry.Discover(t.Context())
	if err != nil || len(roots) != 2 {
		t.Fatalf("registry discover = %v, %v", roots, err)
	}
	orphan, root := roots[0], roots[1]
	if root.Path != rootPath || orphan.Path != orphanPath || orphan.Title != "Check the spare relay." ||
		orphan.ParentID != "" || orphan.CWD != "" || len(root.Subagents) != 1 || root.TotalCost().USD != 5.5 || !root.TotalCost().Estimated {
		t.Fatalf("root = %+v, orphan = %+v", root, orphan)
	}
	child := root.Subagents[0]
	if child.Path != childPath || child.ParentID != "survey" || child.SpawnCallID != "1:1" ||
		child.Title != "Wiring inspector" || child.CWD != filepath.FromSlash("/workspace/relay bay") ||
		child.Project != "relay bay" || !child.Cost.Estimated || len(child.Subagents) != 1 {
		t.Fatalf("child = %+v", child)
	}
	grandchild := child.Subagents[0]
	if grandchild.Path != grandchildPath || grandchild.ParentID != "wiring" || grandchild.SpawnCallID != "4:0" ||
		grandchild.Title != "Read the pressure gauge." || grandchild.CWD != filepath.FromSlash("/workspace/gauges") ||
		grandchild.Cost.Estimated {
		t.Fatalf("grandchild = %+v", grandchild)
	}

	if err := registry.LoadNodeDetail(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	checkSpawn := func(parent, nested *model.Session) {
		t.Helper()
		index := slices.IndexFunc(parent.Events, func(event model.Event) bool { return event.Kind == model.EventSubagent })
		if index < 0 {
			t.Fatalf("no spawn event in %s", parent.ID)
		}
		spawn := parent.Events[index]
		if spawn.Subagent != nested || spawn.AgentID != nested.ID || spawn.ToolName != "invoke_subagent" ||
			spawn.CallID != nested.SpawnCallID || spawn.RecordRef.Path != parent.Path || spawn.RecordRef.Length == 0 {
			t.Fatalf("spawn event = %+v", spawn)
		}
		if !slices.ContainsFunc(parent.Events, func(event model.Event) bool {
			return event.Kind == model.EventToolResult && event.CallID == spawn.CallID && event.RecordRef.Path == parent.Path
		}) {
			t.Fatalf("no result for %s", spawn.CallID)
		}
	}
	checkSpawn(root, child)
	if len(child.Events) != 0 || len(grandchild.Events) != 0 {
		t.Fatal("node detail opened descendant timelines")
	}
	for _, session := range []*model.Session{child, grandchild} {
		if err := registry.LoadNodeDetail(t.Context(), session); err != nil {
			t.Fatal(err)
		}
	}
	checkSpawn(child, grandchild)
	if len(grandchild.Events) == 0 || grandchild.Events[0].RecordRef.Path != grandchildPath {
		t.Fatalf("grandchild events = %+v", grandchild.Events)
	}
}

func TestAgyConflictingClaims(t *testing.T) {
	brain := filepath.Join(fixtureHome(t), "brain")
	for _, id := range []string{"alpha", "bravo", "charlie", "shared"} {
		writeFixture(t, brain, filepath.Join(id, transcriptName), `{"type":"USER_INPUT","content":"Audit navigation."}`)
	}
	writeSidecar(t, brain, "alpha", "bravo", "Bravo", 0)
	writeSidecar(t, brain, "bravo", "alpha", "Loop", 0)
	writeSidecar(t, brain, "charlie", "shared", "Later claim", 0)
	writeSidecar(t, brain, "alpha", "shared", "First claim", 0)
	writeSidecar(t, brain, "charlie", "charlie", "Self claim", 0)
	writeFixture(t, brain, filepath.Join("charlie", ".system_generated", "subagents", "alpha.json"),
		`{"conversationId":"../alpha","spawnStepIndex":0}`)

	adapter := NewSource(cost.NewCalculator(nil), []string{brain})
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{Workers: 4})
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		roots, err := registry.Discover(ctx)
		cancel()
		if err != nil || len(roots) != 2 ||
			roots[0].ID != "alpha" || roots[1].ID != "charlie" || len(roots[0].Subagents) != 2 || len(roots[1].Subagents) != 0 {
			t.Fatalf("discover = %+v, %v, want alpha and charlie roots", roots, err)
		}
		bravo, shared := roots[0].Subagents[0], roots[0].Subagents[1]
		if bravo.ID != "bravo" || shared.ID != "shared" || shared.Title != "First claim" ||
			len(bravo.Subagents) != 0 || len(shared.Subagents) != 0 || shared.SpawnCallID != "" {
			t.Fatalf("alpha children = %+v and %+v", bravo, shared)
		}
	}
}

func TestAgyTreeFingerprint(t *testing.T) {
	brain := filepath.Join(fixtureHome(t), "brain")
	root, child, grandchild := writeTreeFixture(t, brain)
	adapter := NewSource(cost.NewCalculator(nil), []string{brain})
	fingerprint := func() string {
		t.Helper()
		got, err := adapter.FingerprintContext(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := fingerprint()
	for _, update := range []func(){
		func() { writeFixture(t, brain, filepath.Join("wiring", transcriptName), childSteps+"\n") },
		func() { writeFixture(t, brain, filepath.Join("gauge", transcriptName), grandchildSteps+"\n") },
		func() { writeSidecar(t, brain, "wiring", "gauge", "Gauge verifier", 5) },
		func() {
			sidecar := filepath.Join(brain, "wiring", ".system_generated", "subagents", "gauge.json")
			info, err := os.Stat(sidecar)
			if err != nil {
				t.Fatal(err)
			}
			writeSidecar(t, brain, "wiring", "gauge", "Gauge observer", 5)
			if err := os.Chtimes(sidecar, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		},
		func() {
			if err := os.Remove(grandchild); err != nil {
				t.Fatal(err)
			}
		},
	} {
		update()
		after := fingerprint()
		if before == after {
			t.Fatal("fingerprint did not change after editing the tree")
		}
		before = after
	}
	for _, path := range []string{root, child, grandchild, filepath.Join(brain, "gauge", ".system_generated", "logs", "transcript.jsonl")} {
		got, err := adapter.AffectedPathContext(t.Context(), path)
		if err != nil || got != root {
			t.Fatalf("affected path for %s = %s, %v, want %s", path, got, err, root)
		}
	}
}

func TestAgyChildFingerprintTracksOwnClaim(t *testing.T) {
	brain := filepath.Join(fixtureHome(t), "brain")
	writeFixture(t, brain, filepath.Join("survey", transcriptName), rootSteps)
	child := writeFixture(t, brain, filepath.Join("wiring", transcriptName), childSteps)
	adapter := NewSource(cost.NewCalculator(nil), []string{brain})
	fingerprint := func() string {
		t.Helper()
		got, err := adapter.FingerprintContext(t.Context(), child)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	standalone := fingerprint()
	sidecar := writeSidecar(t, brain, "survey", "wiring", "First role", 3)
	attached := fingerprint()
	if attached == standalone {
		t.Fatal("attaching the child left its fingerprint unchanged")
	}
	writeSidecar(t, brain, "survey", "wiring", "Other role", 3)
	if changed := fingerprint(); changed == attached || changed == standalone {
		t.Fatal("editing the parent sidecar left the attached child's fingerprint unchanged")
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if got := fingerprint(); got != standalone {
		t.Fatalf("detaching the child returned %q, want original fingerprint %q", got, standalone)
	}
}

func TestAgyTreeFollow(t *testing.T) {
	brain := filepath.Join(fixtureHome(t), "brain")
	rootPath, _, _ := writeTreeFixture(t, brain)
	copyName := filepath.Join("gauge", ".system_generated", "logs", "transcript.jsonl")
	writeFixture(t, brain, copyName, "{}")
	newRootName := filepath.Join("second-survey", transcriptName)
	newRootPath := writeFixture(t, brain, newRootName, rootSteps)

	adapter := NewSource(cost.NewCalculator(nil), []string{brain})
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{CacheDir: t.TempDir()})
	initial := make(chan struct{})
	follower, err := registry.Follow(t.Context(), source.WatchOptions{
		Interval: 10 * time.Millisecond, InitialDiscoveryDone: initial,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = follower.Close() })
	sessions, err := registry.Discover(t.Context())
	if err != nil || len(sessions) != 2 {
		t.Fatalf("initial sessions = %v, %v", sessions, err)
	}
	close(initial)

	var last source.SessionUpdate
	waitFor := func(description string, matches func(source.SessionUpdate) bool) {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case update, ok := <-follower.Updates():
				if !ok {
					t.Fatalf("follower closed before %s", description)
				}
				last = update
				if matches(update) {
					return
				}
			case <-timer.C:
				t.Fatalf("no update for %s, last removed %v", description, last.RemovedPaths)
			}
		}
	}
	find := func(update source.SessionUpdate, path string) *model.Session {
		for _, session := range update.Sessions {
			if session.Path == path {
				return session
			}
		}
		return nil
	}

	writeFixture(t, brain, filepath.Join("gauge", transcriptName), grandchildSteps+
		`{"type":"PLANNER_RESPONSE","step_index":2,"model":"gemini-4-hydrogen-high","input_tokens":3}`)
	waitFor("grandchild transcript write", func(update source.SessionUpdate) bool {
		root := find(update, rootPath)
		return root != nil && root.TotalUsage().InputTokens == 17
	})
	writeSidecar(t, brain, "wiring", "gauge", "Gauge verifier", 5)
	writeFixture(t, brain, copyName, `{"changed":true}`)
	waitFor("sidecar update after transcript copy write", func(update source.SessionUpdate) bool {
		root := find(update, rootPath)
		return root != nil && root.Subagents[0].Subagents[0].Title == "Gauge verifier"
	})

	childPath := writeFixture(t, brain, filepath.Join("spare", transcriptName), `{"type":"USER_INPUT","content":"Check the spare relay."}`)
	waitFor("new orphan listed before the sidecar exists", func(update source.SessionUpdate) bool {
		child := find(update, childPath)
		return child != nil && child.ParentID == ""
	})

	attached := writeSidecar(t, brain, "second-survey", "spare", "New inspector", 3)
	writeFixture(t, brain, newRootName, rootSteps+"\n")
	waitFor("orphan attached to another parent", func(update source.SessionUpdate) bool {
		root := find(update, newRootPath)
		return slices.Contains(update.RemovedPaths, childPath) && root != nil && len(root.Subagents) == 1 &&
			root.Subagents[0].Path == childPath && root.Subagents[0].Title == "New inspector" && find(update, childPath) == nil
	})

	if err := os.Remove(attached); err != nil {
		t.Fatal(err)
	}
	manual, err := registry.Discover(t.Context())
	if err != nil || !slices.ContainsFunc(manual, func(session *model.Session) bool { return session.Path == childPath }) {
		t.Fatalf("manual discovery did not expose the orphan: %v, %v", manual, err)
	}
	writeSidecar(t, brain, "second-survey", "spare", "New inspector", 3)
	writeFixture(t, brain, newRootName, rootSteps+"\n\n")
	waitFor("same ownership restored after manual refresh", func(update source.SessionUpdate) bool {
		root := find(update, newRootPath)
		return slices.Contains(update.RemovedPaths, childPath) && root != nil && len(root.Subagents) == 1
	})

}
