package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/agents"
	machinecli "github.com/motoki317/agtlog/internal/cli"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/tui"
)

func TestApplicationContextCancelsOnInterrupt(t *testing.T) {
	signal.Ignore(os.Interrupt)
	t.Cleanup(func() { signal.Reset(os.Interrupt) })
	ctx, stop := newApplicationContext()
	defer stop()

	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("application context was not cancelled by interrupt")
	}
}

func TestCapGOMAXPROCS(t *testing.T) {
	tests := []struct {
		name        string
		environment map[string]string
		current     int
		wantCalls   []int
	}{
		{name: "caps larger default", current: 24, wantCalls: []int{0, defaultMaxProcs}},
		{name: "keeps smaller default", current: 4, wantCalls: []int{0}},
		{name: "keeps explicit value", environment: map[string]string{"GOMAXPROCS": "24"}, current: 24},
		{name: "keeps explicit empty value", environment: map[string]string{"GOMAXPROCS": ""}, current: 24},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var calls []int
			capGOMAXPROCS(func(name string) (string, bool) {
				value, ok := test.environment[name]
				return value, ok
			}, func(value int) int {
				calls = append(calls, value)
				return test.current
			})
			if !reflect.DeepEqual(calls, test.wantCalls) {
				t.Fatalf("GOMAXPROCS calls = %v, want %v", calls, test.wantCalls)
			}
		})
	}
}

func TestXDGAppDirUsesXDGThenHome(t *testing.T) {
	tests := []struct {
		name string
		xdg  string
		want string
	}{
		{name: "xdg", xdg: "/cache", want: "/cache/agtlog"},
		{name: "home fallback", want: "/workspace/home/.cache/agtlog"},
		{name: "relative xdg fallback", xdg: "relative-cache", want: "/workspace/home/.cache/agtlog"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := xdgAppDir("/workspace/home", test.xdg, ".cache"); got != test.want {
				t.Fatalf("xdgAppDir() = %q, want %q", got, test.want)
			}
		})
	}
}

