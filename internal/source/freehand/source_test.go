package freehand

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

func fixtureSource(roots ...string) Source {
	return NewSource(cost.NewCalculator(cost.Table{"gpt-6.1-sol": {
		Input: 0.25, Output: 1, CacheRead: new(0.125), CacheWrite: new(0.5),
	}}), roots)
}

func TestFreeHandJournal(t *testing.T) {
	adapter := fixtureSource("testdata")
	paths, err := adapter.Discover(t.Context())
	wantPath := filepath.Join("testdata", "relay", "log", "journal.jsonl")
	if err != nil || (len(paths) != 1 || paths[0].Path != wantPath) {
		t.Fatalf("discover = %v, %v, want %s", paths, err, wantPath)
	}
	session, err := adapter.ParseContext(t.Context(), wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != "relay" || session.Agent != model.AgentFreeHand || session.Title != "Test the lunar relay" ||
		session.CWD != "/home/user/project-forge/worktree" || session.Project != "project-forge" || !session.HasError {
		t.Fatalf("metadata = %#v", session)
	}
	wantStart := time.Date(2026, 1, 1, 18, 4, 5, 0, time.UTC)
	if !session.StartedAt.Equal(wantStart) || session.StartedAt.Location() != time.UTC ||
		!session.UpdatedAt.Equal(time.Unix(1767290720, 0)) || session.UpdatedAt.Location() != time.UTC {
		t.Fatalf("session times = %v to %v", session.StartedAt, session.UpdatedAt)
	}
	if session.Messages != 2 || session.ToolCalls != 2 || len(session.Requests) != 2 ||
		len(session.Models) != 1 || session.Models[0] != "gpt-6.1-sol" || len(session.Events) != 0 {
		t.Fatalf("summary counts or models = %#v", session)
	}
	total := session.TotalUsage()
	if total.PromptTokens() != 180 || total.CacheReadTokens != 80 || total.CacheCreation5mTokens != 10 ||
		total.OutputTokens != 27 || total.TotalTokens() != 207 || session.Cost.USD != 64.5 ||
		session.Cost.Estimated || len(session.Cost.MissingPricingModels) != 0 {
		t.Fatalf("usage = %+v, cost = %+v", total, session.Cost)
	}

	if err := adapter.LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	wantEvents := []struct {
		kind model.EventKind
		text string
	}{
		{model.EventUser, "Check the lunar relay."},
		{model.EventUser, "The harness added this note."},
		{model.EventUsage, "Model call"},
		{model.EventThinking, "Read the status of the relay."},
		{model.EventToolCall, ""},
		{model.EventToolResult, "Exit 0"},
		{model.EventToolCall, ""},
		{model.EventToolResult, "Tool error"},
		{model.EventAssistantText, "The relay is active."},
		{model.EventSystem, "Context edit by user\nItems: 12 → 8\nContext tokens: 810 → 640 (estimated)"},
		{model.EventSystem, "Context edit by model\nItems: 8 → 6\nContext tokens: 640 → 530 (estimated)"},
		{model.EventUsage, "Compaction call"},
		{model.EventCompact, "Context tokens: 530 → 210 (estimated)"},
		{model.EventSystem, "Rewind · kept 0 user turns"},
		{model.EventSystem, "Transcript reverted\nThe provider rejected the edited context."},
		{model.EventSystem, "Interrupted"},
		{model.EventSystem, "Model refusal\n{\"category\":\"fictional\"}"},
		{model.EventSystem, "Compaction failed\nNo shorter summary was available."},
		{model.EventSystem, "API switch\nresponses → messages (other-model)"},
	}
	if len(session.Events) != len(wantEvents) {
		t.Fatalf("events = %#v, want %d", session.Events, len(wantEvents))
	}
	if session.Events[0].Harness || !session.Events[1].Harness ||
		!session.Events[0].Timestamp.Equal(time.Unix(1767290700, 123*time.Millisecond.Nanoseconds())) {
		t.Fatal("user classification or timestamp is incorrect")
	}
	for i, want := range map[int][2]int64{8: {}, 9: {810, 640}, 10: {640, 530}, 12: {530, 210}} {
		if got := session.Events[i]; got.ContextBefore != want[0] || got.ContextAfter != want[1] {
			t.Errorf("context around event %d = %d → %d, want %d → %d", i, got.ContextBefore, got.ContextAfter, want[0], want[1])
		}
	}

	calls := 0
	for i, event := range session.Events {
		if want := wantEvents[i]; event.Kind != want.kind || event.Text != want.text {
			t.Errorf("event %d = %s %q, want %s %q", i, event.Kind, event.Text, want.kind, want.text)
		}
		raw, err := source.ReadRecord(t.Context(), event.RecordRef)
		if err != nil {
			t.Fatalf("raw event %d: %v", i, err)
		}
		if event.Usage != nil {
			request := session.Requests[calls]
			digest := sha256.Sum256(raw)
			if request.MessageID != hex.EncodeToString(digest[:]) || request.Offset != event.RecordRef.Offset || request.Unix != event.Timestamp.Unix() ||
				request.Usage != *event.Usage || !event.Priced || event.Cost.Total() != request.USD {
				t.Fatalf("usage event %d = %+v, ledger = %+v", i, event, request)
			}
			calls++
		}
	}
	if calls != len(session.Requests) {
		t.Fatalf("found %d usage events for %d requests", calls, len(session.Requests))
	}

	call, result := session.Events[4], session.Events[5]
	if call.CallID == "" || result.CallID != call.CallID || call.ToolInput != "cat relay-status.txt" ||
		call.Detail.Output != "Relay active\nA second line of telemetry\n" || call.Duration != 700*time.Millisecond {
		t.Fatalf("call = %+v (%+v), result = %+v", call, call.Detail, result)
	}
	call, result = session.Events[6], session.Events[7]
	if call.CallID == "" || result.CallID != call.CallID || call.Detail.Output != "The relay diagnostics were unavailable." {
		t.Fatalf("error call = %+v (%+v), result = %+v", call, call.Detail, result)
	}
}

func TestFreeHandPairsOnlyPendingCallOfSameTool(t *testing.T) {
	root := t.TempDir()
	writeJournal(t, root, "pairing", `
{"kind":"tool_call","tool":"bash","args":"one"}
{"kind":"tool_call","tool":"bash","args":"two"}
{"kind":"reasoning","text":"still pending"}
{"kind":"tool_result","tool":"other"}
{"kind":"tool_result","tool":"bash"}
{"kind":"tool_call","tool":"bash","args":"three"}
{"kind":"interrupt"}
{"kind":"tool_error","tool":"bash","error":"stale"}
{"kind":"tool_call","tool":"bash","args":"four"}
{"kind":"assistant","text":"done"}
{"kind":"tool_result","tool":"bash"}
{"kind":"tool_call","tool":"bash","args":"five"}
{"kind":"user","text":"next"}
{"kind":"tool_result","tool":"bash"}
{"kind":"tool_call","tool":"bash","args":"six"}
{"kind":"rewind","users":0}
{"kind":"tool_result","tool":"bash"}
`)
	adapter := fixtureSource(root)
	path := filepath.Join(adapter.Roots()[0], "pairing", journalName)
	session, err := adapter.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{})
	if err := registry.LoadNodeDetail(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	var linked []string
	for _, event := range session.Events {
		if event.Kind == model.EventToolCall && event.ResultSummary != "" {
			linked = append(linked, event.ToolInput)
		}
		if event.Kind == model.EventToolResult && (event.CallID == "" || event.CallID != session.Events[1].CallID) {
			t.Fatalf("unexpected result %+v", event)
		}
	}
	if !reflect.DeepEqual(linked, []string{"two"}) {
		t.Fatalf("linked calls = %v, want [two]", linked)
	}
}

func TestFreeHandCopiedSessionUsesDirectoryID(t *testing.T) {
	original, archive := t.TempDir(), t.TempDir()
	const journal = `{"kind":"user","text":"Check the relay","ts":1}`
	writeJournal(t, original, "relay", journal)
	writeJournal(t, archive, "saved-relay", journal)
	const metadata = `{"id":"relay","title":"Relay inspection"}`
	putFile(t, filepath.Join(original, "relay", "session.json"), metadata)
	putFile(t, filepath.Join(archive, "saved-relay", "session.json"), metadata)

	registry := source.NewRegistry([]source.Source{fixtureSource(original, archive)}, source.Options{})
	sessions, err := registry.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool)
	for _, session := range sessions {
		ids[session.ID] = true
	}
	if len(sessions) != 2 || !ids["relay"] || !ids["saved-relay"] {
		t.Fatalf("discovered IDs = %v, want relay and saved-relay", ids)
	}
}

