package agy

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

const fixtureSteps = `{"step_index":0,"type":"SYSTEM_MESSAGE","created_at":"2026-08-05T01:24:00Z","content":"Harness instructions"}
{"step_index":1,"type":"USER_INPUT","created_at":"2026-08-05T01:24:01Z","content":"<USER_REQUEST>\nRepair the relay.\n</USER_REQUEST>\n<ADDITIONAL_METADATA>harness</ADDITIONAL_METADATA>"}
{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-08-05T01:24:02Z","model":"gemini-4-hydrogen-high","input_tokens":8,"cache_read_tokens":20,"output_tokens":4,"thinking":"Check relay voltage","content":"Inspecting the relay.","tool_calls":[{"name":"run_command","args":{"command":"read-meter"}},{"name":"run_command","args":{"command":"read-dial"}}]}
{"type":
{"step_index":3,"type":"GENERIC","created_at":"2026-08-05T01:24:03Z","status":"DONE","content":"12 V"}
{"step_index":4,"type":"GENERIC","created_at":"2026-08-05T01:24:04Z","status":"ERROR","content":"No dial reading","error":"Meter unavailable"}
{"step_index":5,"type":"PLANNER_RESPONSE","created_at":"2026-08-05T01:24:05Z","model":"gemini-4-hydrogen-tiered-high","input_tokens":4,"cache_read_tokens":8,"output_tokens":2}
{"step_index":6,"type":"PLANNER_RESPONSE","created_at":"2026-08-05T01:24:06Z","model":"gemini-9-unknown","input_tokens":1,"content":"Relay is stable."}
{"step_index":7,"type":"ERROR_MESSAGE","created_at":"2026-08-05T01:24:07Z","error":"Provider unavailable"}
{"step_index":8,"type":"UNSUPPORTED","created_at":"2026-08-05T01:24:08Z","content":"Skipped kind"}
{"step_index":9,"type":"UNSUPPORTED","created_at":"2026-08-05T01:23:58Z"}
{"step_index":10`