func writeCodexSession(t *testing.T, home, sessionID string) string {
	t.Helper()
	root := filepath.Join(home, "sessions", "2026", "08", "23")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "rollout-"+sessionID+".jsonl")
	content := fmt.Sprintf("{\"timestamp\":\"2026-08-23T01:02:03Z\",\"type\":\"session_meta\",\"payload\":{\"session_id\":%q,\"cwd\":\"/workspace/observatory\",\"originator\":\"codex_exec\"}}\n", sessionID) +
		"{\"timestamp\":\"2026-08-23T01:02:04Z\",\"type\":\"event_msg\",\"payload\":{\"type\":\"user_message\",\"message\":\"Map a lunar crater\"}}\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeCodexSidecarRun(t *testing.T, home string) {
	t.Helper()
	root := filepath.Join(home, "sessions", "2026", "08", "23")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	parent := strings.Join([]string{
		`{"timestamp":"2037-08-23T01:02:03Z","type":"session_meta","payload":{"id":"aaaaaaaa-1111-2222-3333-444444444555","session_id":"aaaaaaaa-1111-2222-3333-444444444555","cwd":"/workspace/observatory","originator":"codex_exec"}}`,
		`{"timestamp":"2037-08-23T01:02:04Z","type":"turn_context","payload":{"model":"gpt-5.6-sol"}}`,
		`{"timestamp":"2037-08-23T01:02:05Z","type":"event_msg","payload":{"type":"user_message","message":"Orbit survey"}}`,
		`{"timestamp":"2037-08-23T01:02:06Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":6000,"total_tokens":6000},"last_token_usage":{"input_tokens":6000,"total_tokens":6000}}}}`,
		`{"timestamp":"2037-08-23T01:02:07Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"bbbbbbbb-1111-2222-3333-444444444666","agent_path":"/root/scout","kind":"started"}}`,
	}, "\n") + "\n"
	child := strings.Join([]string{
		`{"timestamp":"2037-08-23T01:02:07Z","type":"session_meta","payload":{"id":"bbbbbbbb-1111-2222-3333-444444444666","session_id":"aaaaaaaa-1111-2222-3333-444444444555","parent_thread_id":"aaaaaaaa-1111-2222-3333-444444444555","cwd":"/workspace/observatory","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2037-08-23T01:02:08Z","type":"turn_context","payload":{"model":"gpt-5.6-sol"}}`,
		`{"timestamp":"2037-08-23T01:02:09Z","type":"event_msg","payload":{"type":"user_message","message":"Scout mirror"}}`,
		`{"timestamp":"2037-08-23T01:02:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"total_tokens":2000},"last_token_usage":{"input_tokens":2000,"total_tokens":2000}}}}`,
	}, "\n") + "\n"
	files := map[string]string{
		"rollout-aaaaaaaa-1111-2222-3333-444444444555.jsonl": parent,
		"rollout-bbbbbbbb-1111-2222-3333-444444444666.jsonl": child,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func writeClaudeReplay(t *testing.T, home, project, sessionID, timestamp string) string {
	t.Helper()
	root := filepath.Join(home, "projects", project)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, sessionID+".jsonl")
	content := fmt.Sprintf("{\"type\":\"user\",\"uuid\":\"user-%s\",\"timestamp\":%q,\"sessionId\":%q,\"cwd\":\"/workspace/observatory\",\"message\":{\"role\":\"user\",\"content\":\"Map a lunar crater\"}}\n", sessionID, timestamp, sessionID) +
		fmt.Sprintf("{\"type\":\"assistant\",\"uuid\":\"assistant-%s\",\"timestamp\":%q,\"sessionId\":%q,\"cwd\":\"/workspace/observatory\",\"requestId\":\"request-shared\",\"message\":{\"id\":\"message-shared\",\"model\":\"claude-opus-4-8\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n", sessionID, timestamp, sessionID)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func setRegistryEnvironment(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-base"))
	t.Setenv("CODEX_HOME", "")
	t.Setenv("FREEHAND_HOME", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("OPENCODE_DB", "")
	for _, definition := range agents.All() {
		t.Setenv(definition.DirsEnv(), "")
	}
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("XDG_CONFIG_HOME", "")
}

func snapshotTree(t *testing.T, root string) []string {
	t.Helper()
	var snapshot []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			snapshot = append(snapshot, relative+string(filepath.Separator))
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		snapshot = append(snapshot, relative+"\x00"+string(content))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestDefaultRegistryDiscoversDefaultAndExtraCodexHomes(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	writeCodexSession(t, filepath.Join(home, ".codex"), "session-default")
	extraHome := filepath.Join(home, "codex-archive")
	writeCodexSession(t, extraHome, "session-archive")
	extraBefore := snapshotTree(t, extraHome)

	registry, err := defaultRegistry(context.Background(), cliOptions{agent: "codex", offline: true, agentDirs: machinecli.AgentDirs{model.AgentCodex: {extraHome}}})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := registry.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool)
	for _, session := range sessions {
		ids[session.ID] = true
	}
	if len(sessions) != 2 || !ids["session-default"] || !ids["session-archive"] {
		t.Fatalf("sessions = %#v, want default and archive", sessions)
	}

	var output bytes.Buffer
	if err := executeApplication(
		context.Background(), []string{"list", "--agent", "codex", "--codex-dir", extraHome},
		strings.NewReader(""), &output, io.Discard, defaultRegistry,
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
			t.Fatal("TUI runner called for list command")
			return nil
		},
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "session-default") || !strings.Contains(output.String(), "session-archive") {
		t.Fatalf("list output = %q, want default and archive sessions", output.String())
	}
	if extraAfter := snapshotTree(t, extraHome); !reflect.DeepEqual(extraAfter, extraBefore) {
		t.Fatalf("configured Codex home changed from %q to %q", extraBefore, extraAfter)
	}
}

func TestDefaultRegistryResolvesFlagsBeforeEnvironmentPerAgent(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	claudeBase := filepath.Join(home, "claude-base")
	codexBase := filepath.Join(home, "codex-base")
	claudeFlag := filepath.Join(home, "claude-flag")
	claudeEnv := filepath.Join(home, "claude-env")
	codexEnv := filepath.Join(home, "codex-env")
	for _, dir := range []string{claudeBase, codexBase, claudeFlag, claudeEnv, codexEnv} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claudeBase)
	t.Setenv("CODEX_HOME", codexBase)
	t.Setenv("AGTLOG_CLAUDE_DIRS", claudeEnv)
	t.Setenv("AGTLOG_CODEX_DIRS", codexEnv)

	registry, err := defaultRegistry(context.Background(), cliOptions{offline: true, agentDirs: machinecli.AgentDirs{model.AgentClaude: {claudeFlag}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(claudeBase, "projects"),
		filepath.Join(claudeFlag, "projects"),
		filepath.Join(codexBase, "sessions"),
		filepath.Join(codexEnv, "sessions"),
		filepath.Join(home, ".gemini", "antigravity-cli", "brain"),
		filepath.Join(home, ".freehand", "sessions"),
		filepath.Join(home, ".pi", "agent", "sessions"),
		filepath.Join(home, ".local", "share", "opencode", "opencode.db"),
	}
	if got := registry.Roots(); !reflect.DeepEqual(got, want) {
		t.Fatalf("registry roots = %v, want %v", got, want)
	}
}

func TestDefaultRegistryReadsPlatformSeparatedEnvironmentHomes(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	first := filepath.Join(home, "codex,archive")
	second := filepath.Join(home, "codex-second")
	for _, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AGTLOG_CODEX_DIRS", strings.Join([]string{" " + first + " ", "", second}, string(os.PathListSeparator)))

	registry, err := defaultRegistry(context.Background(), cliOptions{agent: "codex", offline: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(home, ".codex", "sessions"),
		filepath.Join(first, "sessions"),
		filepath.Join(second, "sessions"),
	}
	if got := registry.Roots(); !reflect.DeepEqual(got, want) {
		t.Fatalf("registry roots = %v, want %v", got, want)
	}
}

func TestDefaultRegistryCollapsesMirroredClaudeHomes(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	first := filepath.Join(home, "claude-archive-a")
	second := filepath.Join(home, "claude-archive-b")
	original := writeClaudeReplay(t, first, "observatory", "session-mirror", "2026-08-23T01:02:03Z")
	mirrorRoot := filepath.Join(second, "projects", "observatory")
	if err := os.MkdirAll(mirrorRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mirrorRoot, "session-mirror.jsonl"), content, 0o600); err != nil {
		t.Fatal(err)
	}

	registry, err := defaultRegistry(context.Background(), cliOptions{agent: "claude", offline: true, agentDirs: machinecli.AgentDirs{model.AgentClaude: {first, second}}})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := registry.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	inputTokens := int64(0)
	for _, session := range sessions {
		inputTokens += session.OwnedUsage().InputTokens
	}
	if len(sessions) != 1 || inputTokens != 10 {
		t.Fatalf("sessions = %d, input tokens = %d, want one session and 10 tokens", len(sessions), inputTokens)
	}

	var output bytes.Buffer
	if err := executeApplication(
		context.Background(),
		[]string{"list", "--offline", "--agent", "claude", "--claude-dir", first, "--claude-dir", second, "--all"},
		strings.NewReader(""), &output, io.Discard, defaultRegistry,
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
			t.Fatal("TUI runner called for list command")
			return nil
		},
	); err != nil {
		t.Fatal(err)
	}
	var response machinecli.ListResponse
	if err := json.Unmarshal(output.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Sessions) != 1 || response.Sessions[0].Tokens.UncachedInput != 10 || len(response.Warnings) != 0 {
		t.Fatalf("list response = %#v, want one owned mirrored session without warnings", response)
	}
}

func TestMirroredCodexSidecarsStayOneGraphAcrossFrontends(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	first := filepath.Join(home, "codex-archive-a")
	second := filepath.Join(home, "codex-archive-z")
	writeCodexSidecarRun(t, first)
	writeCodexSidecarRun(t, second)

	discover := func(dirs []string) ([]*model.Session, string) {
		t.Helper()
		registry, err := defaultRegistry(context.Background(), cliOptions{agent: "codex", offline: true, agentDirs: machinecli.AgentDirs{model.AgentCodex: dirs}})
		if err != nil {
			t.Fatal(err)
		}
		var sessions []*model.Session
		var view string
		runner := func(_ context.Context, _ io.Reader, _ io.Writer, initial tui.Model, updates <-chan source.SessionUpdate) error {
			select {
			case update := <-updates:
				if update.DiscoveryErr != nil || !update.DiscoveryComplete {
					t.Fatalf("TUI discovery update = %#v", update)
				}
				sessions = update.Sessions
				updated, _ := initial.Update(update)
				view = ansi.Strip(updated.(tui.Model).View().Content)
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for TUI discovery")
			}
			return nil
		}
		if err := executeTUI(context.Background(), cliOptions{noWatch: true}, strings.NewReader(""), io.Discard, registry, runner); err != nil {
			t.Fatal(err)
		}
		return sessions, view
	}
	list := func(dirs []string) machinecli.ListResponse {
		t.Helper()
		args := []string{"list", "--format", "json", "--offline", "--agent", "codex", "--all"}
		for _, dir := range dirs {
			args = append(args, "--codex-dir", dir)
		}
		var output bytes.Buffer
		if err := executeApplication(
			context.Background(), args, strings.NewReader(""), &output, io.Discard, defaultRegistry,
			func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
				t.Fatal("TUI runner called for list command")
				return nil
			},
		); err != nil {
			t.Fatal(err)
		}
		var response machinecli.ListResponse
		if err := json.Unmarshal(output.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	assertGraph := func(label string, sessions []*model.Session) {
		t.Helper()
		if len(sessions) != 1 || sessions[0].ID != "aaaaaaaa-1111-2222-3333-444444444555" ||
			len(sessions[0].Subagents) != 1 || sessions[0].Subagents[0].ID != "bbbbbbbb-1111-2222-3333-444444444666" {
			t.Fatalf("%s sessions = %#v, want one parent with one linked sidecar", label, sessions)
		}
		if got := sessions[0].OwnedUsage().TotalTokens(); got != 8000 {
			t.Fatalf("%s total tokens = %d, want 8000", label, got)
		}
		if got := sessions[0].OwnedCost().USD; got <= 0 {
			t.Fatalf("%s total cost = %f, want a priced parent and child", label, got)
		}
	}

	oneTUISessions, oneTUIView := discover([]string{first})
	mirroredTUISessions, mirroredTUIView := discover([]string{first, second})
	assertGraph("one-home TUI", oneTUISessions)
	assertGraph("mirrored TUI", mirroredTUISessions)
	if oneTUISessions[0].OwnedCost().USD != mirroredTUISessions[0].OwnedCost().USD {
		t.Fatalf("mirrored TUI cost = %f, want one-home cost %f", mirroredTUISessions[0].OwnedCost().USD, oneTUISessions[0].OwnedCost().USD)
	}
	for label, view := range map[string]string{"one-home TUI": oneTUIView, "mirrored TUI": mirroredTUIView} {
		if !strings.Contains(view, " 1/1 ") || !strings.Contains(view, "Orbit survey") || strings.Contains(view, "Scout mirror") {
			t.Fatalf("%s view does not show one parent-only row:\n%s", label, view)
		}
	}
	if mirroredTUIView != oneTUIView {
		t.Fatalf("mirrored TUI view differs from one-home baseline:\n%s\n--- baseline ---\n%s", mirroredTUIView, oneTUIView)
	}

	oneList := list([]string{first})
	mirroredList := list([]string{first, second})
	if !reflect.DeepEqual(mirroredList, oneList) {
		t.Fatalf("mirrored list = %#v, want one-home response %#v", mirroredList, oneList)
	}
	if len(mirroredList.Sessions) != 1 || mirroredList.Page.Total != 1 || mirroredList.Sessions[0].Subagents != 1 ||
		mirroredList.Sessions[0].Tokens.Total != 8000 || mirroredList.Sessions[0].Cost.USD <= 0 || len(mirroredList.Warnings) != 0 {
		t.Fatalf("mirrored list response = %#v, want one complete parent graph", mirroredList)
	}
}

func TestDefaultRegistryProtectsUnselectedAgentRootFromCache(t *testing.T) {
	home := t.TempDir()
	claudeRoot := filepath.Join(home, "claude")
	codexRoot := filepath.Join(home, "codex")
	xdgRoot := filepath.Join(home, "xdg")
	if err := os.MkdirAll(filepath.Join(claudeRoot, "projects", "observatory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(xdgRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","uuid":"user-1","timestamp":"2026-01-02T03:04:05Z","sessionId":"session-1","cwd":"/workspace/observatory","message":{"role":"user","content":"Map lunar craters"}}` + "\n"
	if err := os.WriteFile(filepath.Join(claudeRoot, "projects", "observatory", "session.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(codexRoot, filepath.Join(xdgRoot, "agtlog")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)
	t.Setenv("CODEX_HOME", codexRoot)
	t.Setenv("XDG_CACHE_HOME", xdgRoot)

	registry, err := defaultRegistry(context.Background(), cliOptions{agent: "claude", offline: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(codexRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unselected Codex root entries = %v, want none", entries)
	}
}

func TestDefaultRegistryRefreshFailsWhenCacheResolutionIsUnsafe(t *testing.T) {
	home := t.TempDir()
	codexRoot := filepath.Join(home, "codex")
	xdgRoot := filepath.Join(home, "xdg")
	if err := os.MkdirAll(codexRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(xdgRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(codexRoot, filepath.Join(xdgRoot, "agtlog")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	t.Setenv("CODEX_HOME", codexRoot)
	t.Setenv("XDG_CACHE_HOME", xdgRoot)

	_, err := defaultRegistry(context.Background(), cliOptions{refreshPrices: true})
	if err == nil || !strings.Contains(err.Error(), "overlaps an agent log or configuration directory") {
		t.Fatalf("defaultRegistry() error = %v, want unsafe cache refresh error", err)
	}
}

func TestDefaultRegistryRefreshRejectsCacheInsideConfigRoot(t *testing.T) {
	home := t.TempDir()
	codexRoot := filepath.Join(home, "codex")
	if err := os.MkdirAll(codexRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	t.Setenv("CODEX_HOME", codexRoot)
	t.Setenv("XDG_CACHE_HOME", codexRoot)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := defaultRegistry(ctx, cliOptions{refreshPrices: true})
	if err == nil || !strings.Contains(err.Error(), "overlaps an agent log or configuration directory") {
		t.Fatalf("defaultRegistry() error = %v, want unsafe config-root cache error", err)
	}
	if _, err := os.Stat(filepath.Join(codexRoot, "agtlog")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cache directory stat error = %v, want not exist", err)
	}
}

func TestDefaultRegistryConfiguredRootKeepsCacheSafety(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	xdgRoot := filepath.Join(home, "cache-parent")
	configuredHome := filepath.Join(xdgRoot, "agtlog")
	if err := os.MkdirAll(configuredHome, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", xdgRoot)

	_, err := defaultRegistry(context.Background(), cliOptions{refreshPrices: true, agentDirs: machinecli.AgentDirs{model.AgentCodex: {configuredHome}}})
	if err == nil || !strings.Contains(err.Error(), "overlaps an agent log or configuration directory") {
		t.Fatalf("defaultRegistry() error = %v, want unsafe configured-root cache error", err)
	}
	if entries, readErr := os.ReadDir(configuredHome); readErr != nil || len(entries) != 0 {
		t.Fatalf("configured home entries = %v, error = %v, want no writes", entries, readErr)
	}
}

func TestResolveVersionUsesLinkerThenModuleMetadata(t *testing.T) {
	tests := []struct {
		name   string
		linked string
		module string
		want   string
	}{
		{name: "release archive", linked: "0.5.0", module: "v0.4.4", want: "0.5.0"},
		{name: "go install module", linked: "dev", module: "v0.5.0", want: "0.5.0"},
		{name: "local build", linked: "dev", module: "(devel)", want: "dev"},
		{name: "missing metadata", linked: "dev", want: "dev"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := resolveVersion(test.linked, test.module); got != test.want {
				t.Fatalf("resolveVersion() = %q, want %q", got, test.want)
			}
		})
	}
}

type staticSource struct {
	session    *model.Session
	roots      []string
	rootsCalls *int
}

type blockingParseSource struct {
	parseStarted chan struct{}
	releaseParse chan struct{}
	parseDone    chan struct{}
}

func (s blockingParseSource) Agent() model.AgentKind { return model.AgentClaude }
func (blockingParseSource) FingerprintContext(context.Context, string) (string, error) {
	return "", nil
}
func (s blockingParseSource) CacheFingerprint() string { return "test-blocking-parser-v1" }
func (s blockingParseSource) Roots() []string          { return nil }
func (s blockingParseSource) Discover(context.Context) ([]model.Log, error) {
	return []model.Log{{Path: "session.jsonl"}}, nil
}
func (s blockingParseSource) Parse(path string) (*model.Session, error) {
	close(s.parseStarted)
	defer close(s.parseDone)
	<-s.releaseParse
	return &model.Session{ID: "session-a", Agent: model.AgentClaude, Path: path}, nil
}
func (s blockingParseSource) ParseContext(_ context.Context, path string) (*model.Session, error) {
	return s.Parse(path)
}
func (s blockingParseSource) Reprice(*model.Session) {}

type reconcilingSource struct {
	root             string
	discovers        int
	discoveryStarted chan struct{}
	releaseDiscovery chan struct{}
}

func (s *reconcilingSource) Agent() model.AgentKind                                   { return model.AgentClaude }
func (*reconcilingSource) FingerprintContext(context.Context, string) (string, error) { return "", nil }
func (s *reconcilingSource) CacheFingerprint() string                                 { return "test-reconciling-parser-v1" }
func (s *reconcilingSource) Roots() []string                                          { return []string{s.root} }
func (s *reconcilingSource) Discover(ctx context.Context) ([]model.Log, error) {
	s.discovers++
	close(s.discoveryStarted)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.releaseDiscovery:
	}
	return []model.Log{{Path: filepath.Join(s.root, "session.jsonl")}}, nil
}
func (s *reconcilingSource) Parse(path string) (*model.Session, error) {
	id, title := "session-a", "Initial"
	if filepath.Base(path) == "watched.jsonl" {
		id, title = "session-watched", "Watched"
	}
	return &model.Session{ID: id, Agent: model.AgentClaude, Path: path, Title: title, Messages: 1}, nil
}
func (s *reconcilingSource) ParseContext(_ context.Context, path string) (*model.Session, error) {
	return s.Parse(path)
}
func (s *reconcilingSource) Reprice(*model.Session) {}

func (s staticSource) Agent() model.AgentKind                                   { return s.session.Agent }
func (staticSource) FingerprintContext(context.Context, string) (string, error) { return "", nil }
func (s staticSource) CacheFingerprint() string                                 { return "test-static-parser-v1" }
func (s staticSource) Roots() []string {
	if s.rootsCalls != nil {
		*s.rootsCalls++
	}
	return append([]string(nil), s.roots...)
}
func (s staticSource) Discover(context.Context) ([]model.Log, error) {
	return []model.Log{{Path: "session.jsonl"}}, nil
}
func (s staticSource) Parse(path string) (*model.Session, error) {
	session := *s.session
	session.Path = path
	session.Messages = 1
	return &session, nil
}
func (s staticSource) ParseContext(_ context.Context, path string) (*model.Session, error) {
	return s.Parse(path)
}
func (s staticSource) Reprice(*model.Session) {}

func run(ctx context.Context, args []string, output io.Writer, registry *source.Registry) error {
	return executeWithDiagnostics(ctx, args, output, output, func(context.Context, cliOptions) (*source.Registry, error) { return registry, nil })
}

func TestExecutePrintsVersionBeforeBuildingRegistry(t *testing.T) {
	var output bytes.Buffer
	called := false
	err := executeWithDiagnostics(context.Background(), []string{"--version", "--refresh-prices"}, &output, &output, func(context.Context, cliOptions) (*source.Registry, error) {
		called = true
		return nil, errors.New("registry unavailable")
	})
	if err != nil {
		t.Fatalf("execute() error = %v", err)
	}
	if called || output.String() != version+"\n" {
		t.Fatalf("execute() called factory = %v, output = %q", called, output.String())
	}
}

func TestRunHelpPrintsUsageAndSucceeds(t *testing.T) {
	var output bytes.Buffer
	called := false
	err := executeWithDiagnostics(context.Background(), []string{"--refresh-prices", "--help"}, &output, &output, func(context.Context, cliOptions) (*source.Registry, error) {
		called = true
		return nil, errors.New("registry unavailable")
	})
	if err != nil || called {
		t.Fatalf("execute() error = %v, called factory = %v", err, called)
	}
	if !strings.Contains(output.String(), "Usage: agtlog") || !strings.Contains(output.String(), "--refresh-prices") || !strings.Contains(output.String(), "--version") || !strings.Contains(output.String(), "--theme default|nord|dracula") {
		t.Fatalf("run() help = %q, want usage and flags", output.String())
	}
	if !strings.Contains(output.String(), "overrides AGTLOG_CLAUDE_DIRS") || !strings.Contains(output.String(), "same list separator as PATH") {
		t.Fatalf("run() help does not explain directory environment precedence: %q", output.String())
	}
	if !strings.Contains(output.String(), "--theme > AGTLOG_THEME > default\n") || !strings.Contains(output.String(), "a non-empty NO_COLOR forces mono\n") {
		t.Fatalf("run() help does not explain theme precedence: %q", output.String())
	}
}

func TestRunDispatchesListSubcommand(t *testing.T) {
	session := &model.Session{ID: "session-a", Agent: model.AgentClaude, Title: "Plan launch"}
	registry := source.NewRegistry([]source.Source{staticSource{session: session}}, source.Options{Workers: 1})
	var output bytes.Buffer
	if err := run(context.Background(), []string{"list"}, &output, registry); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"command": "list"`) || !strings.Contains(output.String(), `"ref": "claude:session-a"`) {
		t.Fatalf("list output = %q", output.String())
	}
}

func TestOnlyARunOfAllAgentsTrimsTheCache(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	unused := filepath.Join(home, "cache", "agtlog", strings.Repeat("0", 64)+".json")
	if err := os.MkdirAll(filepath.Dir(unused), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unused, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(unused, time.Time{}, time.Now().AddDate(-1, 0, 0)); err != nil {
		t.Fatal(err)
	}
	tui := func(_ context.Context, _ io.Reader, _ io.Writer, _ tui.Model, updates <-chan source.SessionUpdate) error {
		for range updates {
		}
		return nil
	}
	for _, run := range []struct {
		args []string
		kept bool
	}{
		{[]string{"list", "--offline", "--agent", "codex"}, true},
		{[]string{"--offline", "--no-watch", "--agent", "codex"}, true},
		{[]string{"list", "--offline"}, false},
	} {
		if err := executeApplication(t.Context(), run.args, strings.NewReader(""), io.Discard, io.Discard, defaultRegistry, tui); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(unused); (err == nil) != run.kept {
			t.Fatalf("after agtlog %v, the unused entry is kept = %t, want %t", run.args, err == nil, run.kept)
		}
	}
}

func TestParseOptionsReadsOfflineRefreshWatchAndAgentSelection(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want cliOptions
	}{
		{
			name: "existing options",
			args: []string{"--offline", "--no-watch", "--agent", "codex", "--theme", "nord"},
			want: cliOptions{offline: true, noWatch: true, agent: "codex", theme: "nord", agentDirs: machinecli.AgentDirs{}},
		},
		{
			name: "refresh prices",
			args: []string{"--refresh-prices"},
			want: cliOptions{refreshPrices: true, agentDirs: machinecli.AgentDirs{}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			options, err := parseOptions(test.args, io.Discard)
			if err != nil {
				t.Fatalf("parseOptions() error = %v", err)
			}
			if !reflect.DeepEqual(options, test.want) {
				t.Fatalf("parseOptions() = %#v, want %#v", options, test.want)
			}
		})
	}
}

func TestParseOptionsAccumulatesAgentDirectories(t *testing.T) {
	t.Setenv("AGTLOG_CLAUDE_DIRS", "")
	t.Setenv("AGTLOG_CODEX_DIRS", "")
	claudeA := t.TempDir()
	claudeB := t.TempDir()
	codexHome := t.TempDir()
	options, err := parseOptions([]string{
		"--claude-dir", claudeA,
		"--claude-dir=" + claudeB,
		"--codex-dir", codexHome,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want := machinecli.AgentDirs{model.AgentClaude: {claudeA, claudeB}, model.AgentCodex: {codexHome}}
	if !reflect.DeepEqual(options.agentDirs, want) {
		t.Fatalf("parseOptions() directories = %v, want %v", options.agentDirs, want)
	}
}

func TestParseOptionsFlagsBeatInvalidDirectoryEnvironment(t *testing.T) {
	home := t.TempDir()
	missing := filepath.Join(home, "missing")
	t.Setenv("AGTLOG_CLAUDE_DIRS", missing)
	t.Setenv("AGTLOG_CODEX_DIRS", missing)
	if _, err := parseOptions([]string{"--claude-dir", home, "--codex-dir", home}, io.Discard); err != nil {
		t.Fatalf("parseOptions() error = %v, want flags to override environment", err)
	}
}

func TestExecuteApplicationReportsMissingMachineDirectoryAsUsage(t *testing.T) {
	home := t.TempDir()
	missing := filepath.Join(home, "missing-claude")
	t.Setenv("AGTLOG_CLAUDE_DIRS", "")
	t.Setenv("AGTLOG_CODEX_DIRS", "")
	var output, diagnostics bytes.Buffer
	called := false
	err := executeApplication(
		context.Background(), []string{"list", "--claude-dir", missing}, strings.NewReader(""),
		&output, &diagnostics,
		func(context.Context, cliOptions) (*source.Registry, error) {
			called = true
			return nil, nil
		},
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error { return nil },
	)
	status, ok := machinecli.ExitStatus(err)
	if !ok || status != 2 || called || output.Len() != 0 || !strings.Contains(diagnostics.String(), `"code": "usage"`) || !strings.Contains(diagnostics.String(), "claude home does not exist: "+missing) || strings.Contains(diagnostics.String(), `"code": "internal"`) {
		t.Fatalf("error = %v, status = %d, called = %v, stdout = %q, stderr = %q", err, status, called, output.String(), diagnostics.String())
	}
}

func TestExecuteApplicationValidatesDirectoryEnvironmentAsUsage(t *testing.T) {
	home := t.TempDir()
	missing := filepath.Join(home, "missing-codex")
	t.Setenv("AGTLOG_CLAUDE_DIRS", "")
	t.Setenv("AGTLOG_CODEX_DIRS", missing)
	var diagnostics bytes.Buffer
	err := executeApplication(
		context.Background(), []string{"list", "--agent", "codex"}, strings.NewReader(""), io.Discard, &diagnostics,
		func(context.Context, cliOptions) (*source.Registry, error) {
			t.Fatal("registry factory called")
			return nil, nil
		},
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error { return nil },
	)
	status, ok := machinecli.ExitStatus(err)
	if !ok || status != 2 || !strings.Contains(diagnostics.String(), "codex home does not exist: "+missing) {
		t.Fatalf("error = %v, status = %d, stderr = %q", err, status, diagnostics.String())
	}
}

func TestExecuteApplicationRejectsMissingTUIDirectoryBeforeFactory(t *testing.T) {
	home := t.TempDir()
	missing := filepath.Join(home, "missing-claude")
	t.Setenv("AGTLOG_CLAUDE_DIRS", "")
	t.Setenv("AGTLOG_CODEX_DIRS", "")
	var diagnostics bytes.Buffer
	called := false
	err := executeApplication(
		context.Background(), []string{"--claude-dir", missing}, strings.NewReader(""), io.Discard, &diagnostics,
		func(context.Context, cliOptions) (*source.Registry, error) {
			called = true
			return nil, nil
		},
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error { return nil },
	)
	if err == nil || err.Error() != "claude home does not exist: "+missing || called || !strings.Contains(diagnostics.String(), "Usage: agtlog") {
		t.Fatalf("error = %v, called = %v, diagnostics = %q", err, called, diagnostics.String())
	}
}

func TestExecuteApplicationRejectsMissingTUIEnvironmentDirectoryBeforeFactory(t *testing.T) {
	home := t.TempDir()
	missing := filepath.Join(home, "missing-codex")
	t.Setenv("AGTLOG_CLAUDE_DIRS", "")
	t.Setenv("AGTLOG_CODEX_DIRS", missing)
	var diagnostics bytes.Buffer
	called := false
	err := executeApplication(
		context.Background(), nil, strings.NewReader(""), io.Discard, &diagnostics,
		func(context.Context, cliOptions) (*source.Registry, error) {
			called = true
			return nil, nil
		},
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
			called = true
			return nil
		},
	)
	if err == nil || err.Error() != "codex home does not exist: "+missing || called || !strings.Contains(diagnostics.String(), "Usage: agtlog") {
		t.Fatalf("error = %v, called = %v, diagnostics = %q", err, called, diagnostics.String())
	}
}

func TestExecuteApplicationReportsFlagErrorsOnce(t *testing.T) {
	var diagnostics bytes.Buffer
	err := executeApplication(
		context.Background(),
		[]string{"--agent"},
		strings.NewReader(""),
		io.Discard,
		&diagnostics,
		func(context.Context, cliOptions) (*source.Registry, error) {
			t.Fatal("registry factory called")
			return nil, nil
		},
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
			t.Fatal("TUI runner called")
			return nil
		},
	)
	if err == nil || !strings.Contains(err.Error(), "flag needs an argument") {
		t.Fatalf("executeApplication() error = %v", err)
	}
	if got := diagnostics.String(); !strings.Contains(got, "Usage: agtlog") || strings.Contains(got, err.Error()) {
		t.Fatalf("diagnostics = %q, want usage without duplicated error", got)
	}
}

func TestExecuteApplicationRejectsUnknownThemeBeforeDiscovery(t *testing.T) {
	noColor, hadNoColor := os.LookupEnv("NO_COLOR")
	if err := os.Unsetenv("NO_COLOR"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if hadNoColor {
			_ = os.Setenv("NO_COLOR", noColor)
		}
	})
	called := false
	err := executeApplication(
		context.Background(),
		[]string{"--theme", "solarized"},
		strings.NewReader(""),
		io.Discard,
		io.Discard,
		func(context.Context, cliOptions) (*source.Registry, error) {
			called = true
			return nil, nil
		},
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error { return nil },
	)
	if err == nil || !strings.Contains(err.Error(), "unknown theme") || called {
		t.Fatalf("executeApplication() error = %v, factory called = %v", err, called)
	}
}

func TestExecuteApplicationPassesOptionsToRegistryFactory(t *testing.T) {
	type contextKey string
	appCtx := context.WithValue(context.Background(), contextKey("request"), "application")
	var receivedCtx context.Context
	var receivedOptions cliOptions
	factory := func(ctx context.Context, options cliOptions) (*source.Registry, error) {
		receivedCtx = ctx
		receivedOptions = options
		return source.NewRegistry(nil, source.Options{}), nil
	}
	runnerCalled := false
	runner := func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
		runnerCalled = true
		return nil
	}
	claudeHome := t.TempDir()
	codexHome := t.TempDir()
	t.Setenv("AGTLOG_CLAUDE_DIRS", "")
	t.Setenv("AGTLOG_CODEX_DIRS", "")

	err := executeApplication(appCtx, []string{
		"--refresh-prices", "--no-watch", "--agent", "codex",
		"--claude-dir", claudeHome, "--codex-dir", codexHome,
	}, strings.NewReader(""), io.Discard, io.Discard, factory, runner)
	if err != nil {
		t.Fatalf("executeApplication() error = %v", err)
	}
	wantOptions := cliOptions{refreshPrices: true, noWatch: true, agent: "codex", agentDirs: machinecli.AgentDirs{model.AgentClaude: {claudeHome}, model.AgentCodex: {codexHome}}}
	if receivedCtx != appCtx || !reflect.DeepEqual(receivedOptions, wantOptions) || !runnerCalled {
		t.Fatalf("factory context matches = %v, options = %#v, want %#v, runner called = %v", receivedCtx == appCtx, receivedOptions, wantOptions, runnerCalled)
	}
}