func TestFreeHandToolOutputStaysInsideSession(t *testing.T) {
	root := t.TempDir()
	sessionDir := filepath.Join(root, "guard")
	inside := filepath.Join(sessionDir, "log", "outputs", "inside.txt")
	outside := filepath.Join(root, "outside.txt")
	putFile(t, inside, "inside")
	putFile(t, outside, "outside")
	insideLink := filepath.Join(sessionDir, "log", "outputs", "inside-link.txt")
	outsideLink := filepath.Join(sessionDir, "log", "outputs", "outside-link.txt")
	for name, target := range map[string]string{insideLink: "inside.txt", outsideLink: outside} {
		if err := os.Symlink(target, name); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	for _, test := range []struct{ name, path, want string }{
		{"absolute inside", inside, "inside"},
		{"copied session", "/workspace/sessions/guard/log/outputs/inside.txt", "inside"},
		{"copied fork line", "/workspace/sessions/parent/log/outputs/inside.txt", ""},
		{"no session directory", "../inside.txt", ""},
		{"not an output path", "/workspace/sessions/guard/log/inside.txt", ""},
		{"absolute internal symlink", insideLink, "inside"},
		{"absolute outside", outside, ""},
		{"relative traversal", "../outside.txt", ""},
		{"symlink outside", outsideLink, ""},
		{"relative symlink outside", "log/outputs/outside-link.txt", ""},
		{"directory", filepath.Dir(inside), ""},
		{"empty", "", ""},
		{"missing", "log/outputs/missing.txt", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			output, err := json.Marshal(test.path)
			if err != nil {
				t.Fatal(err)
			}
			path := writeJournal(t, root, "guard", fmt.Sprintf(`{"kind":"tool_call","tool":"bash"}
{"kind":"tool_result","tool":"bash","output":%s}
`, output))
			session := &model.Session{Path: path}
			if err := fixtureSource().LoadNodeEvents(t.Context(), session); err != nil {
				t.Fatal(err)
			}
			if len(session.Events) != 2 || session.Events[0].Detail == nil || session.Events[0].Detail.Output != test.want {
				t.Fatalf("events = %+v, want a linked call with output %q", session.Events, test.want)
			}
		})
	}
}