func TestConversation(t *testing.T) {
	home := fixtureHome(t)
	brain := filepath.Join(home, "brain")
	path := writeFixture(t, brain, filepath.Join("relay", transcriptName), fixtureSteps)
	writeFixture(t, brain, filepath.Join("relay", ".system_generated", "logs", "transcript.jsonl"), fixtureSteps)
	writeFixture(t, brain, filepath.Join("relay", "chunks", "segment.jsonl"), fixtureSteps)
	writeFixture(t, brain, filepath.Join("incomplete", ".system_generated", "logs", "transcript.jsonl"), fixtureSteps)
	adapter := NewSource(cost.NewCalculator(cost.Table{
		"gemini/gemini-4-hydrogen": {Input: 0.25, Output: 1, CacheRead: new(0.125)},
	}), []string{brain, brain, filepath.Join(home, "missing")})

	paths, err := adapter.Discover(t.Context())
	if err != nil || (len(paths) != 1 || paths[0].Path != path) {
		t.Fatalf("discover = %v, %v, want only %s", paths, err, path)
	}
	session, err := adapter.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != "relay" || session.Agent != model.AgentAgy || session.Title != "Repair the relay." ||
		session.CWD != "" || session.Messages != 3 || session.ToolCalls != 2 || !session.HasError ||
		session.SourceSize != int64(len(fixtureSteps)) || len(session.Events) != 0 {
		t.Fatalf("unexpected summary: %+v", session)
	}
	if !session.StartedAt.Equal(time.Date(2026, 8, 5, 1, 24, 0, 0, time.UTC)) ||
		!session.UpdatedAt.Equal(session.StartedAt.Add(8*time.Second)) {
		t.Fatalf("session times = %v to %v", session.StartedAt, session.UpdatedAt)
	}
	if len(session.Requests) != 3 || !reflect.DeepEqual(session.Models, []string{"gemini-4-hydrogen-high", "gemini-4-hydrogen-tiered-high", "gemini-9-unknown"}) ||
		session.TotalUsage().PromptTokens() != 41 || session.TotalUsage().OutputTokens != 6 ||
		session.Cost.USD != 12.5 || !session.Cost.Estimated ||
		!reflect.DeepEqual(session.Cost.EstimatedRates, []model.EstimatedRate{{Model: "gemini-4-hydrogen-tiered-high", PricingModel: "gemini/gemini-4-hydrogen"}}) ||
		!reflect.DeepEqual(session.Cost.MissingPricingModels, []string{"gemini-9-unknown"}) {
		t.Fatalf("requests = %+v, usage = %+v, cost = %+v", session.Requests, session.TotalUsage(), session.Cost)
	}

	writeFixture(t, brain, filepath.Join("relay", transcriptName), fixtureSteps+"\n"+`{"step_index":10,"type":"USER_INPUT","content":"Appended after discovery"}`)
	if err := adapter.LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	var kinds []model.EventKind
	var calls, results []model.Event
	requestIndex := 0
	for _, event := range session.Events {
		kinds = append(kinds, event.Kind)
		ref := event.RecordRef
		if ref.Path != path || ref.Length <= 0 || ref.Offset < 0 || ref.Offset+ref.Length > session.SourceSize ||
			ref.Digest != sha256.Sum256([]byte(fixtureSteps[ref.Offset:ref.Offset+ref.Length])) {
			t.Fatalf("bad record reference for %s: %+v", event.Kind, ref)
		}
		switch event.Kind {
		case model.EventToolCall:
			calls = append(calls, event)
		case model.EventToolResult:
			results = append(results, event)
		}
		if event.Usage != nil {
			request := session.Requests[requestIndex]
			if request.MessageID != "" || request.RequestID != "" || request.Offset != ref.Offset || request.Unix != event.Timestamp.Unix() ||
				*event.Usage != request.Usage || event.Model != request.Usage.Model || event.Cost.Total() != request.USD {
				t.Fatalf("usage event = %+v, ledger = %+v", event, request)
			}
			wantEstimated := requestIndex == 1
			wantModel := ""
			if wantEstimated {
				wantModel = "gemini/gemini-4-hydrogen"
			}
			if event.Priced != (requestIndex < 2) || event.CostEstimated != wantEstimated || event.PricingModel != wantModel {
				t.Fatalf("request %d event pricing = %+v", requestIndex, event)
			}
			requestIndex++
		}
	}
	wantKinds := []model.EventKind{
		model.EventUser, model.EventUser, model.EventThinking, model.EventAssistantText,
		model.EventToolCall, model.EventToolCall, model.EventUsage, model.EventToolResult, model.EventToolResult,
		model.EventUsage, model.EventAssistantText, model.EventUsage, model.EventSystem,
	}
	if !reflect.DeepEqual(kinds, wantKinds) || requestIndex != len(session.Requests) {
		t.Fatalf("event kinds = %v, saw usage for %d requests", kinds, requestIndex)
	}
	if !session.Events[0].Harness || session.Events[1].Harness || session.Events[1].Text != "Repair the relay." ||
		session.Events[2].Text != "Check relay voltage" || session.Events[3].Text != "Inspecting the relay." ||
		session.Events[len(session.Events)-1].Text != "Provider unavailable" {
		t.Fatal("timeline did not preserve the expected texts or harness flag")
	}
	for index, want := range []struct{ callID, input, summary, output string }{
		{"2:0", `{"command":"read-meter"}`, "Completed", "12 V"},
		{"2:1", `{"command":"read-dial"}`, "Error", "Meter unavailable\nNo dial reading"},
	} {
		call, result := calls[index], results[index]
		if want := time.Duration(index+1) * time.Second; call.Duration != want {
			t.Errorf("duration=%v, want %v", call.Duration, want)
		}
		if call.CallID != want.callID || result.CallID != call.CallID || result.ToolName != call.ToolName ||
			call.ToolInput != want.input || call.ResultSummary != want.summary || call.Detail.Output != want.output {
			t.Fatalf("call = %+v, detail = %+v, result = %+v, want %+v", call, call.Detail, result, want)
		}
	}
}