func TestExecuteApplicationStopsBeforeTUIWhenRefreshFails(t *testing.T) {
	refreshErr := errors.New("pricing refresh failed")
	var output, diagnostics bytes.Buffer

	err := executeApplication(
		context.Background(),
		[]string{"--refresh-prices"},
		strings.NewReader(""),
		&output,
		&diagnostics,
		func(_ context.Context, options cliOptions) (*source.Registry, error) {
			if !options.refreshPrices {
				t.Fatal("registry factory did not receive refresh option")
			}
			return nil, refreshErr
		},
		func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
			t.Fatal("TUI runner called after refresh failure")
			return nil
		},
	)
	if !errors.Is(err, refreshErr) {
		t.Fatalf("executeApplication() error = %v, want %v", err, refreshErr)
	}
	if output.Len() != 0 || diagnostics.Len() != 0 {
		t.Fatalf("stdout = %q, diagnostics = %q, want no pre-main output", output.String(), diagnostics.String())
	}
}

func TestExecuteApplicationPassesSelectedThemeToTUI(t *testing.T) {
	noColor, hadNoColor := os.LookupEnv("NO_COLOR")
	if err := os.Unsetenv("NO_COLOR"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if hadNoColor {
			_ = os.Setenv("NO_COLOR", noColor)
		}
	})
	factory := func(context.Context, cliOptions) (*source.Registry, error) {
		return source.NewRegistry(nil, source.Options{}), nil
	}
	runner := func(_ context.Context, _ io.Reader, _ io.Writer, initial tui.Model, _ <-chan source.SessionUpdate) error {
		if nord := "48;2;46;52;64"; !strings.Contains(initial.View().Content, nord) {
			t.Fatalf("the TUI does not use the background of nord, %s:\n%q", nord, initial.View().Content)
		}
		return nil
	}

	if err := executeApplication(context.Background(), []string{"--no-watch", "--theme", "nord"}, strings.NewReader(""), io.Discard, io.Discard, factory, runner); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteTUIDiscoversAfterStartingWithoutWatch(t *testing.T) {
	session := &model.Session{ID: "session-a", Agent: model.AgentClaude, Project: "starship", Title: "Plan the launch"}
	rootsCalls := 0
	registry := source.NewRegistry([]source.Source{staticSource{session: session, rootsCalls: &rootsCalls}}, source.Options{Workers: 1})
	rootsCalls = 0
	called := false
	runner := func(_ context.Context, _ io.Reader, _ io.Writer, initial tui.Model, updates <-chan source.SessionUpdate) error {
		called = true
		if updates == nil {
			t.Fatal("static launch received no discovery update channel")
		}
		if !initial.DiscoveryInFlight() || strings.Contains(initial.View().Content, "Plan the launch") || !strings.Contains(initial.View().Content, "Loading sessions") {
			t.Fatalf("initial view was not a loading frame:\n%s", initial.View().Content)
		}
		select {
		case update := <-updates:
			updated, _ := initial.Update(update)
			initial = updated.(tui.Model)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for discovery")
		}
		if initial.DiscoveryInFlight() || !strings.Contains(initial.View().Content, "Plan the launch") {
			t.Fatalf("discovered session did not settle the model:\n%s", initial.View().Content)
		}
		return nil
	}

	if err := executeTUI(context.Background(), cliOptions{noWatch: true}, strings.NewReader(""), io.Discard, registry, runner); err != nil {
		t.Fatalf("executeTUI() error = %v", err)
	}
	if !called {
		t.Fatal("runner was not called")
	}
	if rootsCalls != 0 {
		t.Fatalf("--no-watch called source Roots %d times after registry construction", rootsCalls)
	}
}