func TestFreeHandRecoveredAPIErrors(t *testing.T) {
	for _, kind := range []string{"image_strip", "reasoning_strip"} {
		t.Run(kind, func(t *testing.T) {
			path := writeJournal(t, t.TempDir(), "recovered", fmt.Sprintf(`{"kind":%q,"error":"The API rejected prior input"}
{"kind":"turn_end","status":"replied"}
`, kind))
			session, err := fixtureSource().ParseContext(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			if !session.HasError {
				t.Fatalf("%s did not mark the recovered API error", kind)
			}
		})
	}
}

func TestFreeHandToolOutputCapsReads(t *testing.T) {
	root := t.TempDir()
	path := writeJournal(t, root, "limit", `{"kind":"tool_call","tool":"bash"}
{"kind":"tool_result","tool":"bash","output":"/workspace/sessions/limit/log/outputs/build.txt"}
`)
	putFile(t, filepath.Join(root, "limit", "log", "outputs", "build.txt"),
		strings.Repeat("a", jsonl.MaxLineBytes)+"tail")
	session := &model.Session{Path: path}
	if err := fixtureSource().LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 2 || session.Events[0].Detail == nil {
		t.Fatalf("expected a call with details and a result, got %d events", len(session.Events))
	}
	output := session.Events[0].Detail.Output
	if len(output) != jsonl.MaxLineBytes || !strings.HasSuffix(output, "a") {
		t.Fatalf("output length = %d, want the first %d bytes", len(output), jsonl.MaxLineBytes)
	}
}

func TestFreeHandOutOfOrderTimestamps(t *testing.T) {
	path := writeJournal(t, t.TempDir(), "relay", `{"kind":"user","text":"Check the relay","ts":100}
{"kind":"assistant","text":"The relay is active.","ts":300}
{"kind":"turn_end","status":"replied","ts":1}
`)
	session, err := fixtureSource().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if !session.StartedAt.Equal(time.Unix(100, 0)) || !session.UpdatedAt.Equal(time.Unix(300, 0)) {
		t.Fatalf("session times = %v to %v, want first ts 100 and latest ts 300", session.StartedAt, session.UpdatedAt)
	}
}

func TestFreeHandMetadataFingerprintAndFallbacks(t *testing.T) {
	root := t.TempDir()
	journal := writeJournal(t, root, "metadata", `{"kind":"user","context_only":true,"text":"Harness prompt","ts":1}
{"kind":"user","text":"<context>Notes</context>\nFirst actual prompt","ts":2}
{"kind":"user","text":"Later prompt","ts":3}
`)
	writeJournal(t, filepath.Join(root, "not-a-session", "nested"), "deeper", `{"kind":"assistant","text":"exclude"}`)
	putFile(t, filepath.Join(root, "metadata", "log", "trace.jsonl"), "{}")
	adapter := fixtureSource(root, t.TempDir())
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{CacheDir: t.TempDir()})
	check := func(id, title, project string, start time.Time) {
		t.Helper()
		sessions, err := registry.Discover(t.Context())
		if err != nil || len(sessions) != 1 {
			t.Fatalf("discover = %+v, %v", sessions, err)
		}
		if got := sessions[0]; got.ID != id || got.Title != title || got.Project != project || !got.StartedAt.Equal(start) ||
			!got.UpdatedAt.Equal(time.Unix(3, 0)) {
			t.Fatalf("session = %+v, want id %q, title %q, project %q, start %v", got, id, title, project, start)
		}
	}
	check("metadata", "First actual prompt", "", time.Unix(1, 0))
	fingerprint := func() string {
		t.Helper()
		result, err := adapter.FingerprintContext(t.Context(), journal)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	missing := fingerprint()
	meta := filepath.Join(root, "metadata", "session.json")
	putFile(t, meta, `{"id":"metadata-id","cwd":"/home/user/project-forge/worktree","created":"1970-01-01T09:00:01+0900"}`)
	noTitle := fingerprint()
	if noTitle == missing {
		t.Fatal("adding session.json did not change the fingerprint")
	}
	check("metadata", "First actual prompt", "worktree", time.Unix(1, 0))
	putFile(t, filepath.Join(root, "metadata", "task.md"), "Survey the relay")
	check("metadata", "Survey the relay", "worktree", time.Unix(1, 0))
	putFile(t, meta, `{"id":"metadata-id","title":"Named relay","cwd":"/home/user/project-forge/worktree","project":null,"created":"1970-01-01T09:00:02+0900"}`)
	if fingerprint() == noTitle {
		t.Fatal("editing session.json did not change the fingerprint")
	}
	check("metadata", "Named relay", "worktree", time.Unix(2, 0))
}

func TestUnusedFreeHandForkUsesCreationTime(t *testing.T) {
	root := t.TempDir()
	path := writeJournal(t, root, "fork", `{"kind":"user","text":"Check the relay.","ts":100}
{"kind":"assistant","text":"The relay is active.","ts":110}
`)
	putFile(t, filepath.Join(root, "fork", "session.json"), `{"created":"1970-01-01T00:02:00Z"}`)

	session, err := fixtureSource().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Unix(120, 0).UTC()
	if !session.StartedAt.Equal(created) || !session.UpdatedAt.Equal(created) {
		t.Fatalf("unused fork timestamps = %v to %v, want both %v", session.StartedAt, session.UpdatedAt, created)
	}
}

func TestFreeHandForkSharesOnlyCopiedRequests(t *testing.T) {
	root := t.TempDir()
	const shared = `{"kind":"model_call","ts":1,"request":1,"model":"gpt-6.1-sol","input_tokens":8}` + "\n"
	writeJournal(t, root, "origin", shared)
	writeJournal(t, root, "fork", shared+`{"kind":"rewind","ts":2,"users":0}
{"kind":"model_call","ts":3,"request":2,"model":"gpt-6.1-sol","input_tokens":12}
`)
	putFile(t, filepath.Join(root, "origin", "session.json"), `{"created":"1970-01-01T00:00:01Z"}`)
	putFile(t, filepath.Join(root, "fork", "session.json"), `{"created":"1970-01-01T00:00:02Z"}`)
	registry := source.NewRegistry([]source.Source{fixtureSource(root)}, source.Options{})
	sessions, err := registry.Discover(context.Background())
	if err != nil || len(sessions) != 2 {
		t.Fatalf("discover = %v, %v", sessions, err)
	}
	var fork, origin *model.Session
	for _, session := range sessions {
		switch session.ID {
		case "fork":
			fork = session
		case "origin":
			origin = session
		}
	}
	if fork == nil || origin == nil || fork.DuplicatedCount != 1 || fork.DuplicatedUsage.InputTokens != 8 ||
		fork.DuplicatedUSD != 2 || fork.OwnedCost().USD != 3 || origin.OwnedCost().USD != 2 ||
		len(fork.DuplicatedOwners) != 1 || fork.DuplicatedOwners[0].SessionID != origin.ID {
		t.Fatalf("fork = %+v, origin = %+v", fork, origin)
	}
	repriced := NewSource(cost.NewCalculator(cost.Table{"gpt-6.1-sol": {Input: 0.5}}), []string{root})
	repriced.Reprice(fork)
	source.AttributeOwnership(sessions)
	if math.Abs(fork.OwnedCost().USD-6) > 1e-12 || fork.DuplicatedCount != 1 {
		t.Fatalf("repriced fork = %+v", fork)
	}
}

func writeJournal(t *testing.T, root, id, journal string) string {
	t.Helper()
	path := filepath.Join(root, id, "log", "journal.jsonl")
	putFile(t, path, strings.TrimLeft(journal, "\n"))
	return path
}

func putFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A headless run logs its first prompt only in task.md. A later `freehand -c` logs its own prompt in
// the journal, which must not become the title.
func TestFreeHandTitlesHeadlessSessionFromTask(t *testing.T) {
	root := t.TempDir()
	path := writeJournal(t, root, "headless", `
{"kind":"model_call","model":"gpt-6.1-sol","input_tokens":1}
{"kind":"finish","status":"done"}
{"kind":"user","text":"Now check the antenna."}
`)
	putFile(t, filepath.Join(root, "headless", "task.md"),
		"<context>\n<environment>\ncwd: /workspace/relay\n</environment>\n</context>\n\nChart the lunar relay.\nReport the route.\n")
	for _, test := range []struct{ metadata, want string }{
		{`{}`, "Chart the lunar relay."},
		{`{"title":"Relay survey"}`, "Relay survey"},
	} {
		putFile(t, filepath.Join(root, "headless", "session.json"), test.metadata)
		session, err := fixtureSource(root).ParseContext(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if session.Title != test.want {
			t.Errorf("title with metadata %s = %q, want %q", test.metadata, session.Title, test.want)
		}
	}
}

func TestInvalidModelCallCounters(t *testing.T) {
	root := t.TempDir()
	path := writeJournal(t, root, "relay", `{"kind":"model_call","model":"gpt-6.1-sol","output_tokens":-3}
{"kind":"model_call","input_tokens":1,"cache_write_tokens":2}
{"kind":"model_call","input_tokens":3,"cache_write_tokens":2,"cached_tokens":2}
{"kind":"model_call","input_tokens":-9223372036854775808,"cache_write_tokens":1}
{"kind":"model_call","cached_tokens":-1}
{"kind":"model_call","cache_write_tokens":-1}
{"kind":"model_call","model":"gpt-6.1-sol","output_tokens":1}`)
	adapter := fixtureSource(root)
	session, err := adapter.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Requests) != 1 || session.Cost.USD != 1 || len(session.Events) != 1 || session.Events[0].Cost.Total() != 1 {
		t.Fatalf("requests=%d cost=%v events=%d", len(session.Requests), session.Cost.USD, len(session.Events))
	}
}

func TestJournalSymlinkCannotBackRawRecords(t *testing.T) {
	root := t.TempDir()
	path := writeJournal(t, root, "relay", `{"kind":"assistant","text":"ready"}`)
	adapter := fixtureSource(root)
	session, err := adapter.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(path)+".old", path); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.FingerprintContext(t.Context(), path); err == nil {
		t.Error("fingerprinted symlink")
	}
	if err := adapter.LoadNodeEvents(t.Context(), session); err == nil {
		t.Error("loaded symlink")
	}
}