func TestErrorSteps(t *testing.T) {
	for _, test := range []struct {
		step     string
		kind     model.EventKind
		text     string
		hasError bool
	}{
		{`{"type":"GENERIC","status":"ERROR","error":"Missing call"}`, model.EventToolResult, "Missing call", false},
		{`{"type":"ERROR_MESSAGE","error":"Provider unavailable"}`, model.EventSystem, "Provider unavailable", true},
	} {
		t.Run(string(test.kind), func(t *testing.T) {
			brain := filepath.Join(fixtureHome(t), "brain")
			path := writeFixture(t, brain, filepath.Join("relay", transcriptName), test.step)
			adapter := NewSource(cost.NewCalculator(nil), []string{brain})
			session, err := adapter.ParseContext(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			if session.HasError != test.hasError {
				t.Errorf("HasError = %v, want %v", session.HasError, test.hasError)
			}
			if err := adapter.LoadNodeEvents(t.Context(), session); err != nil {
				t.Fatal(err)
			}
			got := session.Events[0]
			text := got.Text
			if got.Detail != nil {
				text = got.Detail.Output
			}
			if test.kind == model.EventToolResult && got.Text != "Error" {
				t.Errorf("tool result text = %q, want Error", got.Text)
			}
			if got.Kind != test.kind || got.CallID != "" || text != test.text {
				t.Fatalf("unexpected error event = %+v", got)
			}
		})
	}
}

func TestMetadataRewriteKeepsSummary(t *testing.T) {
	home := fixtureHome(t)
	brain := filepath.Join(home, "brain")
	path := writeFixture(t, brain, filepath.Join("relay", transcriptName), fixtureSteps)
	const metadata = `{"conversations":{"relay":{"summary":{"Title":"Relay inspection","WorkspaceURIs":["file:///workspace/relay"]}}}}`
	writeFixture(t, home, conversationMetadataName, metadata)
	adapter := NewSource(cost.NewCalculator(nil), []string{brain})
	before, err := adapter.FingerprintContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}

	writeFixture(t, home, conversationMetadataName, `{"relay":`)
	session, err := adapter.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if session.Title != "Relay inspection" || session.CWD != "/workspace/relay" {
		t.Fatalf("summary during rewrite = title %q and CWD %q", session.Title, session.CWD)
	}
	writeFixture(t, home, conversationMetadataName, metadata)
	after, err := adapter.FingerprintContext(t.Context(), path)
	if err != nil || after != before {
		t.Fatalf("fingerprint after identical metadata rewrite = %q, %v, want %q", after, err, before)
	}
}

func TestMetadataFallbacksAndFingerprint(t *testing.T) {
	home := fixtureHome(t)
	brain := filepath.Join(home, "brain")
	path := writeFixture(t, brain, filepath.Join("relay", transcriptName),
		`{"type":"USER_INPUT","content":"<USER_REQUEST>Repair the relay.</USER_REQUEST>","created_at":"2026-08-05T01:24:00Z"}`)
	adapter := NewSource(cost.NewCalculator(nil), []string{brain})
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{CacheDir: t.TempDir()})
	var previous string
	check := func(title, cwd string) {
		t.Helper()
		fingerprint, err := adapter.FingerprintContext(t.Context(), path)
		if err != nil || fingerprint == previous {
			t.Fatalf("fingerprint = %q, %v, previous %q", fingerprint, err, previous)
		}
		previous = fingerprint
		sessions, err := registry.Discover(t.Context())
		if err != nil || len(sessions) != 1 {
			t.Fatalf("discovery = %v, %v", sessions, err)
		}
		project := ""
		if cwd != "" {
			project = filepath.Base(cwd)
		}
		if got := sessions[0]; got.Title != title || got.CWD != cwd || got.Project != project {
			t.Fatalf("title/CWD/project = %q/%q/%q, want %q/%q/%q", got.Title, got.CWD, got.Project, title, cwd, project)
		}
	}

	cachedDir := filepath.FromSlash("/workspace/archive room")
	lastDir := filepath.FromSlash("/workspace/active")
	check("Repair the relay.", "")
	writeFixture(t, home, lastConversationsName, `{"/workspace/active":"relay"}`)
	check("Repair the relay.", lastDir)
	writeFixture(t, home, conversationMetadataName,
		`{"conversations":{"relay":{"summary":{"Title":"Cached relay","WorkspaceURIs":["file:///workspace/archive%20room","file:///workspace/secondary"]}}}}`)
	check("Cached relay", cachedDir)

	writeFixture(t, home, conversationMetadataName,
		`{"conversations":{"other":{"summary":{"Title":"Another conversation"}},"relay":{"summary":{"Title":"Cached relay","WorkspaceURIs":["file:///workspace/archive%20room","file:///workspace/longer-secondary"]}}}}`)
	writeFixture(t, home, lastConversationsName, `{"/workspace/active":"relay","/workspace/elsewhere":"other"}`)
	if got, err := adapter.FingerprintContext(t.Context(), path); err != nil || got != previous {
		t.Fatalf("unrelated cache rewrite changed fingerprint from %q to %q, error %v", previous, got, err)
	}

	writeFixture(t, home, conversationMetadataName,
		`{"conversations":{"relay":{"summary":{"Title":"Retitled relay","WorkspaceURIs":["file:///workspace/archive%20room"]}}}}`)
	check("Retitled relay", cachedDir)
	writeFixture(t, home, conversationMetadataName,
		`{"conversations":{"relay":{"summary":{"Title":"Retitled relay","WorkspaceURIs":["file:///workspace/current"]}}}}`)
	check("Retitled relay", filepath.FromSlash("/workspace/current"))
	writeFixture(t, home, lastConversationsName, `{"/workspace/recent":"relay"}`)
	check("Retitled relay", filepath.FromSlash("/workspace/current"))
	writeFixture(t, home, conversationMetadataName,
		`{"conversations":{"relay":{"summary":{"Title":"Cached relay","WorkspaceURIs":["file:///workspace/archive%20room"]}}}}`)
	writeFixture(t, home, lastConversationsName, `{"/workspace/active":"relay"}`)
	check("Cached relay", cachedDir)
	annotation := writeFixture(t, home, annotationName("relay"), `title: "Live relay \"A\""`)
	check(`Live relay "A"`, cachedDir)
	writeFixture(t, home, annotationName("relay"), `title: "Repaired relay"`)
	check("Repaired relay", cachedDir)
	if err := os.Remove(annotation); err != nil {
		t.Fatal(err)
	}
	check("Cached relay", cachedDir)
	writeFixture(t, home, conversationMetadataName, `{"conversations":{"relay":{"summary":{"Title":"Cached without workspace"}}}}`)
	check("Cached without workspace", lastDir)
	writeFixture(t, home, lastConversationsName, `{}`)
	check("Cached without workspace", "")
	writeFixture(t, home, conversationMetadataName, `{}`)
	check("Repair the relay.", "")
	writeFixture(t, brain, filepath.Join("relay", transcriptName), `{"type":"USER_INPUT","content":"Replace the relay."}`)
	check("Replace the relay.", "")
}