func TestExecuteTUIWatchedRootCountUsesFilteredRegistryRoots(t *testing.T) {
	db := filepath.Join(t.TempDir(), "store.db")
	if err := os.WriteFile(db, nil, 0600); err != nil {
		t.Fatal(err)
	}
	claudeRoot := filepath.Join(t.TempDir(), "claude-projects")
	codexRoot := filepath.Join(t.TempDir(), "codex-sessions")
	for _, root := range []string{claudeRoot, codexRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name    string
		sources []source.Source
		want    string
	}{
		{
			name:    "database file root",
			sources: []source.Source{staticSource{session: &model.Session{ID: "one", Agent: "database"}, roots: []string{db}}},
			want:    "on, watching 1 folder",
		},
		{
			name: "all configured roots",
			sources: []source.Source{
				staticSource{session: &model.Session{ID: "claude-session", Agent: model.AgentClaude}, roots: []string{claudeRoot}},
				staticSource{session: &model.Session{ID: "codex-session", Agent: model.AgentCodex}, roots: []string{codexRoot}},
			},
			want: "on, watching 2 folders",
		},
		{
			name: "Claude filter excludes Codex root",
			sources: []source.Source{
				staticSource{session: &model.Session{ID: "claude-session", Agent: model.AgentClaude}, roots: []string{claudeRoot}},
			},
			want: "on, watching 1 folder",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			registry := source.NewRegistry(test.sources, source.Options{Workers: 1})
			runner := func(_ context.Context, _ io.Reader, _ io.Writer, initial tui.Model, updates <-chan source.SessionUpdate) error {
				var m tea.Model = initial
				for m.(tui.Model).DiscoveryInFlight() {
					m, _ = m.Update(<-updates)
				}
				m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
				if !strings.Contains(m.View().Content, test.want) {
					t.Fatalf("Overview misses %q:\n%s", test.want, m.View().Content)
				}
				return nil
			}
			if err := executeTUI(context.Background(), cliOptions{}, strings.NewReader(""), io.Discard, registry, runner); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExecuteTUIQuitDoesNotWaitForInFlightParse(t *testing.T) {
	for _, noWatch := range []bool{true, false} {
		t.Run(fmt.Sprintf("no-watch-%t", noWatch), func(t *testing.T) {
			adapter := blockingParseSource{
				parseStarted: make(chan struct{}), releaseParse: make(chan struct{}), parseDone: make(chan struct{}),
			}
			registry := source.NewRegistry([]source.Source{adapter}, source.Options{Workers: 1})
			runner := func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
				select {
				case <-adapter.parseStarted:
					return nil
				case <-time.After(time.Second):
					return errors.New("parse did not start")
				}
			}
			done := make(chan error, 1)
			go func() {
				done <- executeTUI(context.Background(), cliOptions{noWatch: noWatch}, strings.NewReader(""), io.Discard, registry, runner)
			}()

			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("executeTUI() error = %v", err)
				}
			case <-time.After(time.Second):
				close(adapter.releaseParse)
				<-done
				t.Fatal("quit waited for in-flight parse")
			}
			close(adapter.releaseParse)
			select {
			case <-adapter.parseDone:
			case <-time.After(time.Second):
				t.Fatal("released parse did not exit")
			}
		})
	}
}