func TestCleanTimelineFields(t *testing.T) {
	root := t.TempDir()
	token := "gAAAA" + strings.Repeat("x", 59)
	const tag = "<system-reminder>noise</system-reminder>"
	putFile(t, filepath.Join(root, "relay", "log", "outputs", "out"), "$ echo "+token+"\n"+tag+token)
	path := writeJournal(t, root, "relay", `{"kind":"user","text":"<context>note</context>`+tag+`go"}
{"kind":"assistant","text":"`+tag+token+`"}
{"kind":"tool_call","tool":"bash","args":"{\"command\":\"echo `+token+`\"}"}
{"kind":"tool_result","tool":"bash","output":"/sessions/relay/log/outputs/out"}`)
	s := &model.Session{Path: path}
	if err := fixtureSource().LoadNodeEvents(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	const hidden = "<encrypted 64 chars>"
	call := s.Events[2]
	if s.Events[0].Text != "go" || s.Events[1].Text != hidden || call.ToolInput != "echo "+hidden || call.Detail.Input != call.ToolInput || call.Detail.Output != tag+hidden {
		t.Error("wrong message or tool field cleaning")
	}
	raw, err := source.ReadRecord(t.Context(), s.Events[1].RecordRef)
	if err != nil || !strings.Contains(string(raw), tag+token) {
		t.Error("raw assistant record unavailable or changed")
	}
}