func TestAffectedPathAndFollow(t *testing.T) {
	home := fixtureHome(t)
	brain := filepath.Join(fixtureHome(t), "transcripts")
	path := writeFixture(t, brain, filepath.Join("relay", transcriptName), `{"type":"USER_INPUT","content":"Repair the relay."}`)
	copyName := filepath.Join("relay", ".system_generated", "logs", "transcript.jsonl")
	other := writeFixture(t, brain, copyName, "{}")
	alias := filepath.Join(home, "brain")
	if err := os.Symlink(brain, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	adapter := NewSource(cost.NewCalculator(nil), []string{alias})
	for pathIn, want := range map[string]string{
		path: path, other: path, filepath.Join(brain, "relay", "chunks", "part.jsonl"): path,
		filepath.Join(home, "unrelated.jsonl"): filepath.Join(home, "unrelated.jsonl"),
	} {
		if got, err := adapter.AffectedPathContext(t.Context(), pathIn); err != nil || got != want {
			t.Fatalf("affected path for %s = %s, %v, want %s", pathIn, got, err, want)
		}
	}

	registry := source.NewRegistry([]source.Source{adapter}, source.Options{CacheDir: t.TempDir()})
	initial := make(chan struct{})
	follower, err := registry.Follow(t.Context(), source.WatchOptions{
		Interval: 10 * time.Millisecond, InitialDiscoveryDone: initial,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = follower.Close() })
	if _, err := registry.Discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(initial)
	writeFixture(t, home, annotationName("relay"), `title:"Ready for launch"`)
	writeFixture(t, brain, copyName, `{"changed":true}`)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case update, ok := <-follower.Updates():
			if !ok {
				t.Fatal("follower closed before refreshing the transcript")
			}
			for _, session := range update.Sessions {
				if session.Path == path && session.Title == "Ready for launch" {
					return
				}
			}
		case <-deadline:
			t.Fatal("transcript.jsonl change did not refresh the conversation title")
		}
	}
}