func TestExecuteTUIStartsWatcherBeforeSingleDiscovery(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "session.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	adapter := &reconcilingSource{
		root: root, discoveryStarted: make(chan struct{}), releaseDiscovery: make(chan struct{}),
	}
	release := func() {
		select {
		case <-adapter.releaseDiscovery:
		default:
			close(adapter.releaseDiscovery)
		}
	}
	defer release()
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{Workers: 1})
	runner := func(_ context.Context, _ io.Reader, _ io.Writer, initial tui.Model, updates <-chan source.SessionUpdate) error {
		if !initial.DiscoveryInFlight() {
			t.Fatalf("initial model was not loading:\n%s", initial.View().Content)
		}
		select {
		case <-adapter.discoveryStarted:
		case <-time.After(time.Second):
			t.Fatal("discovery did not start")
		}
		if err := os.WriteFile(filepath.Join(root, "watched.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		release()
		discoveryComplete, watcherUpdate := false, false
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		for !discoveryComplete || !watcherUpdate {
			select {
			case update, ok := <-updates:
				if !ok {
					t.Fatal("updates closed before discovery and watcher results arrived")
				}
				discoveryComplete = discoveryComplete || update.DiscoveryComplete
				for _, session := range update.Sessions {
					watcherUpdate = watcherUpdate || session.Title == "Watched"
				}
				updated, _ := initial.Update(update)
				initial = updated.(tui.Model)
			case <-deadline.C:
				t.Fatal("timed out waiting for discovery and watcher update")
			}
		}
		if !strings.Contains(initial.View().Content, "Initial") || !strings.Contains(initial.View().Content, "Watched") {
			t.Fatalf("discovery and watcher result =\n%s", initial.View().Content)
		}
		return nil
	}

	if err := executeTUI(context.Background(), cliOptions{}, strings.NewReader(""), io.Discard, registry, runner); err != nil {
		t.Fatalf("executeTUI() error = %v", err)
	}
	if adapter.discovers != 1 {
		t.Fatalf("Discover() calls = %d, want 1", adapter.discovers)
	}
}

func TestExecuteTUINonTerminalWaitsForDiscovery(t *testing.T) {
	session := &model.Session{ID: "session-a", Agent: model.AgentClaude, Title: "Plan the launch"}
	registry := source.NewRegistry([]source.Source{staticSource{session: session}}, source.Options{Workers: 1})
	var output bytes.Buffer

	if err := executeTUI(context.Background(), cliOptions{noWatch: true}, strings.NewReader(""), &output, registry, runBubbleTea); err != nil {
		t.Fatalf("executeTUI() error = %v", err)
	}
	if !strings.Contains(output.String(), "Plan the launch") || strings.Contains(output.String(), "Loading sessions") {
		t.Fatalf("non-terminal output did not wait for discovery:\n%s", output.String())
	}
}

func staticModel(t *testing.T, sessions []*model.Session) tui.Model {
	t.Helper()
	theme, err := tui.ResolveTheme("default")
	if err != nil {
		t.Fatal(err)
	}
	return tui.NewModelWithContextAndTheme(t.Context(), sessions, nil, theme)
}

func TestBubbleTeaRunnerDegradesToStaticFrameOffTerminal(t *testing.T) {
	session := &model.Session{ID: "session-a", Agent: model.AgentClaude, Title: "Plan the launch"}
	initial := staticModel(t, []*model.Session{session})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var output bytes.Buffer

	if err := runBubbleTea(ctx, strings.NewReader(""), &output, initial, nil); err != nil {
		t.Fatalf("runBubbleTea() error = %v", err)
	}
	if !strings.Contains(output.String(), "Plan the launch") || strings.Contains(output.String(), "\x1b[?1049h") {
		t.Fatalf("non-terminal output = %q", output.String())
	}
}

func TestListQueryMatchesLikeTheTUIFilter(t *testing.T) {
	tests := []struct {
		project, title, shown, query string
		want                         bool
	}{
		{project: "harbor", title: "Plan\troute", shown: "Plan route", query: "plan route", want: true},
		{project: "harbor", title: "\x1b[31mMap\x1b[0m craters", shown: "Map craters", query: "[31m", want: false},
		{project: strings.Repeat("a", 96) + "-zeta", title: "Chart tides", shown: "Chart tides", query: "zeta", want: true},
	}
	for _, test := range tests {
		t.Run(test.query, func(t *testing.T) {
			session := &model.Session{ID: "session-a", Agent: model.AgentClaude, Project: test.project, Title: test.title}
			registry := source.NewRegistry([]source.Source{staticSource{session: session}}, source.Options{Workers: 1})
			var output bytes.Buffer
			if err := run(context.Background(), []string{"list", "--query", test.query}, &output, registry); err != nil {
				t.Fatal(err)
			}
			var response machinecli.ListResponse
			if err := json.Unmarshal(output.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			cliMatched := len(response.Sessions) == 1

			var m tea.Model = staticModel(t, []*model.Session{session})
			m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
			// Above the first row stand the column titles, then the filter.
			for _, key := range []tea.KeyPressMsg{{Code: tea.KeyUp}, {Code: tea.KeyUp}, {Code: tea.KeyExtended, Text: test.query}} {
				m, _ = m.Update(key)
			}
			view := ansi.Strip(m.View().Content)
			tuiMatched := strings.Contains(view, test.shown)
			if !strings.Contains(view, "filter "+test.query) {
				t.Fatalf("the filter did not get the query:\n%s", view)
			}

			if cliMatched != test.want || tuiMatched != test.want {
				t.Fatalf("list --query %q matched = %t, TUI filter matched = %t, want %t", test.query, cliMatched, tuiMatched, test.want)
			}
		})
	}
}

func TestBubbleTeaRunnerPrintsEverySessionOffTerminal(t *testing.T) {
	sessions := make([]*model.Session, 20)
	for index := range sessions {
		sessions[index] = &model.Session{ID: fmt.Sprintf("session-%02d", index), Agent: model.AgentClaude, Title: fmt.Sprintf("Survey %02d", index)}
	}
	var output bytes.Buffer
	if err := runBubbleTea(context.Background(), strings.NewReader(""), &output, staticModel(t, sessions), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Survey 00") || !strings.Contains(output.String(), "Survey 19") {
		t.Fatalf("static output omitted sessions:\n%s", output.String())
	}
}

type quittingTeaModel struct{ tui.Model }

func (quittingTeaModel) Init() tea.Cmd { return tea.Quit }

func TestInteractiveProgramEnablesMouseCellMotion(t *testing.T) {
	var output bytes.Buffer
	program := newBubbleTeaProgram(context.Background(), nil, &output, quittingTeaModel{staticModel(t, nil)})
	if _, err := program.Run(); err != nil {
		t.Fatal(err)
	}
	for _, sequences := range [][2]string{
		{"\x1b[?1002h", "\x1b[?1002l"},
		{"\x1b[?1006h", "\x1b[?1006l"},
	} {
		enabledAt := strings.Index(output.String(), sequences[0])
		disabledAt := strings.Index(output.String(), sequences[1])
		if enabledAt < 0 || disabledAt <= enabledAt {
			t.Fatalf("interactive output %q does not balance mouse sequences %q", output.String(), sequences)
		}
	}
	if strings.Contains(output.String(), "\x1b[?1003h") {
		t.Fatalf("interactive output %q enabled all-motion mouse reporting", output.String())
	}
}

func TestExecuteWritesInvalidFlagUsageOnlyToDiagnostics(t *testing.T) {
	var output, diagnostics bytes.Buffer
	err := executeWithDiagnostics(context.Background(), []string{"--definitely-unknown"}, &output, &diagnostics, func(context.Context, cliOptions) (*source.Registry, error) {
		return source.NewRegistry(nil, source.Options{}), nil
	})
	if err == nil {
		t.Fatal("executeWithDiagnostics() error = nil, want invalid flag")
	}
	if output.Len() != 0 || !strings.Contains(diagnostics.String(), "Usage: agtlog") {
		t.Fatalf("stdout = %q, diagnostics = %q", output.String(), diagnostics.String())
	}
}

func TestExecuteRejectsOfflineRefreshOnlyOnDiagnostics(t *testing.T) {
	var output, diagnostics bytes.Buffer
	called := false
	err := executeWithDiagnostics(context.Background(), []string{"--offline", "--refresh-prices"}, &output, &diagnostics, func(context.Context, cliOptions) (*source.Registry, error) {
		called = true
		return nil, errors.New("registry factory called")
	})
	if err == nil || !strings.Contains(err.Error(), "--offline") || !strings.Contains(err.Error(), "--refresh-prices") {
		t.Fatalf("executeWithDiagnostics() error = %v, want incompatible flags", err)
	}
	if called {
		t.Fatal("registry factory called for incompatible flags")
	}
	if output.Len() != 0 || !strings.Contains(diagnostics.String(), "Usage: agtlog") {
		t.Fatalf("stdout = %q, diagnostics = %q", output.String(), diagnostics.String())
	}
}

func TestLogSymlinkDoesNotMakeUserHomeAnAgentHome(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	config, logs := filepath.Join(home, "agent"), filepath.Join(home, "rollouts")
	for _, dir := range []string{config, logs} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(logs, filepath.Join(config, "sessions")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", config)
	for _, tc := range []struct {
		where string
		want  bool
	}{{home, true}, {config, false}, {logs, false}} {
		t.Setenv("XDG_CACHE_HOME", tc.where)
		r, err := defaultRegistry(t.Context(), cliOptions{agent: "codex", offline: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Discover(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(tc.where, "agtlog")); (err == nil) != tc.want {
			t.Errorf("cache under %s: stat err %v, want created=%t", tc.where, err, tc.want)
		}
	}
}