func TestSharedJSONMemo(t *testing.T) {
	home := t.TempDir()
	writeFixture(t, home, lastConversationsName, `{"/workspace/relay":"first"}`)
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	adapter := NewSource(cost.NewCalculator(nil), nil)
	calls := 0
	decode := func(data []byte) (map[string]string, error) {
		calls++
		return decodeWorkspaces(data)
	}
	check := func(id string, wantCalls int) {
		t.Helper()
		var group sync.WaitGroup
		for range 16 {
			copied := adapter
			group.Go(func() {
				data, err := copied.metadata.workspaces.load(root, lastConversationsName, decode)
				if err != nil || data[id] != filepath.FromSlash("/workspace/relay") {
					t.Errorf("shared result = %v, %v, want workspace for %s", data, err, id)
				}
			})
		}
		group.Wait()
		if calls != wantCalls {
			t.Fatalf("decoder ran %d times, want %d", calls, wantCalls)
		}
	}
	check("first", 1)
	writeFixture(t, home, lastConversationsName, `{"/workspace/relay":"second"}`)
	check("second", 2)

	writeFixture(t, home, lastConversationsName, "{partial")
	check("second", 3)

	otherHome := t.TempDir()
	writeFixture(t, otherHome, lastConversationsName, `{"/workspace/remote":"second"}`)
	other, err := os.OpenRoot(otherHome)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if data, err := adapter.metadata.workspaces.load(other, lastConversationsName, decode); err != nil ||
		data["second"] != filepath.FromSlash("/workspace/remote") || calls != 4 {
		t.Fatalf("other home result = %v, %v (%d decodes)", data, err, calls)
	}
}

func TestTranscriptStaysInsideConversation(t *testing.T) {
	brain := filepath.Join(fixtureHome(t), "brain")
	target := writeFixture(t, brain, filepath.Join("other", transcriptName), `{"type":"USER_INPUT","content":"Another conversation"}`)
	path := filepath.Join(brain, "relay", transcriptName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	adapter := NewSource(cost.NewCalculator(nil), []string{brain})
	if _, err := adapter.ParseContext(t.Context(), path); err == nil {
		t.Fatal("summary read a transcript outside the conversation")
	}
	if err := adapter.LoadNodeEvents(t.Context(), &model.Session{Path: path}); err == nil {
		t.Fatal("detail read a transcript outside the conversation")
	}
	paths, err := adapter.Discover(t.Context())
	if err != nil || (len(paths) != 1 || paths[0].Path != target) {
		t.Fatalf("discover = %v, %v, want only the regular transcript", paths, err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	local := writeFixture(t, filepath.Dir(path), "copy.jsonl", "{}")
	if err := os.Symlink(filepath.Base(local), path); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ParseContext(t.Context(), path); err == nil {
		t.Fatal("a symlinked transcript cannot support raw reads")
	}
}

func fixtureHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func writeFixture(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInvalidUsageKeepsPlannerContent(t *testing.T) {
	brain := filepath.Join(fixtureHome(t), "brain")
	path := writeFixture(t, brain, filepath.Join("relay", transcriptName), `{"type":"PLANNER_RESPONSE","model":"m","output_tokens":-3,"content":"Check","tool_calls":[{"name":"read"}]}
{"type":"PLANNER_RESPONSE","model":"m","output_tokens":1}`)
	adapter := NewSource(cost.NewCalculator(cost.Table{"m": {Output: 1}}), []string{brain})
	session, err := adapter.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Requests) != 1 || session.Cost.USD != 1 || session.Messages != 1 || session.ToolCalls != 1 || len(session.Events) != 3 || session.Events[0].Text != "Check" || session.Events[1].ToolName != "read" || session.Events[2].Cost.Total() != 1 {
		t.Fatalf("requests=%d cost=%v events=%d", len(session.Requests), session.Cost.USD, len(session.Events))
	}
}

func TestToolResultsDoNotCrossPlannerOrStepGap(t *testing.T) {
	brain := filepath.Join(fixtureHome(t), "brain")
	path := writeFixture(t, brain, filepath.Join("relay", transcriptName), `{"step_index":0,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"old"}]}
{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"current"},{"name":"lost"},{"name":"last"}]}
{"step_index":2,"type":"GENERIC","content":"current result"}
{"step_index":3,
{"step_index":4,"type":"GENERIC","content":"orphan"}`)
	session := &model.Session{Path: path}
	if err := NewSource(cost.Calculator{}, []string{brain}).LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	var matched []string
	for _, event := range session.Events {
		if event.Kind == model.EventToolCall && event.Detail.Output != "" {
			matched = append(matched, event.ToolName)
		}
	}
	last := session.Events[len(session.Events)-1]
	if !reflect.DeepEqual(matched, []string{"current"}) || last.CallID != "" || last.Detail == nil || last.Detail.Output != "orphan" {
		t.Fatalf("matched=%v last result call=%q", matched, last.CallID)
	}
}

func loadTranscript(t *testing.T, steps string) *model.Session {
	t.Helper()
	brain := filepath.Join(fixtureHome(t), "brain")
	path := writeFixture(t, brain, filepath.Join("relay", transcriptName), steps)
	adapter := NewSource(cost.NewCalculator(nil), []string{brain})
	session, err := adapter.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestToolOutcomesAndPlannerCancellation(t *testing.T) {
	s := loadTranscript(t, `{"step_index":0,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command"},{"name":"run_command"},{"name":"run_command"},{"name":"run_command"}]}
{"step_index":1,"type":"GENERIC","status":"DONE","exit_code":7}
{"step_index":2,"type":"GENERIC","status":"DONE","exit_code":0}
{"step_index":3,"type":"GENERIC","status":"CANCELED","exit_code":1,"error":"Stopped","content":"Partial"}
{"step_index":4,"type":"GENERIC","status":"ERROR","exit_code":1}
{"step_index":5,"type":"PLANNER_RESPONSE","status":"CANCELED","output_tokens":4}`)
	for i, want := range []string{"Exit 7", "Exit 0", "Canceled", "Error"} {
		if s.Events[i].ResultSummary != want || s.Events[i+5].Text != want {
			t.Errorf("call %d: want %s on call and result", i, want)
		}
	}
	if s.Events[2].Detail.Output != "Stopped\nPartial" || s.HasError {
		t.Error("lost cancellation details or counted an API failure")
	}
	if len(s.Events) != 11 || s.Events[9].Kind != model.EventSystem || s.Events[9].Text != "Canceled" || s.Events[10].Usage.OutputTokens != 4 {
		t.Error("missing cancellation or billed usage")
	}
}

func TestCleanTimelineFields(t *testing.T) {
	token := "gAAAA" + strings.Repeat("x", 59)
	const tag = "<system-reminder>noise</system-reminder>"
	s := loadTranscript(t, `{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>`+tag+`go</USER_REQUEST>"}
{"step_index":1,"type":"PLANNER_RESPONSE","content":"`+tag+token+`","thinking":"`+token+`","tool_calls":[{"name":"read","args":{"text":"`+token+`"}}]}
{"step_index":2,"type":"GENERIC","content":"`+tag+token+`"}`)
	const hidden = "<encrypted 64 chars>"
	call := s.Events[3]
	if s.Events[0].Text != "go" || s.Events[1].Text != hidden || s.Events[2].Text != hidden || !strings.Contains(call.ToolInput, hidden) || !strings.Contains(call.Detail.Input, hidden) || call.Detail.Output != tag+hidden {
		t.Error("wrong message or tool field cleaning")
	}
	raw, err := source.ReadRecord(t.Context(), call.RecordRef)
	if err != nil || !strings.Contains(string(raw), tag+token) {
		t.Error("raw planner record unavailable or changed")
	}
}

func TestToolPresentation(t *testing.T) {
	s := loadTranscript(t, `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"first\nsecond"}},{"name":"edit_file","args":{"Path":"a","Target":"old","Replacement":"new"}},{"name":"edit_file","args":{"Path":"b","Edits":[{"Target":"old","Replacement":""},{"Target":"","Replacement":"new"}]}},{"name":"edit_file","args":{"Path":"c","Edits":[{"Target":"old"}]}}]}`)
	for i, want := range []struct{ header, input, diff string }{
		{"first", "first\nsecond", ""},
		{"a", "a", "-old\n+new"},
		{"b", "b", "-old\n\n+new"},
		{`{"Path":"c","Edits":[{"Target":"old"}]}`, `{
  "Path": "c",
  "Edits": [
    {
      "Target": "old"
    }
  ]
}`, ""},
	} {
		call := s.Events[i]
		if call.ToolInput != want.header || call.Detail.Input != want.input || call.Detail.Diff != want.diff {
			t.Errorf("call %d: header=%q detail=%+v", i, call.ToolInput, call.Detail)
		}
	}
}
