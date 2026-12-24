package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

func testParser() Parser {
	cacheRead := 0.5
	return NewParser(cost.NewCalculator(cost.Table{
		"gpt-5.6": {Input: 2, Output: 3, CacheRead: &cacheRead},
		"gpt-5.4": {Input: 1, Output: 1, CacheRead: &cacheRead},
		"gpt-5":   {Input: 1, Output: 1, CacheRead: &cacheRead},
	}), "gpt-5")
}

func tieredTestParser() Parser {
	return NewParser(cost.NewCalculator(cost.Table{
		"gpt-5.6": {Input: 1, Output: 3, Tiers: []cost.PriceTier{{Threshold: 272_000, Input: 2}}},
	}), "gpt-5")
}

func parseTieredSession(t *testing.T, events ...string) *model.Session {
	t.Helper()
	lines := append([]string{
		`{"timestamp":"2026-01-02T03:04:05Z","type":"turn_context","payload":{"model":"gpt-5.6"}}`,
	}, events...)
	path := filepath.Join(t.TempDir(), "rollout-tiered.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := tieredTestParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	return session
}

// assertLumpedAggregate checks the ledger, not the breakdown: at the base card,
// one 300,000-token aggregate and two clean 150,000-token requests produce the
// same buckets.
func assertLumpedAggregate(t *testing.T, session *model.Session) {
	t.Helper()
	want := []model.RequestUsage{{
		Offset: -1,
		Usage:  model.Usage{Model: "gpt-5.6", InputTokens: 300_000, InputIncludesCacheRead: true},
		USD:    300_000,
	}}
	if !reflect.DeepEqual(session.Requests, want) {
		t.Fatalf("Parse().Requests = %#v, want one base-card aggregate %#v", session.Requests, want)
	}
}

// assertCleanRequests is the converse of assertLumpedAggregate. Offsets depend
// on line lengths, so it checks only that each entry is a real request.
func assertCleanRequests(t *testing.T, session *model.Session, want ...model.Usage) {
	t.Helper()
	got := make([]model.Usage, len(session.Requests))
	for index, request := range session.Requests {
		if request.Offset < 0 {
			t.Fatalf("Parse().Requests[%d] = %#v, want a real request", index, request)
		}
		got[index] = request.Usage
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Parse() request usages = %#v, want clean requests %#v", got, want)
	}
}

// usageByModel totals the ledger per model, in the order of each model's first entry.
func usageByModel(session *model.Session) []model.Usage {
	var totals []model.Usage
	for _, request := range session.Requests {
		index := slices.IndexFunc(totals, func(total model.Usage) bool { return total.Model == request.Usage.Model })
		if index < 0 {
			totals = append(totals, request.Usage)
			continue
		}
		totals[index] = totals[index].Add(request.Usage)
		totals[index].Model = request.Usage.Model
	}
	return totals
}

func TestParseContextStopsForCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := testParser().ParseContext(ctx, fixture("rollout-session-main.jsonl")); !errors.Is(err, context.Canceled) {
		t.Fatalf("ParseContext() error = %v, want context canceled", err)
	}
}

func TestLoadEventsPopulatesCodexRecordRef(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-raw.jsonl")
	token := "gAAAA" + strings.Repeat("A", 70)
	line := `{"timestamp":"2026-01-02T03:04:05Z","type":"event_msg","payload":{"type":"user_message","message":` + strconv.Quote("Inspect "+token+strings.Repeat(" route", 900)) + `}}`
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 {
		t.Fatalf("LoadEvents().Events = %#v, want one", session.Events)
	}
	want := model.RecordRef{Path: path, Length: int64(len(line)), Digest: sha256.Sum256([]byte(line))}
	if got := session.Events[0].RecordRef; got != want {
		t.Fatalf("Event.RecordRef = %#v, want %#v", got, want)
	}
}

func TestLoadEventsPreservesFullCodexMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-long-message.jsonl")
	text := "first-" + strings.Repeat("x", 5_000) + "-last"
	line := `{"timestamp":"2026-01-02T03:04:05Z","type":"event_msg","payload":{"type":"agent_message","message":` + strconv.Quote(text) + `}}`
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Text != text {
		t.Fatalf("LoadEvents().Events[0].Text has %d runes, want %d", len([]rune(session.Events[0].Text)), len([]rune(text)))
	}
}

func TestLoadEventsAttachesTokenCountUsageToAssistantTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-usage.jsonl")
	lines := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.6-sol"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"user_message","message":"Chart the route"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"agent_message","message":"Route ready"}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":45000,"cached_input_tokens":37000,"output_tokens":4000,"reasoning_output_tokens":1000,"total_tokens":49000},"last_token_usage":{"input_tokens":45000,"cached_input_tokens":37000,"output_tokens":4000,"reasoning_output_tokens":1000,"total_tokens":49000}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	var withUsage []int
	for index, event := range session.Events {
		if event.Usage != nil {
			withUsage = append(withUsage, index)
		}
	}
	// Codex counts reasoning inside output_tokens, so reasoning adds nothing to the flow.
	if len(withUsage) != 1 || session.Events[withUsage[0]].Kind != model.EventAssistantText {
		t.Fatalf("events carrying usage = %v, want the single assistant reply", withUsage)
	}
	usage := session.Events[withUsage[0]].Usage
	if usage.PromptTokens() != 45_000 || usage.FlowTokens() != 12_000 {
		t.Fatalf("attached usage prompt=%d flow=%d, want 45000 and 12000", usage.PromptTokens(), usage.FlowTokens())
	}
}

func TestLoadNodeEventsDoesNotOpenSeparateDescendants(t *testing.T) {
	rootPath := filepath.Join(t.TempDir(), "rollout-root.jsonl")
	line := `{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"agent_message","message":"Root readable"}}` + "\n"
	if err := os.WriteFile(rootPath, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	brokenChild := filepath.Join(t.TempDir(), "rollout-child.jsonl")
	if err := os.Mkdir(brokenChild, 0o700); err != nil {
		t.Fatal(err)
	}
	root := &model.Session{Path: rootPath, Agent: model.AgentCodex, Subagents: []*model.Session{{Path: brokenChild, Agent: model.AgentCodex}}}
	parser := testParser()
	if err := parser.LoadNodeEvents(context.Background(), root); err != nil || len(root.Events) != 1 {
		t.Fatalf("LoadNodeEvents() events = %#v, error = %v", root.Events, err)
	}
	if err := parser.LoadEvents(context.Background(), root); err == nil {
		t.Fatal("LoadEvents() succeeded despite unreadable descendant")
	}
}

func parsePlaceholderScout(t *testing.T) (root, scout *model.Session) {
	t.Helper()
	rootPath := filepath.Join(t.TempDir(), "rollout-thread-root.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:00Z","type":"session_meta","payload":{"id":"thread-root","cwd":"/workspace/starship"}}`,
		`{"timestamp":"2026-01-02T03:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"Chart the ridge"}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"event_msg","payload":{"type":"agent_message","message":"Sending a scout"}}`,
		`{"timestamp":"2026-01-02T03:00:03Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"thread-scout","agent_path":"/root/scout","kind":"started"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rootPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := testParser().ParseContext(t.Context(), rootPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(root.Subagents) != 1 || root.Subagents[0].Path != rootPath+"#scout" {
		t.Fatalf("subagents = %#v, want one placeholder without a sidecar", root.Subagents)
	}
	return root, root.Subagents[0]
}

func TestLoadEventsReadsNothingForPlaceholderSubagent(t *testing.T) {
	_, scout := parsePlaceholderScout(t)
	parser := testParser()
	for name, load := range map[string]func(context.Context, *model.Session) error{
		"LoadNodeEvents": parser.LoadNodeEvents,
		"LoadEvents":     parser.LoadEvents,
	} {
		if err := load(context.Background(), scout); err != nil || len(scout.Events) != 0 {
			t.Fatalf("%s() events = %#v, error = %v; want no events from the parent file", name, scout.Events, err)
		}
	}
}

func TestLoadEventsReadsSidecarBelowPlaceholderSubagent(t *testing.T) {
	root, scout := parsePlaceholderScout(t)
	mapperPath := filepath.Join(t.TempDir(), "rollout-#1-thread-mapper.jsonl")
	content := `{"timestamp":"2026-01-02T03:00:04Z","type":"event_msg","payload":{"type":"agent_message","message":"Ridge mapped"}}` + "\n"
	if err := os.WriteFile(mapperPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	mapper := &model.Session{ID: "thread-mapper", Title: "mapper", Agent: model.AgentCodex, Path: mapperPath, AgentPath: "/root/scout/mapper"}
	scout.Subagents = append(scout.Subagents, mapper)

	if err := testParser().LoadEvents(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if len(mapper.Events) != 1 || mapper.Events[0].Text != "Ridge mapped" {
		t.Fatalf("mapper events = %#v, want its own sidecar timeline", mapper.Events)
	}
}

func TestParseLinksSidecarOnlyAtThreadIDBoundary(t *testing.T) {
	dir := t.TempDir()
	rootPath := filepath.Join(dir, "rollout-2026-01-02T03-00-00-thread-root.jsonl")
	decoyPath := filepath.Join(dir, "rollout-2026-01-02T03-00-00-0c1e7f3a.jsonl")
	sidecarPath := filepath.Join(dir, "rollout-2026-01-02T03-00-01-7f3a.jsonl")
	root := `{"timestamp":"2026-01-02T03:00:01Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"7f3a","agent_path":"/root/scout","kind":"started"}}` + "\n"
	for path, content := range map[string]string{rootPath: root, decoyPath: "", sidecarPath: ""} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	session, err := testParser().ParseContext(t.Context(), rootPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Subagents) != 1 {
		t.Fatalf("subagents = %d, want 1", len(session.Subagents))
	}
	if got := filepath.Base(session.Subagents[0].Path); got != filepath.Base(sidecarPath) {
		t.Fatalf("subagent rollout = %q, want %q", got, filepath.Base(sidecarPath))
	}
}

func TestLoadEventsPricesUsageFromStringSummaryTurnContextModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-string-summary.jsonl")
	lines := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"summary":"auto","model":"gpt-5.6-sol"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"agent_message","message":"Route ready"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"total_tokens":120},"last_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"total_tokens":120}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Usage == nil {
		t.Fatalf("LoadEvents().Events = %#v, want one priced assistant event", session.Events)
	}
	event := session.Events[0]
	if event.Model != "gpt-5.6-sol" || event.Usage.Model != "gpt-5.6-sol" {
		t.Fatalf("event model = %q, usage model = %q, want gpt-5.6-sol", event.Model, event.Usage.Model)
	}
	if got := event.Cost.Total(); got != 200 {
		t.Fatalf("event cost = %v, want 200 from gpt-5.6 pricing", got)
	}
	if event.PricingModel != "gpt-5.6" {
		t.Fatalf("event pricing model = %q, want gpt-5.6", event.PricingModel)
	}
}

func TestLoadEventsLeavesOwnPublishedRateExact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-exact-event.jsonl")
	lines := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.6-sol"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"agent_message","message":"Route ready"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120},"last_token_usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	parser := NewParser(cost.NewCalculator(cost.Table{
		"gpt-5.6-sol": {Input: 2, Output: 3},
	}), "gpt-5")
	session, err := parser.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := parser.LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].CostEstimated {
		t.Fatalf("LoadEvents().Events = %#v, want one exactly priced event", session.Events)
	}
}

func TestLoadEventsKeepsSubagentTurnContextModel(t *testing.T) {
	dir := t.TempDir()
	rootPath := filepath.Join(dir, "rollout-thread-root.jsonl")
	childPath := filepath.Join(dir, "rollout-thread-scout.jsonl")
	if err := os.WriteFile(rootPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	childLines := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.6-sol"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"inter_agent_communication_metadata","payload":{"trigger_turn":true}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"agent_message","message":"Survey ready"}}`,
		`{"timestamp":"2026-01-02T03:04:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120},"last_token_usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(childPath, []byte(childLines), 0o600); err != nil {
		t.Fatal(err)
	}
	child, err := testParser().ParseContext(t.Context(), childPath)
	if err != nil {
		t.Fatalf("Parse(child) error = %v", err)
	}
	session := &model.Session{
		Path: rootPath, Agent: model.AgentCodex, Subagents: []*model.Session{child},
	}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(child.Events) != 1 || child.Events[0].Usage == nil {
		t.Fatalf("subagent events = %#v, want one assistant event with usage", child.Events)
	}
	event := child.Events[0]
	if event.Model != "gpt-5.6-sol" || event.Usage.Model != "gpt-5.6-sol" {
		t.Fatalf("subagent event model = %q, usage model = %q, want gpt-5.6-sol", event.Model, event.Usage.Model)
	}
}

func TestLoadEventsSuppressesDuplicateTokenCountFromLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-duplicate-usage.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"agent_message","message":"First route"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"agent_message","message":"Mirrored route"}}`,
		`{"timestamp":"2026-01-02T03:04:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	var rows, input int64
	for _, event := range session.Events {
		if event.Usage != nil {
			rows++
			input += event.Usage.InputTokens
		}
	}
	if rows != 1 || input != 10 {
		t.Fatalf("usage rows = %d with %d input tokens, want one ledger-selected row with 10", rows, input)
	}
}

func TestLoadEventsStopsAtParsedSourceSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-growing.jsonl")
	snapshot := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"agent_message","message":"Snapshot reply"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	growth := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"agent_message","message":"Later reply"}}`,
		`{"timestamp":"2026-01-02T03:04:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":20},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(growth); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Text != "Snapshot reply" {
		t.Fatalf("LoadEvents().Events = %#v, want only the parsed snapshot", session.Events)
	}
}

func TestLoadEventsRendersUsageWithoutEligibleTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-unattributed.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"user_message","message":"Map the pass"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	var usageEvents []model.Event
	for _, event := range session.Events {
		if event.Usage != nil {
			usageEvents = append(usageEvents, event)
		}
	}
	if len(usageEvents) != 1 || usageEvents[0].Kind != model.EventKind("usage") ||
		usageEvents[0].Usage.InputTokens != 10 || usageEvents[0].Cost.Total() != session.Cost.USD {
		t.Fatalf("usage events = %#v, want one reconciling unattributed row", usageEvents)
	}
}

func TestLoadEventsNeverAttributesUsageToCompaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-compact-usage.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		codexCompactedRecord,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 2 || session.Events[0].Kind != model.EventCompact || session.Events[0].Usage != nil ||
		session.Events[1].Kind != model.EventUsage || session.Events[1].Usage == nil {
		t.Fatalf("LoadEvents().Events = %#v, want unpriced compaction followed by usage row", session.Events)
	}
}

func TestLoadEventsNeverAttributesUsageToSubagent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-subagent-usage.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"thread-scout","agent_path":"/root/scout","kind":"started"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}

	if len(session.Events) != 2 || session.Events[0].Kind != model.EventSubagent || session.Events[0].Usage != nil ||
		session.Events[1].Kind != model.EventUsage || session.Events[1].Usage == nil {
		t.Fatalf("LoadEvents().Events = %#v, want unpriced subagent and explicit usage row", session.Events)
	}
}

func TestLoadEventsNeverAttributesUsageToToolResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-tool-result-usage.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-route","output":"route data"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"Route ready"}]}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 2 || session.Events[0].Kind != model.EventToolResult ||
		session.Events[0].Usage != nil || session.Events[1].Kind != model.EventAssistantText ||
		session.Events[1].Usage == nil {
		t.Fatalf("LoadEvents().Events = %#v, want usage only on model output", session.Events)
	}
}

func TestLoadEventsIgnoresParentInjectedSystemUsageTarget(t *testing.T) {
	dir := t.TempDir()
	rootPath := filepath.Join(dir, "rollout-thread-root.jsonl")
	childPath := filepath.Join(dir, "rollout-thread-scout.jsonl")
	rootContent := `{"timestamp":"2026-01-02T03:04:00Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_path":"/root/scout","agent_thread_id":"thread-scout","kind":"completed"}}` + "\n"
	if err := os.WriteFile(rootPath, []byte(rootContent), 0o600); err != nil {
		t.Fatal(err)
	}
	childContent := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"inter_agent_communication_metadata","payload":{"trigger_turn":true}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(childPath, []byte(childContent), 0o600); err != nil {
		t.Fatal(err)
	}
	child, err := testParser().ParseContext(t.Context(), childPath)
	if err != nil {
		t.Fatalf("Parse(child) error = %v", err)
	}
	root := &model.Session{Path: rootPath, Agent: model.AgentCodex, Subagents: []*model.Session{child}}

	if err := testParser().LoadEvents(context.Background(), root); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(child.Events) != 2 || child.Events[0].Kind != model.EventSystem || child.Events[0].Usage != nil ||
		child.Events[1].Kind != model.EventUsage || child.Events[1].Usage == nil {
		t.Fatalf("child events = %#v, want unpriced parent system row and explicit child usage", child.Events)
	}
}

func TestLoadEventsPreservesUsageAcrossPreWindowMessageDedup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-dedup-usage.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"agent_message","message":"Route ready"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"Route ready"}]}}`,
		`{"timestamp":"2026-01-02T03:04:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":25},"last_token_usage":{"input_tokens":15}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 2 || session.Events[0].Kind != model.EventAssistantText ||
		session.Events[0].Usage == nil || session.Events[0].Usage.InputTokens != 10 ||
		session.Events[1].Kind != model.EventUsage || session.Events[1].Usage == nil ||
		session.Events[1].Usage.InputTokens != 15 {
		t.Fatalf("LoadEvents().Events = %#v, want first request on deduped reply and second request orphaned", session.Events)
	}
}

func TestLoadEventsRollsBackBridgePrefixWithoutDroppingUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-thread-bridge.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"response_item","payload":{"type":"function_call","call_id":"call-shared","name":"exec","arguments":"{\"cmd\":\"survey\"}"}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:04:04Z","type":"inter_agent_communication_metadata","payload":{"trigger_turn":true}}`,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-shared","output":"survey data"}}`,
		`{"timestamp":"2026-01-02T03:04:06Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"Survey ready"}]}}`,
		`{"timestamp":"2026-01-02T03:04:07Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":25},"last_token_usage":{"input_tokens":15}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 3 || session.Events[0].Kind != model.EventUsage ||
		session.Events[0].Usage == nil || session.Events[0].Usage.InputTokens != 10 ||
		session.Events[1].Kind != model.EventToolResult || session.Events[1].Usage != nil ||
		session.Events[2].Kind != model.EventAssistantText || session.Events[2].Usage == nil ||
		session.Events[2].Usage.InputTokens != 15 {
		t.Fatalf("LoadEvents().Events = %#v, want preserved prefix usage and clean post-bridge state", session.Events)
	}
}

func TestLoadEventsLeavesUncleanPartitionUnpriced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-unclean-usage.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"agent_message","message":"First route"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"agent_message","message":"Final route"}}`,
		`{"timestamp":"2026-01-02T03:04:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":30}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Requests) != 1 || session.Requests[0].Offset != -1 || session.Requests[0].Usage.InputTokens != 30 {
		t.Fatalf("Requests = %#v, want one aggregate ledger entry", session.Requests)
	}
	if len(session.Events) != 2 || session.Events[0].Usage != nil || session.Events[1].Usage != nil {
		t.Fatalf("LoadEvents().Events = %#v, want unpriced requests without an aggregate row", session.Events)
	}
}

func TestLoadEventsRendersLedgerOffsetMissingFromSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-missing-ledger-offset.jsonl")
	content := `{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	session := &model.Session{
		Path:       path,
		Agent:      model.AgentCodex,
		SourceSize: int64(len(content)),
		UpdatedAt:  updatedAt,
		Requests: []model.RequestUsage{{
			Offset: 4096,
			Usage:  model.Usage{Model: "gpt-5.4", InputTokens: 10, InputIncludesCacheRead: true},
			USD:    10,
		}},
	}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventUsage ||
		session.Events[0].RecordRef.Path != path || session.Events[0].RecordRef.Offset != 4096 ||
		session.Events[0].Usage == nil || session.Events[0].Usage.InputTokens != 10 {
		t.Fatalf("LoadEvents().Events = %#v, want explicit row for unmatched ledger offset", session.Events)
	}
}

func TestRestoreCodexEventLengthsReleasesSpeculativeSuffix(t *testing.T) {
	session := &model.Session{Events: []model.Event{
		{Kind: model.EventUser, Text: "retained"},
		{Kind: model.EventAssistantText, Text: "discarded", Detail: &model.ToolDetail{Output: "large output"}},
	}}
	backing := session.Events

	restoreCodexEventLengths(map[*model.Session]int{session: 1})

	if len(session.Events) != 1 || cap(session.Events) != 1 {
		t.Fatalf("restored events len/cap = %d/%d, want 1/1", len(session.Events), cap(session.Events))
	}
	if backing[1].Kind != "" || backing[1].Text != "" || backing[1].Detail != nil {
		t.Fatalf("discarded backing event = %#v, want cleared", backing[1])
	}
}

func TestLoadEventsTreatsBridgeLessSidecarAsActive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-thread-scout.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"agent_message","message":"Survey ready"}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventAssistantText ||
		session.Events[0].Text != "Survey ready" || session.Events[0].Usage == nil {
		t.Fatalf("LoadEvents().Events = %#v, want active bridge-less child timeline", session.Events)
	}
}

func fixture(name string) string {
	return filepath.Join("testdata", "sessions", "2026", "01", "02", name)
}

func TestParseUsesLastCumulativeTokenCount(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), fixture("rollout-session-main.jsonl"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	want := model.Usage{
		Model:                  "gpt-5.6-sol",
		InputTokens:            250,
		OutputTokens:           30,
		CacheReadTokens:        50,
		InputIncludesCacheRead: true,
	}
	if len(usageByModel(session)) != 1 || !reflect.DeepEqual(usageByModel(session)[0], want) {
		t.Fatalf("Parse() usage by model = %#v, want %#v", usageByModel(session), want)
	}
}

func TestParseFinalizesCleanRequestLedger(t *testing.T) {
	turnContext := `{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`
	tokenCount := `{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"total_tokens":120},"last_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"total_tokens":120}}}}`
	path := filepath.Join(t.TempDir(), "rollout-ledger.jsonl")
	if err := os.WriteFile(path, []byte(turnContext+"\n"+tokenCount+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	want := []model.RequestUsage{{
		Offset: int64(len(turnContext) + 1),
		Usage: model.Usage{
			Model:                  "gpt-5.4",
			InputTokens:            100,
			OutputTokens:           20,
			CacheReadTokens:        40,
			InputIncludesCacheRead: true,
		},
		USD:  100,
		Unix: time.Date(2026, 1, 2, 3, 4, 1, 0, time.UTC).Unix(),
	}}
	if !reflect.DeepEqual(session.Requests, want) {
		t.Fatalf("Parse().Requests = %#v, want finalized ledger %#v", session.Requests, want)
	}
}

func usageRecordFixtureLines() []string {
	return []string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-nebula","cwd":"/workspace/nebula"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"user_message","message":"Chart the nebula"}}`,
		`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"agent_message","message":"Checking the star chart"}}`,
		`{"timestamp":"2026-01-02T03:04:04Z","type":"token_usage_record","payload":{"thread_id":"thread-nebula","response_id":"response-chart","usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"reasoning_output_tokens":5,"total_tokens":120}}}`,
		`{"timestamp":"2026-01-02T03:04:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"reasoning_output_tokens":5,"total_tokens":120},"last_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"reasoning_output_tokens":5,"total_tokens":120}}}}`,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"turn_context","payload":{"model":"gpt-5.6"}}`,
		`{"timestamp":"2026-01-02T03:04:06Z","type":"response_item","payload":{"type":"function_call","call_id":"call-chart","name":"exec_command","arguments":"{\"cmd\":\"echo nebula\"}"}}`,
		`{"timestamp":"2026-01-02T03:04:07Z","type":"token_usage_record","payload":{"thread_id":"thread-nebula","response_id":"response-tool","usage":{"input_tokens":200,"cached_input_tokens":80,"output_tokens":40,"reasoning_output_tokens":10,"total_tokens":240}}}`,
		`{"timestamp":"2026-01-02T03:04:07Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300,"cached_input_tokens":120,"output_tokens":60,"reasoning_output_tokens":15,"total_tokens":360},"last_token_usage":{"input_tokens":200,"cached_input_tokens":80,"output_tokens":40,"reasoning_output_tokens":10,"total_tokens":240}}}}`,
		`{"timestamp":"2026-01-02T03:04:08Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-chart","output":"nebula"}}`,
		`{"timestamp":"2026-01-02T03:04:09Z","type":"compacted","payload":{"compaction_response_id":"response-compact"}}`,
		`{"timestamp":"2026-01-02T03:04:09Z","type":"token_usage_record","payload":{"thread_id":"thread-nebula","response_id":"response-compact","usage":{"input_tokens":30,"output_tokens":5,"reasoning_output_tokens":2,"total_tokens":35}}}`,
		`{"timestamp":"2026-01-02T03:04:09Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300,"cached_input_tokens":120,"output_tokens":60,"reasoning_output_tokens":15,"total_tokens":360},"last_token_usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}}}`,
		`{"timestamp":"2026-01-02T03:04:10Z","type":"event_msg","payload":{"type":"agent_message","message":"The nebula is charted"}}`,
		`{"timestamp":"2026-01-02T03:04:11Z","type":"token_usage_record","payload":{"thread_id":"thread-nebula","response_id":"response-final","usage":{"input_tokens":40,"cached_input_tokens":10,"output_tokens":8,"reasoning_output_tokens":3,"total_tokens":48}}}`,
		`{"timestamp":"2026-01-02T03:04:12Z","type":"token_usage_record","payload":{"thread_id":"thread-comet","response_id":"response-foreign","usage":{"input_tokens":900,"output_tokens":90,"total_tokens":990}}}`,
	}
}

func TestParseBillsOwnThreadUsageRecords(t *testing.T) {
	lines := usageRecordFixtureLines()
	path := filepath.Join(t.TempDir(), "rollout-records.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	wantUsage := []model.Usage{
		{Model: "gpt-5.4", InputTokens: 100, CacheReadTokens: 40, OutputTokens: 20, InputIncludesCacheRead: true},
		{Model: "gpt-5.6", InputTokens: 270, CacheReadTokens: 90, OutputTokens: 53, InputIncludesCacheRead: true},
	}
	if !reflect.DeepEqual(usageByModel(session), wantUsage) || session.TotalUsage().TotalTokens() != 443 || session.Cost.USD != 664 {
		t.Fatalf("summary = usage %#v, tokens %d, cost %v, want %#v, 443, 664", usageByModel(session), session.TotalUsage().TotalTokens(), session.Cost.USD, wantUsage)
	}
	wantRequests := []model.RequestUsage{
		{Usage: wantUsage[0], USD: 100},
		{Usage: model.Usage{Model: "gpt-5.6", InputTokens: 200, CacheReadTokens: 80, OutputTokens: 40, InputIncludesCacheRead: true}, USD: 400},
		{Usage: model.Usage{Model: "gpt-5.6", InputTokens: 30, OutputTokens: 5, InputIncludesCacheRead: true}, USD: 75},
		{Usage: model.Usage{Model: "gpt-5.6", InputTokens: 40, CacheReadTokens: 10, OutputTokens: 8, InputIncludesCacheRead: true}, USD: 89},
	}
	for i, lineIndex := range []int{4, 8, 12, 15} {
		wantRequests[i].Offset = int64(len(strings.Join(lines[:lineIndex], "\n")) + 1)
		wantRequests[i].Unix = time.Date(2026, 1, 2, 3, 4, []int{4, 7, 9, 11}[i], 0, time.UTC).Unix()
	}
	if !reflect.DeepEqual(session.Requests, wantRequests) {
		t.Fatalf("Requests = %#v, want record offsets and usages %#v", session.Requests, wantRequests)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	wantKinds := []model.EventKind{model.EventUser, model.EventAssistantText, model.EventToolCall, model.EventToolResult, model.EventCompact, model.EventUsage, model.EventAssistantText}
	if len(session.Events) != len(wantKinds) {
		t.Fatalf("events = %#v, want kinds %v", session.Events, wantKinds)
	}
	requestIndex := 0
	for i, event := range session.Events {
		if event.Kind != wantKinds[i] {
			t.Fatalf("event %d kind = %s, want %s", i, event.Kind, wantKinds[i])
		}
		if i != 1 && i != 2 && i != 5 && i != 6 {
			if event.Usage != nil {
				t.Fatalf("event %d carries unexpected usage %#v", i, event.Usage)
			}
			continue
		}
		request := wantRequests[requestIndex]
		if event.Usage == nil || *event.Usage != request.Usage || !event.Priced || event.Cost.Total() != request.USD {
			t.Fatalf("event %d = %#v, want usage %#v and cost %v", i, event, request.Usage, request.USD)
		}
		if event.Kind == model.EventUsage {
			wantRef := model.RecordRef{Path: path, Offset: request.Offset, Length: int64(len(lines[12])), Digest: sha256.Sum256([]byte(lines[12]))}
			if event.RecordRef != wantRef || !event.Timestamp.Equal(time.Date(2026, 1, 2, 3, 4, 9, 0, time.UTC)) {
				t.Fatalf("compaction usage reference/time = %#v/%v, want %#v at 03:04:09Z", event.RecordRef, event.Timestamp, wantRef)
			}
		}
		requestIndex++
	}
}

func resumedUsageRecordFixtureLines() []string {
	lines := usageRecordFixtureLines()
	return append(lines[:4:4], lines[5:10]...)
}

func TestParseKeepsTokenCountLedgerAcrossFormatUpgrade(t *testing.T) {
	lines := resumedUsageRecordFixtureLines()
	path := filepath.Join(t.TempDir(), "rollout-upgraded.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	wantRequests := []model.RequestUsage{
		{Usage: model.Usage{Model: "gpt-5.4", InputTokens: 100, CacheReadTokens: 40, OutputTokens: 20, InputIncludesCacheRead: true}, USD: 100},
		{Usage: model.Usage{Model: "gpt-5.6", InputTokens: 200, CacheReadTokens: 80, OutputTokens: 40, InputIncludesCacheRead: true}, USD: 400},
	}
	for i, lineIndex := range []int{4, 8} {
		wantRequests[i].Offset = int64(len(strings.Join(lines[:lineIndex], "\n")) + 1)
		wantRequests[i].Unix = time.Date(2026, 1, 2, 3, 4, []int{4, 7}[i], 0, time.UTC).Unix()
	}
	if !reflect.DeepEqual(session.Requests, wantRequests) || session.TotalUsage().TotalTokens() != 360 || session.Cost.USD != 500 {
		t.Fatalf("summary = requests %#v, tokens %d, cost %v, want count ledger %#v, 360, 500", session.Requests, session.TotalUsage().TotalTokens(), session.Cost.USD, wantRequests)
	}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 3 || session.Events[0].Kind != model.EventUser || session.Events[0].Usage != nil || session.Events[1].Kind != model.EventAssistantText || session.Events[2].Kind != model.EventToolCall {
		t.Fatalf("events = %#v, want user, assistant text, tool call", session.Events)
	}
	for i, request := range wantRequests {
		event := session.Events[i+1]
		if event.Usage == nil || *event.Usage != request.Usage || !event.Priced || event.Cost.Total() != request.USD {
			t.Errorf("event %d = %#v, want count usage %#v and cost %v", i+1, event, request.Usage, request.USD)
		}
	}
}

func TestReplayedCountsDoNotBlockUsageRecordLedger(t *testing.T) {
	lines := []string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-nebula","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":20},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:05:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		strings.Replace(usageRecordFixtureLines()[4], "03:04:04", "03:05:02", 1),
	}
	path := filepath.Join(t.TempDir(), "rollout-replayed.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	wantOffset := int64(len(strings.Join(lines[:4], "\n")) + 1)
	if session.TotalUsage().TotalTokens() != 120 || len(session.Requests) != 1 || session.Requests[0].Offset != wantOffset {
		t.Fatalf("summary = tokens %d, requests %#v, want record's 120 tokens at %d", session.TotalUsage().TotalTokens(), session.Requests, wantOffset)
	}
}

func TestParseRejectsInvalidUsageRecords(t *testing.T) {
	for name, payload := range map[string]string{
		"foreign thread":     `{"thread_id":"thread-foreign","usage":{"input_tokens":99}}`,
		"missing thread":     `{"usage":{"input_tokens":99}}`,
		"missing usage":      `{"thread_id":"thread-nebula"}`,
		"null usage":         `{"thread_id":"thread-nebula","usage":null}`,
		"zero usage":         `{"thread_id":"thread-nebula","usage":{}}`,
		"negative input":     `{"thread_id":"thread-nebula","usage":{"input_tokens":-1}}`,
		"negative cache":     `{"thread_id":"thread-nebula","usage":{"cached_input_tokens":-1}}`,
		"negative output":    `{"thread_id":"thread-nebula","usage":{"output_tokens":-1}}`,
		"negative reasoning": `{"thread_id":"thread-nebula","usage":{"reasoning_output_tokens":-1}}`,
		"negative total":     `{"thread_id":"thread-nebula","usage":{"total_tokens":-1}}`,
		"cache above input":  `{"thread_id":"thread-nebula","usage":{"input_tokens":1,"cached_input_tokens":2}}`,
		"malformed usage":    `{"thread_id":"thread-nebula","usage":"unknown"}`,
		"out of range":       `{"thread_id":"thread-nebula","usage":{"input_tokens":9223372036854775808}}`,
	} {
		for _, ownRecord := range []bool{false, true} {
			t.Run(name+"/own-record-"+strconv.FormatBool(ownRecord), func(t *testing.T) {
				lines := []string{
					usageRecordFixtureLines()[0],
					usageRecordFixtureLines()[1],
					`{"timestamp":"2026-01-02T03:04:03Z","type":"token_usage_record","payload":` + payload + `}`,
				}
				wantIndex, wantInput := 3, int64(7)
				if ownRecord {
					lines = append(lines, `{"timestamp":"2026-01-02T03:04:04Z","type":"token_usage_record","payload":{"thread_id":"thread-nebula","usage":{"input_tokens":10}}}`)
					wantInput = 10
				}
				lines = append(lines, segmentTokenLine("04:05", &tokenUsage{InputTokens: 7}, &tokenUsage{InputTokens: 7}))
				path := filepath.Join(t.TempDir(), "rollout-invalid.jsonl")
				if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				session, err := testParser().ParseContext(t.Context(), path)
				if err != nil {
					t.Fatal(err)
				}
				wantOffset := int64(len(strings.Join(lines[:wantIndex], "\n")) + 1)
				if len(session.Requests) != 1 || session.Requests[0].Offset != wantOffset || session.TotalUsage().InputTokens != wantInput {
					t.Fatalf("requests = %#v, want only %d tokens at %d", session.Requests, wantInput, wantOffset)
				}
			})
		}
	}
}

func TestParseIgnoresUsageShapesOutsideTokenUsageRecords(t *testing.T) {
	for name, record := range map[string]struct {
		line      string
		messages  int
		toolCalls int
	}{
		"user message": {
			line:     `{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"usage":"other-format","thread_id":{},"type":"user_message","message":"Chart the moon"}}`,
			messages: 1,
		},
		"tool call": {
			line:      `{"timestamp":"2026-01-02T03:04:02Z","type":"response_item","payload":{"usage":"other-format","thread_id":{},"type":"function_call","name":"exec_command","call_id":"call-moon","arguments":"{}"}}`,
			toolCalls: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			lines := append(usageRecordFixtureLines()[:2:2], record.line)
			path := filepath.Join(t.TempDir(), "rollout-other-usage.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session, err := testParser().ParseContext(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			wantUpdated := time.Date(2026, 1, 2, 3, 4, 2, 0, time.UTC)
			if !session.UpdatedAt.Equal(wantUpdated) || session.Messages != record.messages || session.ToolCalls != record.toolCalls {
				t.Fatalf("summary = updated %v, messages %d, tools %d; want %v, %d, %d", session.UpdatedAt, session.Messages, session.ToolCalls, wantUpdated, record.messages, record.toolCalls)
			}
		})
	}
}

func TestLoadEventsIgnoresRejectedUsageRecords(t *testing.T) {
	for _, ownRecord := range []bool{false, true} {
		t.Run("own-record-"+strconv.FormatBool(ownRecord), func(t *testing.T) {
			fixtureLines := usageRecordFixtureLines()
			lines := append(fixtureLines[:2:2], fixtureLines[3], fixtureLines[16],
				`{"type":"token_usage_record","payload":{"thread_id":"thread-nebula","usage":{"input_tokens":-1}}}`,
				`{"type":"token_usage_record","payload":{"thread_id":"thread-nebula","usage":{}}}`,
			)
			if ownRecord {
				lines = append(lines, fixtureLines[4])
			}
			lines = append(lines, fixtureLines[5])
			path := filepath.Join(t.TempDir(), "rollout-rejected-records.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session, err := testParser().ParseContext(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			if err := testParser().LoadEvents(context.Background(), session); err != nil {
				t.Fatal(err)
			}
			if len(session.Events) != 1 || session.Events[0].Kind != model.EventAssistantText || session.Events[0].Usage == nil || session.Events[0].Usage.InputTokens != 100 {
				t.Fatalf("events = %#v, want only the assistant with 100 input tokens", session.Events)
			}
		})
	}
}

func TestParseRejectsUsageRecordOverflow(t *testing.T) {
	for name, first := range map[string]tokenUsage{
		"input":     {InputTokens: math.MaxInt64},
		"cache":     {InputTokens: math.MaxInt64, CachedInputTokens: math.MaxInt64},
		"output":    {OutputTokens: math.MaxInt64},
		"reasoning": {ReasoningOutputTokens: math.MaxInt64},
		"total":     {TotalTokens: math.MaxInt64},
	} {
		t.Run(name, func(t *testing.T) {
			rejected := first
			rejected.InputTokens = 9
			rejected.CachedInputTokens = 0
			if first.InputTokens > 0 {
				rejected.InputTokens = 1
			}
			accepted := tokenUsage{OutputTokens: 2}
			if first.OutputTokens > 0 {
				accepted = tokenUsage{InputTokens: 2}
			}
			lines := []string{usageRecordFixtureLines()[0], usageRecordFixtureLines()[1]}
			for i, usage := range []tokenUsage{first, rejected, accepted} {
				encoded, err := json.Marshal(usage)
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, `{"type":"token_usage_record","payload":{"thread_id":"thread-nebula","usage":`+string(encoded)+`}}`)
				if i == 0 {
					lines = append(lines, `{"type":"turn_context","payload":{"model":"gpt-5.6"}}`)
				}
			}
			path := filepath.Join(t.TempDir(), "rollout-overflow.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session, err := testParser().ParseContext(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			assertCleanRequests(t, session, codexUsage("gpt-5.4", first), codexUsage("gpt-5.6", accepted))
		})
	}
}

func TestSummaryAccumulatorFinishRebuildsDerivedSlices(t *testing.T) {
	lines := []string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":30},"last_token_usage":{"input_tokens":20}}}}`,
	}
	path := filepath.Join(t.TempDir(), "rollout-repeated-finish.jsonl")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	accumulator := newSummaryAccumulator(testParser(), path, "")
	offset := int64(0)
	for _, line := range lines[:2] {
		accumulator.ingest([]byte(line), offset)
		offset += int64(len(line) + 1)
	}
	partial, err := accumulator.finish(context.Background(), offset)
	if err != nil {
		t.Fatalf("first finish() error = %v", err)
	}
	if len(usageByModel(partial)) != 1 || usageByModel(partial)[0].InputTokens != 10 || len(partial.Requests) != 1 {
		t.Fatalf("first finish() = usage %#v, requests %#v", usageByModel(partial), partial.Requests)
	}

	accumulator.ingest([]byte(lines[2]), offset)
	final, err := accumulator.finish(context.Background(), int64(len(content)))
	if err != nil {
		t.Fatalf("second finish() error = %v", err)
	}
	full, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if !reflect.DeepEqual(final, full) {
		t.Fatalf("second finish() differs from full parse:\n got %#v\nwant %#v", final, full)
	}
	if len(usageByModel(partial)) != 1 || usageByModel(partial)[0].InputTokens != 10 || len(partial.Requests) != 1 {
		t.Fatalf("second finish() mutated first result = usage %#v, requests %#v", usageByModel(partial), partial.Requests)
	}
}

func TestResumableParseMatchesFullParseAcrossAppendedChunks(t *testing.T) {
	type parityCase struct {
		name    string
		content []byte
	}
	var cases []parityCase
	err := filepath.Walk("testdata", func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !info.IsDir() && filepath.Ext(path) == ".jsonl" {
			content, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			cases = append(cases, parityCase{name: "fixture/" + filepath.ToSlash(path), content: content})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cases = append(cases,
		parityCase{name: "generated/usage-records", content: []byte(strings.Join(usageRecordFixtureLines(), "\n") + "\n")},
		parityCase{name: "generated/resumed-usage-records", content: []byte(strings.Join(resumedUsageRecordFixtureLines(), "\n") + "\n")},
		parityCase{name: "generated/paginated-subagent", content: []byte(strings.Join(paginatedSubagentFixtureLines(), "\n") + "\n")},
		parityCase{name: "generated/crlf-unicode", content: []byte(strings.Join([]string{
			`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-unicode","cwd":"/workspace/nebula"}}`,
			`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
			`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"user_message","message":"星雲を調べる 🔭"}}`,
			`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		}, "\r\n") + "\r\n")},
		parityCase{name: "generated/clean-multiple-models-wrapped", content: []byte(strings.Join([]string{
			`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-root","cwd":"/workspace/nebula"}}`,
			`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
			`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"Map the nebula"}]}}}`,
			`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","content":[{"type":"text","text":"Mapped"}]}}}`,
			`{"timestamp":"2026-01-02T03:04:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
			`{"timestamp":"2026-01-02T03:04:05Z","type":"turn_context","payload":{"model":"gpt-5.6"}}`,
			`{"timestamp":"2026-01-02T03:04:06Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":30},"last_token_usage":{"input_tokens":20}}}}`,
		}, "\n") + "\n")},
		parityCase{name: "generated/unclean-partition", content: []byte(strings.Join([]string{
			`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-unclean","cwd":"/workspace/nebula"}}`,
			`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
			`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
			`{"timestamp":"2026-01-02T03:04:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":30}}}}`,
		}, "\n") + "\n")},
		parityCase{name: "generated/fork-replay-prefix", content: []byte(strings.Join([]string{
			`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-child","parent_thread_id":"thread-root","thread_source":"subagent","agent_path":"/root/scout","cwd":"/workspace/nebula"}}`,
			`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
			`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":20},"last_token_usage":{"input_tokens":10}}}}`,
			`{"timestamp":"2026-01-02T03:05:01Z","type":"turn_context","payload":{"model":"gpt-5.6"}}`,
			`{"timestamp":"2026-01-02T03:05:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"Inspect the nebula"}]}}}`,
			`{"timestamp":"2026-01-02T03:05:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":35},"last_token_usage":{"input_tokens":15}}}}`,
		}, "\n") + "\n")},
	)
	for _, unclean := range []bool{false, true} {
		last := &tokenUsage{InputTokens: 20, TotalTokens: 20}
		if unclean {
			last = nil
		}
		cases = append(cases, parityCase{name: "generated/segments-" + strconv.FormatBool(unclean), content: []byte(strings.Join([]string{
			`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-resumed"}}`,
			`{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
			segmentTokenLine("04:01", &tokenUsage{InputTokens: 100, TotalTokens: 100}, &tokenUsage{InputTokens: 100, TotalTokens: 100}),
			segmentTokenLine("04:02", &tokenUsage{InputTokens: 20, TotalTokens: 20}, &tokenUsage{InputTokens: 20, TotalTokens: 20}),
			segmentTokenLine("04:03", &tokenUsage{InputTokens: 40, TotalTokens: 40}, last),
			segmentTokenLine("04:04", &tokenUsage{InputTokens: 10, TotalTokens: 10}, &tokenUsage{InputTokens: 10, TotalTokens: 10}),
		}, "\n") + "\n")})
	}
	sort.Slice(cases, func(i, j int) bool { return cases[i].name < cases[j].name })

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(path, test.content, 0o600); err != nil {
				t.Fatal(err)
			}
			full, err := testParser().ParseContext(context.Background(), path)
			if err != nil {
				t.Fatalf("full ParseContext() error = %v", err)
			}
			if err := os.Truncate(path, 0); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()

			var checkpoint *summaryCheckpoint
			var chunked *model.Session
			previousEnd := 0
			for chunk, end := range summaryParityChunkEnds(test.content) {
				if _, err := file.Write(test.content[previousEnd:end]); err != nil {
					t.Fatal(err)
				}
				chunked, checkpoint, err = testParser().parseResumableContext(context.Background(), path, checkpoint)
				if err != nil {
					t.Fatalf("chunk %d ending at %d: ParseResumableContext() error = %v", chunk, end, err)
				}
				fresh, err := testParser().ParseContext(context.Background(), path)
				if err != nil {
					t.Fatalf("chunk %d ending at %d: full ParseContext() error = %v", chunk, end, err)
				}
				if !reflect.DeepEqual(chunked, fresh) {
					t.Fatalf("chunk %d ending at %d: incremental parse differs from full parse:\n got %#v\nwant %#v", chunk, end, chunked, fresh)
				}
				if checkpoint != nil {
					wantResumeAt := int64(bytes.LastIndexByte(test.content[:end], '\n') + 1)
					if checkpoint.ResumeAt != wantResumeAt {
						t.Fatalf("chunk %d ending at %d: checkpoint offset = %d, want last complete line at %d", chunk, end, checkpoint.ResumeAt, wantResumeAt)
					}
				}
				previousEnd = end
			}
			if !reflect.DeepEqual(chunked, full) {
				t.Fatalf("final incremental parse differs from full parse:\n got %#v\nwant %#v", chunked, full)
			}
		})
	}
}

func summaryParityChunkEnds(content []byte) []int {
	ends := map[int]bool{len(content): true}
	lineStart := 0
	for index, char := range content {
		if char >= utf8.RuneSelf {
			ends[index+1] = true
		}
		if char != '\n' {
			continue
		}
		if lineStart < index {
			ends[lineStart+1] = true
			ends[lineStart+(index-lineStart)/2] = true
			ends[index] = true
		}
		ends[index+1] = true
		lineStart = index + 1
	}
	step := 17
	for end := step; end < len(content); end += step {
		ends[end] = true
		step = (step*37)%113 + 1
	}
	sorted := make([]int, 0, len(ends))
	for end := range ends {
		if end > 0 {
			sorted = append(sorted, end)
		}
	}
	sort.Ints(sorted)
	return sorted
}

func TestResumableParseFallsBackWhenFileChangesAfterValidation(t *testing.T) {
	original := []byte(strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-original","cwd":"/workspace/nebula"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
	}, "\n") + "\n")
	replacement := []byte(strings.Join([]string{
		`{"timestamp":"2026-01-02T04:00:00Z","type":"session_meta","payload":{"id":"thread-replacement","cwd":"/workspace/comet"}}`,
		`{"timestamp":"2026-01-02T04:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"Chart the comet"}}`,
	}, "\n") + "\n")
	tests := []struct {
		name    string
		rewrite func(string) error
	}{
		{name: "in-place truncate", rewrite: func(path string) error {
			return os.WriteFile(path, replacement, 0o600)
		}},
		{name: "atomic replacement", rewrite: func(path string) error {
			replacementPath := path + ".replacement"
			if err := os.WriteFile(replacementPath, replacement, 0o600); err != nil {
				return err
			}
			return os.Rename(replacementPath, path)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			_, checkpoint, err := testParser().parseResumableContext(context.Background(), path, nil)
			if err != nil || checkpoint == nil {
				t.Fatalf("initial ParseResumableContext() = checkpoint %#v, error %v", checkpoint, err)
			}
			callbackCalled := false
			var rewriteErr error
			got, next, err := testParser().parseResumableContextAfterValidation(context.Background(), path, checkpoint, func() {
				callbackCalled = true
				rewriteErr = test.rewrite(path)
			})
			if !callbackCalled {
				t.Fatal("valid checkpoint did not enter the resume path")
			}
			if rewriteErr != nil {
				t.Fatalf("rewrite after validation: %v", rewriteErr)
			}
			if err != nil {
				t.Fatalf("ParseResumableContext() error = %v", err)
			}
			want, err := testParser().ParseContext(context.Background(), path)
			if err != nil {
				t.Fatalf("full ParseContext() error = %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("post-validation rewrite did not fall back:\n got %#v\nwant %#v", got, want)
			}
			if next == nil || next.accumulator == checkpoint.accumulator {
				t.Fatalf("post-validation rewrite retained checkpoint state: %#v", next)
			}
		})
	}
}

func TestResumableParseUsesValidCheckpointForUnchangedPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	content := []byte(`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-root","cwd":"/workspace/nebula"}}` + "\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	_, checkpoint, err := testParser().parseResumableContext(context.Background(), path, nil)
	if err != nil || checkpoint == nil {
		t.Fatalf("initial ParseResumableContext() = checkpoint %#v, error %v", checkpoint, err)
	}
	appended := []byte(`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"user_message","message":"Map the nebula"}}` + "\n")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(appended); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	callbackCalled := false
	got, next, err := testParser().parseResumableContextAfterValidation(context.Background(), path, checkpoint, func() {
		callbackCalled = true
	})
	if err != nil || next == nil {
		t.Fatalf("ParseResumableContext() = checkpoint %#v, error %v", next, err)
	}
	if !callbackCalled {
		t.Fatal("valid checkpoint did not enter the resume path")
	}
	want, err := testParser().ParseContext(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resumed parse differs from full parse:\n got %#v\nwant %#v", got, want)
	}
}

func TestSummaryCheckpointHashesLargeBoundaryWithoutRetainingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	message := strings.Repeat("x", 1<<20)
	content := []byte(strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-large","cwd":"/workspace/nebula"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"user_message","message":"` + message + `"}}`,
	}, "\n") + "\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	_, checkpoint, err := testParser().parseResumableContext(context.Background(), path, nil)
	if err != nil || checkpoint == nil {
		t.Fatalf("ParseResumableContext() = checkpoint %#v, error %v", checkpoint, err)
	}
	lastNewline := bytes.LastIndexByte(content[:len(content)-1], '\n')
	wantBoundaryBytes := int64(len(content) - lastNewline - 1)
	if checkpoint.LastLineBytes != wantBoundaryBytes || checkpoint.LastLineBytes < 1<<20 {
		t.Fatalf("checkpoint boundary length = %d, want %d without retained line bytes", checkpoint.LastLineBytes, wantBoundaryBytes)
	}
}

func TestResumableParseFallsBackWhenCheckpointIsInvalid(t *testing.T) {
	meta := `{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-root","cwd":"/workspace/nebula"}}` + "\n"
	filler := strings.Repeat(" ", jsonl.CheckpointHeadBytes) + "\n"
	last := `{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"user_message","message":"Original task"}}` + "\n"
	base := []byte(meta + filler + last)
	appendLine := []byte(`{"timestamp":"2026-01-02T03:04:02Z","type":"event_msg","payload":{"type":"agent_message","message":"Done"}}` + "\n")

	tests := []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{name: "size shrank", mutate: func(content []byte) []byte { return append([]byte(nil), content[:len(meta)]...) }},
		{name: "head changed", mutate: func(content []byte) []byte {
			return append(bytes.Replace(append([]byte(nil), content...), []byte("thread-root"), []byte("thread-toot"), 1), appendLine...)
		}},
		{name: "last consumed line changed", mutate: func(content []byte) []byte {
			return append(bytes.Replace(append([]byte(nil), content...), []byte("Original task"), []byte("Replaced task"), 1), appendLine...)
		}},
		{name: "resume offset lost line boundary", mutate: func(content []byte) []byte {
			changed := append([]byte(nil), content...)
			changed[len(changed)-1] = ' '
			return append(changed, appendLine...)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(path, base, 0o600); err != nil {
				t.Fatal(err)
			}
			_, checkpoint, err := testParser().parseResumableContext(context.Background(), path, nil)
			if err != nil || checkpoint == nil {
				t.Fatalf("initial ParseResumableContext() = checkpoint %#v, error %v", checkpoint, err)
			}
			mutated := test.mutate(base)
			if err := os.WriteFile(path, mutated, 0o600); err != nil {
				t.Fatal(err)
			}
			got, next, err := testParser().parseResumableContext(context.Background(), path, checkpoint)
			if err != nil {
				t.Fatalf("ParseResumableContext() error = %v", err)
			}
			want, err := testParser().ParseContext(context.Background(), path)
			if err != nil {
				t.Fatalf("full ParseContext() error = %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("fallback parse differs from full parse:\n got %#v\nwant %#v", got, want)
			}
			if next != nil && next.accumulator == checkpoint.accumulator {
				t.Fatal("invalid checkpoint reused its accumulator")
			}
		})
	}
}

func TestParseRecordsConsumedSourceSize(t *testing.T) {
	content := `{"timestamp":"2026-01-02T03:04:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}` + "\n"
	path := filepath.Join(t.TempDir(), "rollout-snapshot.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.SourceSize != int64(len(content)) {
		t.Fatalf("Parse().SourceSize = %d, want consumed byte length %d", session.SourceSize, len(content))
	}
}

func TestCodexUsageCountsReasoningWithinOutput(t *testing.T) {
	got := codexUsage("gpt-5.6-sol", tokenUsage{
		OutputTokens:          100,
		ReasoningOutputTokens: 40,
	})
	want := model.Usage{
		Model:                  "gpt-5.6-sol",
		OutputTokens:           100,
		InputIncludesCacheRead: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("codexUsage() = %#v, want %#v", got, want)
	}
}

func TestParseSumsLastUsageWhenCumulativeTotalMissing(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), fixture("rollout-deltas-only.jsonl"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	want := model.Usage{
		Model:                  "gpt-5.4",
		InputTokens:            30,
		OutputTokens:           7,
		CacheReadTokens:        5,
		InputIncludesCacheRead: true,
	}
	if len(usageByModel(session)) != 1 || !reflect.DeepEqual(usageByModel(session)[0], want) {
		t.Fatalf("Parse() usage by model = %#v, want %#v", usageByModel(session), want)
	}
}

func TestParseBuildsUnifiedSessionMetadata(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), fixture("rollout-session-main.jsonl"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	updated := time.Date(2026, 1, 2, 3, 6, 0, 0, time.UTC)
	if session.ID != "session-main" || session.CWD != "/workspace/starship" || session.Project != "starship" {
		t.Errorf("Parse() identity = ID %q, CWD %q, project %q", session.ID, session.CWD, session.Project)
	}
	if session.Title != "Design a rover" || session.GitBranch != "orbit/alpha" {
		t.Errorf("Parse() label = title %q, branch %q", session.Title, session.GitBranch)
	}
	if !reflect.DeepEqual(session.Models, []string{"gpt-5.6-sol"}) || session.Messages != 2 {
		t.Errorf("Parse() models/messages = %v, %d", session.Models, session.Messages)
	}
	if !session.StartedAt.Equal(started) || !session.UpdatedAt.Equal(updated) {
		t.Errorf("Parse() timestamps = started %v, updated %v", session.StartedAt, session.UpdatedAt)
	}
}

func TestParseDerivesTitleFromMeaningfulBriefLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-delegated.jsonl")
	message := strings.Join([]string{
		"<instructions>",
		"You are an autonomous implementation agent from a different model family.",
		"Deliver the complete implementation and work non-interactively.",
		"</instructions>",
		"# Brief — Add lunar telemetry dashboard",
	}, "\n")
	line := `{"timestamp":"2026-01-02T03:04:15Z","type":"event_msg","payload":{"type":"user_message","message":` + strconv.Quote(message) + `}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.Title != "Add lunar telemetry dashboard" {
		t.Fatalf("Parse().Title = %q, want meaningful brief title", session.Title)
	}
}

func TestParseDerivesTitleFromRealTask(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{name: "rollout-work-preamble.jsonl", want: "Real Title"},
		{name: "rollout-advisor-preamble.jsonl", want: "Review request: compare lunar routes"},
		{name: "rollout-plain.jsonl", want: "Plot an imaginary comet route."},
		{name: "rollout-brief.jsonl", want: "Milestone Z"},
		{name: "rollout-preamble-only.jsonl", want: ""},
		{name: "rollout-advisor-preamble-only.jsonl", want: ""},
		{name: "rollout-unicode-preamble-only.jsonl", want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join("testdata", "titles", test.name)
			session, err := testParser().ParseContext(t.Context(), path)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if session.Title != test.want {
				t.Fatalf("Parse().Title = %q, want %q", session.Title, test.want)
			}
		})
	}
}

func TestParseCleansAndCapsFallbackTitle(t *testing.T) {
	message := "<task>\n" + strings.Repeat("L", 120) + "\nMore detail"
	want := strings.Repeat("L", 95) + "…"
	if got := titleFromUserMessage(message); got != want {
		t.Fatalf("titleFromUserMessage() = %q, want %q", got, want)
	}
}

func TestTitleUsesTaskHeadingAfterDelegationPreamble(t *testing.T) {
	message := strings.Join([]string{
		"You are an autonomous implementation agent from a different model family.",
		"Deliver the complete implementation and work non-interactively.",
		"---",
		"# Implement: stabilize lunar telemetry",
	}, "\n")
	if got := titleFromUserMessage(message); got != "Implement: stabilize lunar telemetry" {
		t.Fatalf("titleFromUserMessage() = %q, want task heading", got)
	}
}

func TestTitlePrefersBriefOverUnrelatedPreambleHeadings(t *testing.T) {
	message := strings.Join([]string{
		"<recommended_plugins>",
		"# Available plugins",
		"- Fictional Drive",
		"</recommended_plugins>",
		"# AGENTS.md instructions for /workspace/telemetry",
		"Before the first substantive task, read the house rules.",
		"# Brief — Stabilize lunar telemetry",
	}, "\n")
	if got := titleFromUserMessage(message); got != "Stabilize lunar telemetry" {
		t.Fatalf("titleFromUserMessage() = %q, want brief over preamble", got)
	}
}

func TestTitleSkipsPlainDelegationBoilerplate(t *testing.T) {
	message := strings.Join([]string{
		"You are an autonomous implementation agent from a different model family.",
		"Deliver the complete implementation and work non-interactively.",
		"Stabilize lunar telemetry without losing samples.",
	}, "\n")
	if got := titleFromUserMessage(message); got != "Stabilize lunar telemetry without losing samples." {
		t.Fatalf("titleFromUserMessage() = %q, want first meaningful task line", got)
	}
}

func TestParseTitlesSubagentFromAgentPath(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), filepath.Join("testdata", "rollout-subagent-title.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if session.Title != "review_x" {
		t.Fatalf("Parse().Title = %q, want delegated role leaf review_x", session.Title)
	}
}

func TestParseKeepsFirstSubagentMetadata(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), filepath.Join("testdata", "rollout-subagent-title.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != "thread-review" || session.ParentID != "thread-root" || session.AgentPath != "/root/review_x" {
		t.Fatalf("Parse() identity = ID %q, parent %q, path %q", session.ID, session.ParentID, session.AgentPath)
	}
	if session.CWD != "/workspace/lunar-lab" || session.Project != "lunar-lab" {
		t.Fatalf("Parse() workspace = CWD %q, project %q", session.CWD, session.Project)
	}
	if got := session.TotalUsage().TotalTokens(); got != 128 {
		t.Fatalf("Parse() usage = %d tokens, want 128", got)
	}
}

func TestParseWrappedEnvelopeMessagesAndSubagents(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), filepath.Join("testdata", "rollout-wrapped-envelope.jsonl"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.Messages != 2 || session.Title != "Chart the fictional moon." {
		t.Fatalf("Parse() messages/title = %d/%q, want 2/%q", session.Messages, session.Title, "Chart the fictional moon.")
	}
	if len(session.Subagents) != 1 {
		t.Fatalf("Parse() subagents = %#v, want one reviewer", session.Subagents)
	}
	reviewer := session.Subagents[0]
	if reviewer.ID != "thread-wrap-child" || reviewer.Title != "reviewer_a" || len(reviewer.Subagents) != 1 || reviewer.Subagents[0].ID != "thread-wrap-grandchild" {
		t.Fatalf("Parse() subagent tree = %#v, want reviewer_a with mapper child", session.Subagents)
	}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 3 || session.Events[0].Kind != model.EventUser || session.Events[0].Text != "Chart the fictional moon." || session.Events[1].Kind != model.EventAssistantText || session.Events[1].Text != "The fictional moon is charted." || session.Events[2].Kind != model.EventSubagent || session.Events[2].Subagent != reviewer {
		t.Fatalf("LoadEvents() root events = %#v, want wrapped messages and reviewer marker", session.Events)
	}
	if len(reviewer.Events) != 1 || reviewer.Events[0].Kind != model.EventSubagent || reviewer.Events[0].Subagent != reviewer.Subagents[0] {
		t.Fatalf("LoadEvents() reviewer events = %#v, want mapper marker", reviewer.Events)
	}

	child, err := testParser().ParseContext(t.Context(), filepath.Join("testdata", "rollout-wrapped-child.jsonl"))
	if err != nil {
		t.Fatalf("Parse(child) error = %v", err)
	}
	if child.ParentID != session.ID || len(child.Subagents) != 0 {
		t.Fatalf("Parse(child) identity/tree = parent %q, subagents %#v, want parent %q and no subagents", child.ParentID, child.Subagents, session.ID)
	}
	if err := testParser().LoadEvents(context.Background(), child); err != nil {
		t.Fatalf("LoadEvents(child) error = %v", err)
	}
	if len(child.Events) != 0 {
		t.Fatalf("LoadEvents(child) events = %#v, want no bogus self-parent marker", child.Events)
	}
}

func TestParseCalculatesEstimatedCodexCost(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), fixture("rollout-session-main.jsonl"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	want := 515.0
	if math.Abs(session.Cost.USD-want) > 1e-12 || !session.Cost.Estimated {
		t.Fatalf("Parse().Cost = %#v, want USD %v estimated", session.Cost, want)
	}
	wantBreakdowns := map[string]model.CostBreakdown{
		"gpt-5.6-sol": {
			Input: model.CostBuckets{{RatePerToken: 2, Tokens: 200}}, Output: model.CostBuckets{{RatePerToken: 3, Tokens: 30}},
			CacheRead: model.CostBuckets{{RatePerToken: 0.5, Tokens: 50}},
		},
	}
	if !reflect.DeepEqual(session.ModelCostBreakdowns, wantBreakdowns) {
		t.Fatalf("Parse().ModelCostBreakdowns = %#v, want %#v", session.ModelCostBreakdowns, wantBreakdowns)
	}
}

func TestParseLeavesOwnPublishedCodexRatesExact(t *testing.T) {
	cacheRead := 0.5
	parser := NewParser(cost.NewCalculator(cost.Table{
		"gpt-5.6-sol": {Input: 2, Output: 3, CacheRead: &cacheRead},
	}), "gpt-5")

	session, err := parser.ParseContext(t.Context(), fixture("rollout-session-main.jsonl"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.Cost.USD != 515 || session.Cost.Estimated || len(session.Cost.EstimatedRates) != 0 {
		t.Fatalf("Parse().Cost = %#v, want exact USD 515", session.Cost)
	}
}

func TestParseDoesNotAlterCleanRootAccounting(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000,"output_tokens":100,"reasoning_output_tokens":40},"last_token_usage":{"input_tokens":150000,"output_tokens":100,"reasoning_output_tokens":40}}}}`,
		`{"timestamp":"2026-01-02T03:06:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000,"output_tokens":200,"reasoning_output_tokens":80},"last_token_usage":{"input_tokens":150000,"output_tokens":100,"reasoning_output_tokens":40}}}}`,
	)
	request := model.Usage{Model: "gpt-5.6", InputTokens: 150_000, OutputTokens: 100, InputIncludesCacheRead: true}
	assertCleanRequests(t, session, request, request)
	wantInput := model.CostBuckets{{RatePerToken: 1, Tokens: 300_000}}
	if got := session.ModelCostBreakdowns["gpt-5.6"].Input; !reflect.DeepEqual(got, wantInput) {
		t.Fatalf("Parse().ModelCostBreakdowns input = %#v, want only base-rate bucket %#v", got, wantInput)
	}
	wantOutput := model.CostBuckets{{RatePerToken: 3, Tokens: 200}}
	if got := session.ModelCostBreakdowns["gpt-5.6"].Output; !reflect.DeepEqual(got, wantOutput) {
		t.Fatalf("Parse().ModelCostBreakdowns output = %#v, want reasoning-inclusive output bucket %#v", got, wantOutput)
	}
	if session.ModelCosts["gpt-5.6"] != 300_600 || session.Cost.USD != 300_600 {
		t.Fatalf("Parse() costs = model %v, session %v; want 300600", session.ModelCosts["gpt-5.6"], session.Cost.USD)
	}
	wantUsage := []model.Usage{{Model: "gpt-5.6", InputTokens: 300_000, OutputTokens: 200, InputIncludesCacheRead: true}}
	if !reflect.DeepEqual(usageByModel(session), wantUsage) {
		t.Fatalf("Parse() usage by model = %#v, want aggregate %#v", usageByModel(session), wantUsage)
	}
}

func TestParseExcludesForkReplayFromUsageAndCost(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":450000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:20Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":600000},"last_token_usage":{"input_tokens":150000}}}}`,
	)

	wantUsage := []model.Usage{{Model: "gpt-5.6", InputTokens: 300_000, InputIncludesCacheRead: true}}
	if !reflect.DeepEqual(usageByModel(session), wantUsage) {
		t.Fatalf("Parse() usage by model = %#v, want fork-owned aggregate %#v", usageByModel(session), wantUsage)
	}
	request := model.Usage{Model: "gpt-5.6", InputTokens: 150_000, InputIncludesCacheRead: true}
	assertCleanRequests(t, session, request, request)
	wantBuckets := model.CostBuckets{{RatePerToken: 1, Tokens: 300_000}}
	if got := session.ModelCostBreakdowns["gpt-5.6"].Input; !reflect.DeepEqual(got, wantBuckets) {
		t.Fatalf("Parse().ModelCostBreakdowns input = %#v, want fork-owned base tier %#v", got, wantBuckets)
	}
}

func TestParseDeduplicatesNonAdvancingRootTokenCount(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-root","thread_source":"user"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000,"cached_input_tokens":100000,"total_tokens":150000},"last_token_usage":{"input_tokens":150000,"cached_input_tokens":100000,"total_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000,"cached_input_tokens":100000,"total_tokens":150000},"last_token_usage":{"input_tokens":150000,"cached_input_tokens":100000,"total_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000,"cached_input_tokens":200000,"total_tokens":300000},"last_token_usage":{"input_tokens":150000,"cached_input_tokens":100000,"total_tokens":150000}}}}`,
	)

	wantInput := model.CostBuckets{{RatePerToken: 1, Tokens: 100_000}}
	if got := session.ModelCostBreakdowns["gpt-5.6"].Input; !reflect.DeepEqual(got, wantInput) {
		t.Fatalf("Parse().ModelCostBreakdowns input = %#v, want distinct-request base tier %#v", got, wantInput)
	}
	wantCache := model.CostBuckets{{RatePerToken: 0.1, Tokens: 200_000}}
	if got := session.ModelCostBreakdowns["gpt-5.6"].CacheRead; !reflect.DeepEqual(got, wantCache) {
		t.Fatalf("Parse().ModelCostBreakdowns cache read = %#v, want deduplicated base tier %#v", got, wantCache)
	}
	if got := session.TotalUsage().TotalTokens(); got != 300_000 {
		t.Fatalf("Parse().TotalUsage() = %d, want final cumulative 300000", got)
	}
}

func TestParseCountsToolCalls(t *testing.T) {
	for _, fork := range []bool{false, true} {
		t.Run(strconv.FormatBool(fork), func(t *testing.T) {
			meta := `{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-tools"}}`
			if fork {
				meta = `{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-tools","thread_source":"subagent"}}`
			}
			session := parseTieredSession(t, meta,
				`{"timestamp":"2026-01-02T03:05:00.010Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"old-function","arguments":"{}"}}`,
				`{"timestamp":"2026-01-02T03:05:00.020Z","type":"response_item","payload":{"type":"custom_tool_call","name":"apply_patch","call_id":"old-custom","input":"patch"}}`,
				`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100},"last_token_usage":{"input_tokens":100}}}}`,
				`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":200},"last_token_usage":{"input_tokens":100}}}}`,
				`{"timestamp":"2026-01-02T03:05:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"function","arguments":"{}"}}`,
				`{"timestamp":"2026-01-02T03:05:02Z","type":"response_item","payload":{"type":"custom_tool_call","name":"apply_patch","call_id":"custom","input":"patch"}}`,
				`{"timestamp":"2026-01-02T03:05:03Z","type":"response_item","payload":{"type":"function_call_output","call_id":"function","output":"done"}}`,
				`{"timestamp":"2026-01-02T03:05:04Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"custom","output":"done"}}`,
				`{"timestamp":"2026-01-02T03:05:05Z","type":"event_msg","payload":{"type":"function_call"}}`,
				`{"timestamp":"2026-01-02T03:05:06Z","type":"response_item","payload":{"type":"web_search_call"}}`,
			)
			want := 4
			if fork {
				want = 2
			}
			if session.ToolCalls != want || session.Messages != 0 {
				t.Fatalf("counts = %d tools, %d messages, want %d tools, 0 messages", session.ToolCalls, session.Messages, want)
			}
		})
	}
}

func TestParseCountsOnlyWhatASubagentDidItself(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","agent_path":"/root/scout","history_mode":"paginated"}}`,
		`{"timestamp":"2026-01-02T03:04:06Z","type":"event_msg","payload":{"type":"user_message","message":"Plan the route"}}`,
		`{"timestamp":"2026-01-02T03:04:07Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"parent","arguments":"{}"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"inter_agent_communication_metadata","payload":{"trigger_turn":true}}`,
		`{"timestamp":"2026-01-02T03:05:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"child","arguments":"{}"}}`,
		`{"timestamp":"2026-01-02T03:05:02Z","type":"inter_agent_communication_metadata","payload":{"trigger_turn":true}}`,
		`{"timestamp":"2026-01-02T03:05:03Z","type":"event_msg","payload":{"type":"agent_message","message":"The route is clear"}}`,
	)
	if session.ToolCalls != 1 || session.Messages != 1 {
		t.Fatalf("counts = %d tools, %d messages, want 1 of each", session.ToolCalls, session.Messages)
	}
}

func TestSummaryCheckpointRetainsToolCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.jsonl")
	prefix := "{\"type\":\"session_meta\",\"payload\":{\"id\":\"thread-tools\"}}\n" +
		"{\"type\":\"response_item\",\"payload\":{\"type\":\"function_call\"}}\n"
	if err := os.WriteFile(path, []byte(prefix), 0o600); err != nil {
		t.Fatal(err)
	}
	initial, checkpoint, err := testParser().parseResumableContext(context.Background(), path, nil)
	if err != nil || checkpoint == nil {
		t.Fatalf("initial parse: checkpoint %v, error %v", checkpoint, err)
	}
	if initial.ToolCalls != 1 || checkpoint.accumulator.clone().session.ToolCalls != 1 {
		t.Fatal("initial count did not survive accumulator clone")
	}
	suffix := "{\"type\":\"response_item\",\"payload\":{\"type\":\"custom_tool_call\"}}\n" +
		"{\"type\":\"response_item\",\"payload\":{\"type\":\"custom_tool_call_output\"}}\n"
	if err := os.WriteFile(path, []byte(prefix+suffix), 0o600); err != nil {
		t.Fatal(err)
	}
	resumed := false
	got, _, err := testParser().parseResumableContextAfterValidation(context.Background(), path, checkpoint, func() { resumed = true })
	if err != nil || !resumed {
		t.Fatalf("resume = %t, error %v", resumed, err)
	}
	full, err := testParser().ParseContext(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ToolCalls != 2 || !reflect.DeepEqual(got, full) {
		t.Fatalf("resumed tools = %d, full tools = %d, want identical summaries with 2 tools", got.ToolCalls, full.ToolCalls)
	}
	if initial.ToolCalls != 1 || checkpoint.accumulator.session.ToolCalls != 1 {
		t.Fatal("resume mutated the original summary or checkpoint")
	}
}

func TestParseExcludesForkReplayMessagesAndSubagents(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2026-01-02T03:05:00.010Z","type":"event_msg","payload":{"type":"user_message","message":"Review the parent route"}}`,
		`{"timestamp":"2026-01-02T03:05:00.020Z","type":"event_msg","payload":{"type":"agent_message","message":"The parent route is ready"}}`,
		`{"timestamp":"2026-01-02T03:05:00.030Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"thread-inherited","agent_path":"/root/scout/inherited","kind":"started"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:05Z","type":"event_msg","payload":{"type":"user_message","message":"Review the child route"}}`,
		`{"timestamp":"2026-01-02T03:05:06Z","type":"event_msg","payload":{"type":"agent_message","message":"The child route is ready"}}`,
		`{"timestamp":"2026-01-02T03:05:07Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"thread-mapper","agent_path":"/root/scout/mapper","kind":"started"}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":450000},"last_token_usage":{"input_tokens":150000}}}}`,
	)

	if session.Messages != 2 {
		t.Fatalf("Parse().Messages = %d, want only two fork-owned messages", session.Messages)
	}
	if len(session.Subagents) != 1 || session.Subagents[0].ID != "thread-mapper" {
		t.Fatalf("Parse().Subagents = %#v, want only fork-owned mapper", session.Subagents)
	}
}

func paginatedSubagentFixtureLines() []string {
	return []string{
		`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","agent_path":"/root/scout","history_mode":"paginated"}}`,
		`{"timestamp":"2026-01-02T03:04:01Z","type":"turn_context","payload":{"model":"gpt-5.6"}}`,
		`{"timestamp":"2026-01-02T03:05:00.010Z","type":"event_msg","payload":{"type":"user_message","message":"Chart the child route"}}`,
		`{"timestamp":"2026-01-02T03:05:00.020Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call-scout","arguments":"{}"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"total_tokens":100},"last_token_usage":{"input_tokens":100,"total_tokens":100}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.200Z","type":"event_msg","payload":{"type":"turn_aborted"}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"total_tokens":100},"last_token_usage":{"input_tokens":100,"total_tokens":100}}}}`,
	}
}

func TestParsePaginatedSubagentKeepsSameSecondRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-paginated.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(paginatedSubagentFixtureLines(), "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if session.TotalUsage().InputTokens != 100 || session.Messages != 1 || session.ToolCalls != 1 {
		t.Fatalf("summary = tokens %d, messages %d, tools %d; want 100, 1, 1", session.TotalUsage().InputTokens, session.Messages, session.ToolCalls)
	}
	assertCleanRequests(t, session, model.Usage{Model: "gpt-5.6", InputTokens: 100, InputIncludesCacheRead: true})
}

func TestParseUsesLastReplayTotalAsBaseline(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100000},"last_token_usage":{"input_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.200Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":200000},"last_token_usage":{"input_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.300Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":250000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":50000}}}}`,
	)

	if got := session.TotalUsage().TotalTokens(); got != 50_000 {
		t.Fatalf("Parse().TotalUsage() = %d, want 50000 tokens after replay baseline", got)
	}
}

func TestParseSubtractsReplayBaselineAcrossUsageFields(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100000,"cached_input_tokens":75000,"total_tokens":100000},"last_token_usage":{"input_tokens":100000,"cached_input_tokens":75000,"total_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":200000,"cached_input_tokens":150000,"total_tokens":200000},"last_token_usage":{"input_tokens":100000,"cached_input_tokens":75000,"total_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000,"cached_input_tokens":225000,"total_tokens":300000},"last_token_usage":{"input_tokens":100000,"cached_input_tokens":75000,"total_tokens":100000}}}}`,
	)

	want := []model.Usage{{Model: "gpt-5.6", InputTokens: 100_000, CacheReadTokens: 75_000, InputIncludesCacheRead: true}}
	if !reflect.DeepEqual(usageByModel(session), want) {
		t.Fatalf("Parse() usage by model = %#v, want field-wise child aggregate %#v", usageByModel(session), want)
	}
}

func TestParseForkFallbackUsesBaselineSubtractedCumulative(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":450000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":600000},"last_token_usage":{"input_tokens":150000}}}}`,
	)

	wantUsage := []model.Usage{{Model: "gpt-5.6", InputTokens: 300_000, InputIncludesCacheRead: true}}
	if !reflect.DeepEqual(usageByModel(session), wantUsage) {
		t.Fatalf("Parse() usage by model = %#v, want baseline-subtracted fallback %#v", usageByModel(session), wantUsage)
	}
	assertLumpedAggregate(t, session)
}

func TestParseStopsReplaySkipAtFirstLaterSecond(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100000},"last_token_usage":{"input_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":200000},"last_token_usage":{"input_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.950Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":400000},"last_token_usage":{"input_tokens":100000}}}}`,
	)

	if got := session.TotalUsage().TotalTokens(); got != 200_000 {
		t.Fatalf("Parse().TotalUsage() = %d, want both 100000-token post-boundary requests", got)
	}
}

func TestParseDoesNotSkipWithoutCollapsedForkPrefix(t *testing.T) {
	tests := []struct {
		name   string
		meta   string
		second string
	}{
		{
			name:   "fork timestamps differ",
			meta:   `{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent"}}`,
			second: "2026-01-02T03:05:01Z",
		},
		{
			name:   "root timestamps match",
			meta:   `{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-root","thread_source":"user","source":"exec"}}`,
			second: "2026-01-02T03:05:00.900Z",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := parseTieredSession(t,
				test.meta,
				`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
				`{"timestamp":"`+test.second+`","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":150000}}}}`,
			)

			if got := session.TotalUsage().TotalTokens(); got != 300_000 {
				t.Fatalf("Parse().TotalUsage() = %d, want all 300000 tokens", got)
			}
		})
	}
}

func TestParseDetectsForkedFromIDWithObjectSource(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","forked_from_id":"thread-root","source":{"subagent":{"thread_spawn":{"parent":"thread-root"}}}}}`,
		`{"timestamp":"2026-01-02T03:04:05.100Z","type":"session_meta","payload":{"id":"thread-root","thread_source":"user","source":"exec"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":450000},"last_token_usage":{"input_tokens":150000}}}}`,
	)

	if got := session.TotalUsage().TotalTokens(); got != 150_000 {
		t.Fatalf("Parse().TotalUsage() = %d, want 150000 fork-owned tokens", got)
	}
}

func TestParseIgnoresForkMarkersAfterFirstSessionMetadata(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-root","thread_source":"user","source":"exec"}}`,
		`{"timestamp":"2026-01-02T03:04:05.100Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent","forked_from_id":"thread-root"}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":150000}}}}`,
	)

	if got := session.TotalUsage().TotalTokens(); got != 300_000 {
		t.Fatalf("Parse().TotalUsage() = %d, want all 300000 root tokens", got)
	}
}

func TestParseDoesNotSkipSingleForkTokenCount(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
	)

	if got := session.TotalUsage().TotalTokens(); got != 150_000 {
		t.Fatalf("Parse().TotalUsage() = %d, want the only 150000-token request", got)
	}
}

func TestParseDoesNotSkipPastFirstTokenCountWithoutTimestampSecond(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-scout","thread_source":"subagent"}}`,
		`{"timestamp":"short","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100000},"last_token_usage":{"input_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.100Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":200000},"last_token_usage":{"input_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:00.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":100000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":400000},"last_token_usage":{"input_tokens":100000}}}}`,
	)

	if got := session.TotalUsage().TotalTokens(); got != 400_000 {
		t.Fatalf("Parse().TotalUsage() = %d, want all 400000 tokens when the first timestamp has no second", got)
	}
}

func TestParseTracksCumulativeOnlyRecordForRelogDedup(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"thread-root","thread_source":"user"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:05:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000}}}}`,
		`{"timestamp":"2026-01-02T03:05:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000},"last_token_usage":{"input_tokens":150000}}}}`,
	)

	assertLumpedAggregate(t, session)
}

func TestParsePricesOnlyLargeTurnAboveTier(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:06:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":450000},"last_token_usage":{"input_tokens":300000}}}}`,
	)
	want := model.CostBuckets{
		{RatePerToken: 1, Tokens: 150_000},
		{RatePerToken: 2, Tokens: 300_000, AboveThreshold: true},
	}
	if got := session.ModelCostBreakdowns["gpt-5.6"].Input; !reflect.DeepEqual(got, want) {
		t.Fatalf("Parse().ModelCostBreakdowns input = %#v, want only the large turn above tier %#v", got, want)
	}
}

func TestParsePricesMismatchedDeltasAsCumulativeFallback(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":150000},"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:06:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300000,"output_tokens":400000},"last_token_usage":{"input_tokens":150000}}}}`,
	)
	want := model.CostBuckets{{RatePerToken: 1, Tokens: 300_000}}
	if got := session.ModelCostBreakdowns["gpt-5.6"].Input; !reflect.DeepEqual(got, want) {
		t.Fatalf("Parse().ModelCostBreakdowns input = %#v, want base-card fallback %#v", got, want)
	}
	if session.ModelCosts["gpt-5.6"] != 1_500_000 || session.Cost.USD != 1_500_000 {
		t.Fatalf("Parse() fallback costs = model %v, session %v; want 1500000", session.ModelCosts["gpt-5.6"], session.Cost.USD)
	}
	wantUsage := []model.Usage{{Model: "gpt-5.6", InputTokens: 300_000, OutputTokens: 400_000, InputIncludesCacheRead: true}}
	if !reflect.DeepEqual(usageByModel(session), wantUsage) {
		t.Fatalf("Parse() usage by model = %#v, want full cumulative fallback %#v", usageByModel(session), wantUsage)
	}
}

func TestParsePricesDeltasWithoutCumulativeAsAggregateFallback(t *testing.T) {
	session := parseTieredSession(t,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":150000}}}}`,
		`{"timestamp":"2026-01-02T03:06:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":150000}}}}`,
	)
	assertLumpedAggregate(t, session)
}

func TestParseBuildsInlineSubagentTree(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), fixture("rollout-session-main.jsonl"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if len(session.Subagents) != 1 {
		t.Fatalf("Parse().Subagents = %#v, want one", session.Subagents)
	}
	subagent := session.Subagents[0]
	if subagent.ID != "thread-scout" || subagent.Title != "scout" || subagent.Agent != model.AgentCodex {
		t.Errorf("subagent = %#v, want Codex thread-scout/scout", subagent)
	}
	if len(subagent.Subagents) != 1 || subagent.Subagents[0].ID != "thread-mapper" {
		t.Errorf("nested subagents = %#v, want thread-mapper under scout", subagent.Subagents)
	}
	if math.Abs(session.TotalCost().USD-session.Cost.USD) > 1e-12 {
		t.Errorf("inline subagent double-counted cumulative session cost")
	}
}

func TestParseLeavesEmptySessionCostExact(t *testing.T) {
	session, err := testParser().ParseContext(t.Context(), filepath.Join("testdata", "rollout-no-usage.jsonl"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.Cost.Estimated || session.Cost.USD != 0 {
		t.Fatalf("Parse().Cost = %#v, want exact zero", session.Cost)
	}
}

func TestParseAttributesPerTurnUsageToActiveModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-model-switch.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:05Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:06:00Z","type":"turn_context","payload":{"model":"gpt-5.6-sol"}}`,
		`{"timestamp":"2026-01-02T03:07:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":30},"last_token_usage":{"input_tokens":20}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	want := []model.Usage{
		{Model: "gpt-5.4", InputTokens: 10, InputIncludesCacheRead: true},
		{Model: "gpt-5.6-sol", InputTokens: 20, InputIncludesCacheRead: true},
	}
	if !reflect.DeepEqual(usageByModel(session), want) {
		t.Fatalf("Parse() usage by model = %#v, want %#v", usageByModel(session), want)
	}
	if session.Cost.USD != 50 || !session.Cost.Estimated {
		t.Fatalf("Parse().Cost = %#v, want USD 50 estimated", session.Cost)
	}
}

func TestParseRecordsOnlySubstitutedRates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-mixed-pricing.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:05Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:06:00Z","type":"turn_context","payload":{"model":"agents-a1"}}`,
		`{"timestamp":"2026-01-02T03:07:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":30},"last_token_usage":{"input_tokens":20}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	want := []model.EstimatedRate{{Model: "agents-a1", PricingModel: "gpt-5"}}
	if !session.Cost.Estimated || !reflect.DeepEqual(session.Cost.EstimatedRates, want) {
		t.Fatalf("Parse().Cost = %#v, want one agents-a1 to gpt-5 substitution", session.Cost)
	}
}

func TestParseRejectsExcessivelyDeepSubagentPath(t *testing.T) {
	root := &model.Session{}
	agentPath := "root/" + strings.Repeat("child/", 1000)

	addSubagent(root, "rollout.jsonl", agentPath, "thread-deep", time.Time{})
	if len(root.Subagents) != 0 {
		t.Fatalf("addSubagent() created %d children for excessive path", len(root.Subagents))
	}
}

func TestParseSkipsOversizedRecordAndContinues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-oversized.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"timestamp":"2026-01-02T03:00:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}` + "\n",
		`{"timestamp":"2026-01-02T03:00:30Z","type":"response_item","payload":{"message":"` + strings.Repeat("x", 17*1024*1024) + `"}}` + "\n",
		`{"timestamp":"2026-01-02T03:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":3}}}}` + "\n",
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
	if len(usageByModel(session)) != 1 || usageByModel(session)[0].InputTokens != 3 {
		t.Fatalf("Parse() usage by model = %#v, want later cumulative usage", usageByModel(session))
	}
}

func TestSummaryCheckpointAdvancesPastCompletedOversizedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-oversized-tail.jsonl")
	meta := `{"timestamp":"2026-01-02T03:00:00Z","type":"session_meta","payload":{"id":"thread-large","cwd":"/workspace/nebula"}}` + "\n"
	oversized := strings.Repeat("x", 17*1024*1024) + "\n"
	if err := os.WriteFile(path, []byte(meta+oversized), 0o600); err != nil {
		t.Fatal(err)
	}

	_, checkpoint, err := testParser().parseResumableContext(context.Background(), path, nil)
	if err != nil || checkpoint == nil {
		t.Fatalf("ParseResumableContext() = checkpoint %#v, error %v", checkpoint, err)
	}
	wantSize := int64(len(meta) + len(oversized))
	if checkpoint.ResumeAt != wantSize || checkpoint.LastLineBytes != int64(len(oversized)) {
		t.Fatalf("checkpoint = resume %d, boundary %d; want %d, %d", checkpoint.ResumeAt, checkpoint.LastLineBytes, wantSize, len(oversized))
	}
}

func TestParsePrefersCumulativeTotalWhenDeltasAreIncomplete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-incomplete-deltas.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:05Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10},"last_token_usage":{"input_tokens":10}}}}`,
		`{"timestamp":"2026-01-02T03:06:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":30}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(usageByModel(session)) != 1 || usageByModel(session)[0].InputTokens != 30 {
		t.Fatalf("Parse() usage by model = %#v, want final cumulative 30", usageByModel(session))
	}
	wantRequests := []model.RequestUsage{{
		Offset: -1,
		Usage:  model.Usage{Model: "gpt-5.4", InputTokens: 30, InputIncludesCacheRead: true},
		USD:    30,
	}}
	if !reflect.DeepEqual(session.Requests, wantRequests) {
		t.Fatalf("Parse().Requests = %#v, want aggregate fallback %#v", session.Requests, wantRequests)
	}
}

func TestParseSkipsNegativeTokenCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-negative.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:05Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":-1}}}}`,
		`{"timestamp":"2026-01-02T03:06:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":3}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(usageByModel(session)) != 1 || usageByModel(session)[0].InputTokens != 3 {
		t.Fatalf("Parse() usage by model = %#v, want only valid token count", usageByModel(session))
	}
}

func TestParseDoesNotAddReasoningToMaximumOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-overflow.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:04:05Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-01-02T03:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":9223372036854775807,"reasoning_output_tokens":1}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := testParser().ParseContext(t.Context(), path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	want := []model.Usage{{Model: "gpt-5.4", OutputTokens: math.MaxInt64, InputIncludesCacheRead: true}}
	if !reflect.DeepEqual(usageByModel(session), want) {
		t.Fatalf("Parse() usage by model = %#v, want reasoning included in maximum output %#v", usageByModel(session), want)
	}
}

func TestSubtractTokenUsageSubtractsEveryField(t *testing.T) {
	total := tokenUsage{
		InputTokens: 100, CachedInputTokens: 80, OutputTokens: 60, ReasoningOutputTokens: 40, TotalTokens: 160,
	}
	baseline := tokenUsage{
		InputTokens: 10, CachedInputTokens: 20, OutputTokens: 30, ReasoningOutputTokens: 40, TotalTokens: 50,
	}
	want := tokenUsage{
		InputTokens: 90, CachedInputTokens: 60, OutputTokens: 30, ReasoningOutputTokens: 0, TotalTokens: 110,
	}

	if !subtractTokenUsage(&total, &baseline) || total != want {
		t.Fatalf("subtractTokenUsage() = %#v, want %#v", total, want)
	}
}

func TestAdvanceTokenUsageMaxTracksTotalTokensIndependently(t *testing.T) {
	runningMax := tokenUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 60, ReasoningOutputTokens: 40, TotalTokens: 150}
	candidate := tokenUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 60, ReasoningOutputTokens: 40, TotalTokens: 160}

	if !advanceTokenUsageMax(&runningMax, &candidate) || runningMax != candidate {
		t.Fatalf("advanceTokenUsageMax() = %#v, want %#v", runningMax, candidate)
	}
	if advanceTokenUsageMax(&runningMax, &candidate) {
		t.Fatal("advanceTokenUsageMax() reported an unchanged duplicate as advancing")
	}
}

func TestLoadEventsBuildsLinkedCodexTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-detail.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"Survey the crater"}}`,
		`{"timestamp":"2026-01-02T03:00:01Z","type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"Check the terrain"}]}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"response_item","payload":{"type":"function_call","call_id":"call-survey","name":"exec_command","arguments":"{\"cmd\":\"survey --ridge\"}"}}`,
		`{"timestamp":"2026-01-02T03:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-survey","output":"Process exited with code 0\nFinal output:\nroute clear"}}`,
		`{"timestamp":"2026-01-02T03:00:06Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The route is clear."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	wantKinds := []model.EventKind{model.EventUser, model.EventThinking, model.EventToolCall, model.EventToolResult, model.EventAssistantText}
	gotKinds := make([]model.EventKind, 0, len(session.Events))
	for _, event := range session.Events {
		gotKinds = append(gotKinds, event.Kind)
	}
	if !reflect.DeepEqual(gotKinds, wantKinds) {
		t.Fatalf("LoadEvents() kinds = %v, want %v", gotKinds, wantKinds)
	}
	call := session.Events[2]
	if call.ToolName != "exec_command" || call.ToolInput != "survey --ridge" || call.ResultSummary != "exit 0" || call.Duration != 3*time.Second {
		t.Fatalf("linked tool call = %#v", call)
	}
}

func TestLoadEventsCoalescesMirroredMessages(t *testing.T) {
	path := filepath.Join("testdata", "rollout-mirrored-messages.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 2 || session.Events[0].Kind != model.EventUser || session.Events[1].Kind != model.EventAssistantText {
		t.Fatalf("mirrored events = %#v, want one user and one assistant event", session.Events)
	}
	if session.Events[0].Harness {
		t.Fatalf("mirrored user event = %#v, want human classification to survive deduplication", session.Events[0])
	}
	wantTimestamps := []time.Time{
		time.Date(2026, 1, 2, 3, 0, 0, 5_000_000, time.UTC),
		time.Date(2026, 1, 2, 3, 0, 1, 7_000_000, time.UTC),
	}
	for index, want := range wantTimestamps {
		if !session.Events[index].Timestamp.Equal(want) {
			t.Fatalf("mirrored event %d timestamp = %v, want preferred response_item timestamp %v", index, session.Events[index].Timestamp, want)
		}
	}
}

func TestLoadEventsKeepsHumanPromptWhenModelInputCopyComesFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-model-input-first.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Survey the crater"}]}}`,
		`{"timestamp":"2026-01-02T03:00:00.005Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"Survey the crater"}]}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventUser || session.Events[0].Harness {
		t.Fatalf("LoadEvents().Events = %#v, want one human-classified user event", session.Events)
	}
}

func TestLoadEventsClassifiesStandaloneResponseUserAsHarness(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-response-user.jsonl")
	content := `{"timestamp":"2026-01-02T03:00:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# Harness instructions"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventUser || !session.Events[0].Harness {
		t.Fatalf("LoadEvents().Events = %#v, want one harness-classified user event", session.Events)
	}
}

func TestLoadEventsCoalescesLongMirroredUserMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-long-mirrored-message.jsonl")
	message := strings.TrimSpace(strings.Repeat("  lunar telemetry segment\n", 300))
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:00.000Z","type":"event_msg","payload":{"type":"user_message","message":` + strconv.Quote(message) + `}}`,
		`{"timestamp":"2026-01-02T03:00:00.009Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + strconv.Quote(message) + `}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	want := model.CleanTimelineText(message)
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventUser || session.Events[0].Text != want {
		t.Fatalf("long mirrored events = %#v, want one normalized user event", session.Events)
	}
}

func TestLoadEventsKeepsARepeatedMessage(t *testing.T) {
	message := func(second int, role, text string) string {
		content, event := "input_text", "user_message"
		if role == "assistant" {
			content, event = "output_text", "agent_message"
		}
		return fmt.Sprintf(`{"timestamp":"2026-01-02T03:00:%02dZ","type":"response_item","payload":{"type":"message","role":%q,"content":[{"type":%q,"text":%q}]}}
{"timestamp":"2026-01-02T03:00:%02dZ","type":"event_msg","payload":{"type":%q,"message":%q}}
`, second, role, content, text, second, event, text)
	}
	path := filepath.Join(t.TempDir(), "rollout-repeated.jsonl")
	content := message(1, "user", "continue") + message(2, "assistant", "The ridge is clear") + message(3, "user", "continue") + message(4, "assistant", "The valley is clear")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}
	if err := testParser().LoadEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range session.Events {
		got = append(got, event.Timestamp.Format("5 ")+event.Text)
	}
	want := []string{"1 continue", "2 The ridge is clear", "3 continue", "4 The valley is clear"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

func TestAppendCodexMessagePreservesDistinctSameKindMessages(t *testing.T) {
	session := &model.Session{}
	unpaired := make(map[int]codexMessage)
	appendCodexMessage(session, model.Event{Kind: model.EventUser, Text: "Survey the northern ridge"}, false, "Survey the northern ridge", unpaired)
	appendCodexMessage(session, model.Event{Kind: model.EventUser, Text: "Survey the southern ridge"}, false, "Survey the southern ridge", unpaired)

	if len(session.Events) != 2 || session.Events[0].Text != "Survey the northern ridge" || session.Events[1].Text != "Survey the southern ridge" {
		t.Fatalf("same-kind messages = %#v, want both distinct messages", session.Events)
	}
}

func TestAppendCodexMessageDistinguishesLongMessagesByMiddle(t *testing.T) {
	prefix := strings.Repeat("north", 600)
	suffix := strings.Repeat("south", 600)
	first := prefix + " crater-a " + suffix
	second := prefix + " crater-b " + suffix
	session := &model.Session{}
	unpaired := make(map[int]codexMessage)

	appendCodexMessage(session, model.Event{Kind: model.EventUser, Text: first}, false, first, unpaired)
	appendCodexMessage(session, model.Event{Kind: model.EventUser, Text: second}, false, second, unpaired)

	if len(session.Events) != 2 {
		t.Fatalf("events = %#v, want both long messages that differ only in the middle", session.Events)
	}
}

func TestAppendCodexMessageDoesNotDeduplicateBeyondWindow(t *testing.T) {
	session := &model.Session{}
	unpaired := make(map[int]codexMessage)
	appendCodexMessage(session, model.Event{Kind: model.EventUser, Text: "Repeat the survey"}, true, "Repeat the survey", unpaired)
	for index := range 16 {
		session.Events = append(session.Events, model.Event{Kind: model.EventThinking, Text: "Checkpoint " + strconv.Itoa(index)})
	}
	appendCodexMessage(session, model.Event{Kind: model.EventUser, Text: "Repeat the survey"}, false, "Repeat the survey", unpaired)

	if len(session.Events) != 18 || session.Events[len(session.Events)-1].Text != "Repeat the survey" {
		t.Fatalf("events outside the dedup window = %#v, want repeated message appended", session.Events)
	}
}

func TestLoadEventsSuppressesWrapperPreamble(t *testing.T) {
	path := filepath.Join("testdata", "rollout-wrapper-preamble.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventUser || session.Events[0].Text != "Calibrate the orbital beacon." {
		t.Fatalf("timeline events = %#v, want only the genuine task body", session.Events)
	}
}

func TestLoadEventsPreservesTaskSuffixAfterWrapperPreamble(t *testing.T) {
	path := filepath.Join("testdata", "rollout-mixed-wrapper-task.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"# Brief — Calibrate lunar telemetry\nKeep every sample.",
		"# Brief — Chart the crater route\nAvoid the southern ridge.",
	}
	if len(session.Events) != len(want) {
		t.Fatalf("timeline events = %#v, want %d task suffixes", session.Events, len(want))
	}
	for index, text := range want {
		if session.Events[index].Kind != model.EventUser || session.Events[index].Text != text {
			t.Errorf("timeline event %d = %#v, want user text %q", index, session.Events[index], text)
		}
	}
}

func TestCodexTimelineUserMessagePreservesOrdinaryTurns(t *testing.T) {
	for _, message := range []string{
		"Deliver the complete implementation of the orbital clock.",
		"Work from the task below to chart the lunar pass.",
	} {
		if got := codexTimelineUserMessage(message); got != message {
			t.Errorf("codexTimelineUserMessage(%q) = %q, want ordinary turn preserved", message, got)
		}
	}
}

func TestCodexTimelineUserMessageHandlesTruncatedTag(t *testing.T) {
	message := "<instructions>\nFictional wrapper text\n<"
	if got := codexTimelineUserMessage(message); got != "" {
		t.Fatalf("codexTimelineUserMessage() = %q, want empty truncated preamble", got)
	}
}

func TestCodexTimelineUserMessageStripsConcatenatedTags(t *testing.T) {
	message := strings.Repeat("<INSTRUCTIONS></INSTRUCTIONS>", 1_000) + "Chart the fictional moon."
	if got := codexTimelineUserMessage(message); got != "Chart the fictional moon." {
		t.Fatalf("codexTimelineUserMessage() = %q, want task after concatenated tags", got)
	}
}

func TestLoadEventsNestsInlineSubagentsAtSpawn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-subagents.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:01Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"thread-scout","agent_path":"/root/scout","kind":"started"}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"thread-mapper","agent_path":"/root/scout/mapper","kind":"started"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	mapper := &model.Session{ID: "thread-mapper", Title: "mapper", Agent: model.AgentCodex}
	scout := &model.Session{ID: "thread-scout", Title: "scout", Agent: model.AgentCodex, Subagents: []*model.Session{mapper}}
	session := &model.Session{Path: path, Agent: model.AgentCodex, Subagents: []*model.Session{scout}}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventSubagent || session.Events[0].Subagent != scout {
		t.Fatalf("root events = %#v", session.Events)
	}
	if len(scout.Events) != 1 || scout.Events[0].Kind != model.EventSubagent || scout.Events[0].Subagent != mapper {
		t.Fatalf("scout events = %#v", scout.Events)
	}
	if session.Events[0].RecordRef.Path != path || scout.Events[0].RecordRef.Path != path {
		t.Fatalf("subagent activity refs = root %q, child %q, want physical parent file %q", session.Events[0].RecordRef.Path, scout.Events[0].RecordRef.Path, path)
	}
}

func TestLoadEventsPopulatesCodexSubagentFromItsRollout(t *testing.T) {
	dir := t.TempDir()
	rootPath := filepath.Join(dir, "rollout-thread-root.jsonl")
	childPath := filepath.Join(dir, "rollout-thread-scout.jsonl")
	root := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:00Z","type":"session_meta","payload":{"id":"thread-root","session_id":"thread-root","cwd":"/workspace/starship"}}`,
		`{"timestamp":"2026-01-02T03:00:01Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"thread-scout","agent_path":"/root/scout","kind":"started"}}`,
	}, "\n") + "\n"
	child := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:00Z","type":"session_meta","payload":{"id":"thread-scout","session_id":"thread-root","thread_source":"subagent","agent_path":"/root/scout"}}`,
		`{"timestamp":"2026-01-02T03:00:01Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"thread-scout","agent_path":"/root/scout","kind":"started"}}`,
		`{"timestamp":"2026-01-02T03:00:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Inherited root prompt"}]}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"inter_agent_communication_metadata","payload":{"trigger_turn":true}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Message Type: NEW_TASK\nTask name: /root/scout\nSender: /root\nPayload:\nInspect the ridge"}]}}`,
		`{"timestamp":"2026-01-02T03:00:03Z","type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"Choose a route"}]}}`,
		`{"timestamp":"2026-01-02T03:00:04Z","type":"response_item","payload":{"type":"function_call","call_id":"call-read","name":"Read","arguments":"{\"path\":\"/workspace/starship/map.go\"}"}}`,
		`{"timestamp":"2026-01-02T03:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-read","output":"map ready"}}`,
		`{"timestamp":"2026-01-02T03:00:06Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The ridge is clear."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rootPath, []byte(root), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, []byte(child), 0o600); err != nil {
		t.Fatal(err)
	}
	parsedChild, err := testParser().ParseContext(t.Context(), childPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsedChild.Subagents) != 0 {
		t.Fatalf("child summary nested its inherited self: %#v", parsedChild.Subagents)
	}
	if parsedChild.Title != "scout" {
		t.Fatalf("child title = %q, want agent path label", parsedChild.Title)
	}
	session, err := testParser().ParseContext(t.Context(), rootPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 1 || session.Events[0].Kind != model.EventSubagent {
		t.Fatalf("root events = %#v, want subagent spawn", session.Events)
	}
	scout := session.Events[0].Subagent
	if scout == nil || scout.Path != childPath {
		t.Fatalf("spawn subagent = %#v, want rollout %q", scout, childPath)
	}
	wantKinds := []model.EventKind{model.EventUser, model.EventThinking, model.EventToolCall, model.EventToolResult, model.EventAssistantText}
	gotKinds := make([]model.EventKind, 0, len(scout.Events))
	for _, event := range scout.Events {
		gotKinds = append(gotKinds, event.Kind)
	}
	if !reflect.DeepEqual(gotKinds, wantKinds) || scout.Events[0].Text != "Inspect the ridge" {
		t.Fatalf("subagent events = %#v, want own nested timeline %v", scout.Events, wantKinds)
	}
}

func TestLoadEventsLinksEachSpawnOfOneAgentPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-root.jsonl")
	var lines []string
	for _, id := range []string{"scout-a", "scout-b"} {
		lines = append(lines, `{"timestamp":"2026-01-02T03:00:01Z","type":"event_msg","payload":{"type":"sub_agent_activity","agent_thread_id":"`+id+`","agent_path":"/root/scout","kind":"started"}}`)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex, Subagents: []*model.Session{
		{ID: "scout-b", Title: "scout", Path: path}, {ID: "scout-a", Title: "scout", Path: path},
	}}
	if err := testParser().loadEvents(t.Context(), session, false); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 2 || session.Events[0].Subagent.ID != "scout-a" || session.Events[1].Subagent.ID != "scout-b" {
		t.Fatalf("spawn events = %#v, want scout-a, then scout-b", session.Events)
	}
}

func TestCodexToolInputSummarizesPatchDiff(t *testing.T) {
	patch := "*** Begin Patch\n-old route\n+new route\n+extra beacon\n*** End Patch"
	if got := codexToolInput("apply_patch", patch); got != "+2 −1" {
		t.Fatalf("codexToolInput() = %q, want terse diff stat", got)
	}
}

func TestLoadEventsPreservesCodexPatchDetail(t *testing.T) {
	path := filepath.Join("testdata", "tool-detail", "rollout-tool-detail.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[0]
	if call.ToolInput != "+1 −1" {
		t.Fatalf("ToolInput = %q, want unchanged diff statistic", call.ToolInput)
	}
	want := "*** Begin Patch\n*** Update File: /workspace/lunar-lab/route.txt\n@@\n-ridge\n+valley\n*** End Patch"
	if call.Detail == nil || call.Detail.Diff != want {
		t.Fatalf("Detail = %#v, want unchanged patch body", call.Detail)
	}
}

func TestCodexPatchFilesNamesTouchedFiles(t *testing.T) {
	for _, test := range []struct {
		name  string
		patch string
		want  []string
	}{
		{name: "update", patch: "*** Begin Patch\n*** Update File: /workspace/orbit/route.go\n@@\n-a\n+b\n*** End Patch", want: []string{"route.go"}},
		{name: "add and delete", patch: "*** Begin Patch\n*** Add File: /workspace/a/new.txt\n+created\n*** Delete File: /workspace/b/old.txt\n*** End Patch", want: []string{"new.txt", "old.txt"}},
		{name: "rename ignores move target", patch: "*** Begin Patch\n*** Update File: /workspace/old/name.go\n*** Move to: /workspace/new/name.go\n@@\n-a\n+b\n*** End Patch", want: []string{"name.go"}},
		{name: "no headers", patch: "*** Begin Patch\n-a\n+b\n*** End Patch", want: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := codexPatchFiles(test.patch); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("codexPatchFiles() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestLoadEventsSummarizesApplyPatchByFilename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-patch.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call-edit","name":"apply_patch","input":"*** Begin Patch\n*** Update File: /workspace/orbit/route.go\n@@\n-ridge\n+valley\n*** End Patch"}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call-edit","output":"Exit code: 0\nWall time: 0 seconds\nOutput:\nSuccess. Updated the following files:\nM /workspace/orbit/route.go\n"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatalf("LoadEvents() error = %v", err)
	}
	call := session.Events[0]
	if call.ResultSummary != "route.go" {
		t.Fatalf("apply_patch ResultSummary = %q, want the touched filename instead of exit-code noise", call.ResultSummary)
	}
}

func TestLoadEventsPreservesCodexExecInputDetail(t *testing.T) {
	path := filepath.Join("testdata", "tool-detail", "rollout-tool-detail.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	want := "survey-route --all\nprintf 'done\\n'"
	call := session.Events[2]
	if call.ToolInput != want {
		t.Fatalf("ToolInput = %q, want unchanged command", call.ToolInput)
	}
	if call.Detail == nil || call.Detail.Input != want {
		t.Fatalf("Detail = %#v, want multiline command", call.Detail)
	}
}

func TestLoadEventsExtractsCommandFromCodexExecTool(t *testing.T) {
	path := filepath.Join("testdata", "tool-detail", "rollout-exec-tool.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 1 {
		t.Fatalf("events = %#v, want one exec call", session.Events)
	}
	call := session.Events[0]
	if call.ToolName != "exec_command" || call.ToolInput != "go test ./..." {
		t.Fatalf("tool call = %#v, want wrapped shell summarized as exec_command(go test ./...)", call)
	}
	if call.Detail == nil || call.Detail.Input != "go test ./..." {
		t.Fatalf("Detail = %#v, want extracted command", call.Detail)
	}
}

func TestLoadEventsResolvesNonShellCodexExecTool(t *testing.T) {
	path := filepath.Join("testdata", "tool-detail", "rollout-exec-update-plan.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 1 {
		t.Fatalf("events = %#v, want one update_plan call", session.Events)
	}
	call := session.Events[0]
	fullInput := `const r = await tools.update_plan({"plan":[{"step":"Chart the fictional ridge","status":"in_progress"}]}); text(r);`
	if call.ToolName != "update_plan" {
		t.Fatalf("ToolName = %q, want resolved update_plan", call.ToolName)
	}
	if call.ToolInput == fullInput || strings.Contains(call.ToolInput, "const r = await") {
		t.Fatalf("ToolInput = %q, want a short semantic hint or no preview", call.ToolInput)
	}
	if call.Detail == nil || call.Detail.Input != fullInput {
		t.Fatalf("Detail = %#v, want full wrapper input %q", call.Detail, fullInput)
	}
}

func TestLoadEventsResolvesOnlyOneExecutableNestedTool(t *testing.T) {
	path := filepath.Join("testdata", "tool-detail", "rollout-exec-call-sites.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 2 {
		t.Fatalf("events = %#v, want two exec calls", session.Events)
	}
	decoy, mixed := session.Events[0], session.Events[1]
	if decoy.ToolName != "exec_command" || decoy.ToolInput != "go test" || decoy.Detail == nil || decoy.Detail.Input != "go test" {
		t.Errorf("decoy wrapper = %#v, want the only executable call resolved as exec_command(go test)", decoy)
	}
	if mixed.ToolName != "exec" || mixed.ToolInput != "" || mixed.Detail == nil || !strings.Contains(mixed.Detail.Input, "tools.update_plan") || !strings.Contains(mixed.Detail.Input, "tools.exec_command") {
		t.Errorf("mixed wrapper = %#v, want unresolved exec with no raw-JS preview and full detail", mixed)
	}
}

func TestCodexExecToolRendersWrappedApplyPatch(t *testing.T) {
	wantDiff := "*** Begin Patch\n*** Update File: /workspace/orbit/route.go\n@@\n-old ridge\n+new ridge\n*** End Patch"
	for _, test := range []struct {
		name  string
		input string
	}{
		{name: "variable reference", input: `const patch = "*** Begin Patch\n*** Update File: /workspace/orbit/route.go\n@@\n-old ridge\n+new ridge\n*** End Patch"; text(await tools.apply_patch(patch));`},
		{name: "inline argument", input: `text(await tools.apply_patch("*** Begin Patch\n*** Update File: /workspace/orbit/route.go\n@@\n-old ridge\n+new ridge\n*** End Patch"));`},
	} {
		t.Run(test.name, func(t *testing.T) {
			preview, detail := codexExecToolPresentation(test.input)
			if preview != "+1 −1" {
				t.Errorf("preview = %q, want +1 −1", preview)
			}
			if detail == nil || detail.Diff != wantDiff {
				t.Errorf("Detail = %#v, want diff %q", detail, wantDiff)
			}
			if detail != nil && strings.Contains(detail.Input, "tools.apply_patch") {
				t.Errorf("Detail.Input = %q, want the diff envelope, not the raw JS wrapper", detail.Input)
			}
		})
	}
}

func TestCodexExecToolRejectsOversizedNestedName(t *testing.T) {
	input := "const r = await tools." + strings.Repeat("a", 97) + "({}); text(r);"
	if name, _, ok := codexExecTool(input); ok {
		t.Fatalf("codexExecTool() resolved oversized name %q", name)
	}
}

func TestCodexExecToolIgnoresToolsWithinUnicodeIdentifier(t *testing.T) {
	input := `const πtools = {exec_command: () => "local"}; πtools.exec_command({"cmd":"printf FICTIONAL_DECOY"}); const r = await tools.update_plan({"plan":[]}); text(r);`
	name, _, ok := codexExecTool(input)
	if !ok || name != "update_plan" {
		t.Fatalf("codexExecTool() = %q, %v, want only global update_plan call", name, ok)
	}
}

func TestCodexExecToolExtractsJavaScriptCommandStrings(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "unquoted key",
			input: `const r = await tools.exec_command({cmd:"go test ./...", workdir:"/x"}); text(r.output);`,
			want:  "go test ./...",
		},
		{
			name:  "quoted JSON key",
			input: `const r = await tools.exec_command({"cmd":"make"}); text(r.output);`,
			want:  "make",
		},
		{
			name:  "quoted JSON Unicode escape",
			input: `const r = await tools.exec_command({"cmd":"printf \uD83D\uDE80"}); text(r.output);`,
			want:  "printf 🚀",
		},
		{
			name:  "quoted JSON isolated surrogate",
			input: `const r = await tools.exec_command({"cmd":"printf \uD800"}); text(r.output);`,
			want:  "printf �",
		},
		{
			name:  "JavaScript hex escape",
			input: `const r = await tools.exec_command({cmd:"printf \xE9"}); text(r.output);`,
			want:  "printf é",
		},
		{
			name:  "multiline double quoted",
			input: `const r = await tools.exec_command({cmd:"make build\nprintf 'done'"}); text(r.output);`,
			want:  "make build\nprintf 'done'",
		},
		{
			name:  "braces and escaped quotes",
			input: `const r = await tools.exec_command({cmd:"printf \"{ridge}\" && printf '}'", workdir:"/x"}); text(r.output);`,
			want:  `printf "{ridge}" && printf '}'`,
		},
		{
			name:  "single quoted",
			input: `const r = await tools.exec_command({cmd:'printf \'{ridge}\''}); text(r.output);`,
			want:  `printf '{ridge}'`,
		},
		{
			name:  "backtick quoted",
			input: "const r = await tools.exec_command({cmd:`make build\\nprintf \\`{ridge}\\``}); text(r.output);",
			want:  "make build\nprintf `{ridge}`",
		},
		{
			name:  "escaped backtick interpolation",
			input: "const r = await tools.exec_command({cmd:`printf \\${target}`}); text(r.output);",
			want:  "printf ${target}",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			preview, detail := codexExecToolPresentation(test.input)
			if want := strings.SplitN(test.want, "\n", 2)[0]; preview != want {
				t.Errorf("preview = %q, want %q", preview, want)
			}
			if detail == nil || detail.Input != test.want {
				t.Errorf("Detail = %#v, want full command %q", detail, test.want)
			}
		})
	}
}

func TestCodexExecToolFallsBackForMalformedWrapper(t *testing.T) {
	input := `const r = await tools.exec_command({"cmd":); text(r.output);`
	if got := codexToolInput("exec", input); got != input {
		t.Fatalf("codexToolInput() = %q, want compact raw fallback", got)
	}
	if got := codexToolDetail("exec", input).Input; got != input {
		t.Fatalf("Detail.Input = %q, want pretty-input fallback", got)
	}
}

func TestCodexExecToolFallsBackForDynamicCommand(t *testing.T) {
	tests := []string{
		`const r = await tools.exec_command({workdir: ok ? "cmd" : "/tmp"}); text(r.output);`,
		`const r = await tools.exec_command({cmd:"go test " + target}); text(r.output);`,
		"const r = await tools.exec_command({cmd:`go test ${target}`}); text(r.output);",
		`const r = await tools.exec_command({cmd:"go test", cmd:null}); text(r.output);`,
		`const r = await tools.exec_command({cmd:"go test", workdir:}); text(r.output);`,
		`const r = await tools.exec_command({cmd:"go test", ...options}); text(r.output);`,
		`const r = await tools.exec_command({cmd:"go test", ["cmd"]:"stop"}); text(r.output);`,
		`const r = await tools.exec_command({cmd:"go test", ...ok ? {cmd:"stop"} : {}}); text(r.output);`,
		`const r = await tools.exec_command({cmd:"go test", broken:@}); text(r.output);`,
		`const r = await tools.exec_command({cmd:"go test"} && {cmd:"stop"}); text(r.output);`,
		"const r = await tools.exec_command({cmd:\"go test\nnext\"}); text(r.output);",
		"const r = await tools.exec_command({cmd:'go test\nnext'}); text(r.output);",
	}
	for _, input := range tests {
		preview, detail := codexExecToolPresentation(input)
		if want := strings.Join(strings.Fields(input), " "); preview != want {
			t.Errorf("preview for %q = %q, want raw fallback %q", input, preview, want)
		}
		if detail == nil || detail.Input != input {
			t.Errorf("Detail for %q = %#v, want raw wrapper fallback", input, detail)
		}
	}
}

func TestCodexExecToolDoesNotBorrowCommandFromComment(t *testing.T) {
	input := `const payload = makeArgs(); const r = await tools.exec_command(payload /* {"cmd":"printf FICTIONAL_DECOY"} */); text(r.output);`
	if command, ok := codexExecCommand(input); ok || command != "" {
		t.Fatalf("codexExecCommand() = %q, %v, want no command for indirect arguments", command, ok)
	}
	if got := codexToolInput("exec", input); got == "printf FICTIONAL_DECOY" {
		t.Fatalf("codexToolInput() borrowed comment JSON: %q", got)
	}
	if detail := codexToolDetail("exec", input); detail == nil || detail.Input != input {
		t.Fatalf("Detail = %#v, want full wrapper for audit", detail)
	}
}

func TestCodexExecToolFallsBackWithoutStringCommand(t *testing.T) {
	input := `const r = await tools.exec_command({}); text(r.output);`
	if got := codexToolInput("exec", input); got != input {
		t.Fatalf("codexToolInput() = %q, want raw fallback without cmd", got)
	}
	if got := codexToolDetail("exec", input).Input; got != input {
		t.Fatalf("Detail.Input = %q, want raw fallback without cmd", got)
	}
}

func TestCodexExecToolFallsBackForNullOrEmptyCommand(t *testing.T) {
	for _, input := range []string{
		`const r = await tools.exec_command({"cmd":null}); text(r.output);`,
		`const r = await tools.exec_command({"cmd":""}); text(r.output);`,
	} {
		if got := codexToolInput("exec", input); got != input {
			t.Errorf("codexToolInput(%q) = %q, want raw fallback", input, got)
		}
		if got := codexToolDetail("exec", input).Input; got != input {
			t.Errorf("Detail.Input for %q = %q, want raw fallback", input, got)
		}
	}
}

func TestLoadEventsPreservesCodexExecOutputDetail(t *testing.T) {
	path := filepath.Join("testdata", "tool-detail", "rollout-tool-detail.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[2]
	if call.ResultSummary != "exit 3" {
		t.Fatalf("ResultSummary = %q, want unchanged exit summary", call.ResultSummary)
	}
	want := "Process exited with code 3\nFinal output:\nroute blocked\nretry advised"
	if call.Detail == nil || call.Detail.Output != want {
		t.Fatalf("Detail = %#v, want newline-preserving output", call.Detail)
	}
}

func TestLoadEventsStripsCodexExecCompletedPreamble(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-exec-output.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call-exec","name":"exec","input":"const r = await tools.exec_command({\"cmd\":\"make build\"}); text(r.output);"}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call-exec","output":"Script completed\nWall time 2.1 seconds\nOutput:\nroute clear\nretry advised"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[0]
	if call.Detail == nil || call.Detail.Output != "route clear\nretry advised" {
		t.Fatalf("Detail.Output = %q, want preamble-free body", call.Detail.Output)
	}
	if call.ResultSummary != "route clear retry advised" {
		t.Fatalf("ResultSummary = %q, want body summary", call.ResultSummary)
	}
}

func TestLoadEventsPreservesCodexExecPreambleExit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-exec-failure.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call-exec","name":"exec","input":"const r = await tools.exec_command({\"cmd\":\"make build\"}); text(r.output);"}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call-exec","output":"Process exited with code 2\nWall time 0.2 seconds\nFinal output:\nbuild failed\nretry advised"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[0]
	if call.Detail == nil || call.Detail.Output != "build failed\nretry advised" {
		t.Fatalf("Detail.Output = %q, want preamble-free failure body", call.Detail.Output)
	}
	if call.ResultSummary != "exit 2" {
		t.Fatalf("ResultSummary = %q, want preserved preamble exit", call.ResultSummary)
	}
}

func TestLoadEventsStripsCodexWaitRunningPreamble(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-wait-output.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call-wait","name":"wait","input":"{\"cell_id\":\"17\"}"}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call-wait","output":"Script running with cell ID 17\nWall time 30 seconds\nOutput:\nstill running"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[0]
	if call.Detail == nil || call.Detail.Output != "still running" || call.ResultSummary != "still running" {
		t.Fatalf("wait call = %#v, want preamble-free output and summary", call)
	}
}

func TestCodexStripExecPreambleLeavesOrdinaryOutputUnchanged(t *testing.T) {
	output := "route clear\n  retry advised  "
	if got, _ := codexNormalizeExecOutput(output); got != output {
		t.Fatalf("codexNormalizeExecOutput() = %q, want exact ordinary output", got)
	}
}

func TestCodexStripExecPreambleKeepsHeaderLikeOutputWithoutWallTime(t *testing.T) {
	output := "Script completed\nimportant diagnostic\nOutput:\nroute clear"
	if got, _ := codexNormalizeExecOutput(output); got != output {
		t.Fatalf("codexNormalizeExecOutput() = %q, want non-preamble output unchanged", got)
	}
}

func TestCodexStripExecPreambleRequiresRunningCellID(t *testing.T) {
	output := "Script running with cell ID \nWall time 2.1 seconds\nOutput:\nroute clear"
	if got, _ := codexNormalizeExecOutput(output); got != output {
		t.Fatalf("codexNormalizeExecOutput() = %q, want invalid running header unchanged", got)
	}
}

func TestCodexStripExecPreambleAcceptsOpaqueRunningCellID(t *testing.T) {
	output := "Script running with cell ID cell-alpha-17\nWall time 2.1 seconds\nOutput:\nroute clear"
	if got, _ := codexNormalizeExecOutput(output); got != "route clear" {
		t.Fatalf("codexNormalizeExecOutput() = %q, want body for opaque cell ID", got)
	}
}

func TestCodexStripExecPreambleHandlesImmediateProcessOutput(t *testing.T) {
	output := "Process exited with code 2\nFinal output:\nbuild failed"
	if got, _ := codexNormalizeExecOutput(output); got != "build failed" {
		t.Fatalf("codexNormalizeExecOutput() = %q, want failure body", got)
	}
	if code, ok := codexExecPreambleExit(output); !ok || code != "2" {
		t.Fatalf("codexExecPreambleExit() = %q, %v, want 2, true", code, ok)
	}
}

func TestCodexToolDetailPrettyPrintsOtherInputs(t *testing.T) {
	detail := codexToolDetail("view_image", `{"path":"/workspace/lunar-lab/map.png","detail":"high"}`)
	want := "{\n  \"path\": \"/workspace/lunar-lab/map.png\",\n  \"detail\": \"high\"\n}"
	if detail == nil || detail.Input != want {
		t.Fatalf("codexToolDetail() = %#v, want pretty multiline input", detail)
	}
}

func TestCodexToolDetailLeavesDeepJSONRaw(t *testing.T) {
	input := `{"query":` + strings.Repeat("[", 100) + "0" + strings.Repeat("]", 100) + "}"
	detail := codexToolDetail("custom_tool", input)
	if detail == nil || detail.Input != input {
		t.Fatalf("codexToolDetail() expanded deeply nested input to %d bytes", len(detail.Input))
	}
}

func TestCodexPrettyInputReturnsUnboundedRawWhenGuardTrips(t *testing.T) {
	input := `{"payload":"` + strings.Repeat("x", 5_000) + `"}`

	if got := codexPrettyInput(input); got != input {
		t.Fatalf("codexPrettyInput() returned %d bytes, want unbounded %d-byte input", len(got), len(input))
	}
}

func TestCodexToolDetailPreservesRawInputWhitespace(t *testing.T) {
	input := "  custom call\n    indented body\n"
	detail := codexToolDetail("custom_tool", input)
	if detail == nil || detail.Input != input {
		t.Fatalf("codexToolDetail() = %#v, want exact raw input", detail)
	}
}

func TestCodexToolDetailPreservesEveryField(t *testing.T) {
	value := "start\n" + strings.Repeat("界", 5000) + "\nend"
	execInput, err := json.Marshal(map[string]string{"cmd": value})
	if err != nil {
		t.Fatal(err)
	}
	if got := codexToolDetail("exec_command", string(execInput)).Input; got != value {
		t.Fatalf("Input has %d runes, want %d", len([]rune(got)), len([]rune(value)))
	}
	if got := codexToolDetail("apply_patch", value).Diff; got != value {
		t.Fatalf("Diff has %d runes, want %d", len([]rune(got)), len([]rune(value)))
	}

	path := filepath.Join(t.TempDir(), "rollout-bounded-output.jsonl")
	call := map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type": "function_call", "call_id": "call-exec", "name": "exec_command",
			"arguments": string(execInput),
		},
	}
	result := map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type": "function_call_output", "call_id": "call-exec", "output": value,
		},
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
	session := &model.Session{Path: path, Agent: model.AgentCodex}
	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if got := session.Events[0].Detail.Output; got != value {
		t.Fatalf("Output has %d runes, want %d", len([]rune(got)), len([]rune(value)))
	}
}

func TestCodexResultAcceptsContentBlockOutput(t *testing.T) {
	output := json.RawMessage(`[{"type":"output_text","text":"Process exited with code 7\nFinal output:\nfailed"}]`)
	if got := codexResultSummary(codexOutputText(output)); got != "exit 7" {
		t.Fatalf("content-block result = %q, want exit summary", got)
	}
}

func TestCodexOutputTextPreservesBlockBoundaryNewlines(t *testing.T) {
	output := json.RawMessage(`[{"type":"output_text","text":"\nfirst\n"},{"type":"output_text","text":"second\n"}]`)
	if got := codexOutputText(output); got != "\nfirst\n\nsecond\n" {
		t.Fatalf("codexOutputText() = %q, want exact joined blocks", got)
	}
}

func TestLoadEventsDoesNotAttachCodexDetailWithoutCallID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-missing-call-id.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"survey-route\"}"}}`,
		`{"timestamp":"2026-01-02T03:00:02Z","type":"response_item","payload":{"type":"function_call_output","output":"unrelated output"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if output := session.Events[0].Detail.Output; output != "" {
		t.Fatalf("Detail.Output = %q, want unlinked result", output)
	}
}

const codexCompactedRecord = `{"timestamp":"2026-01-02T03:04:01Z","type":"compacted","payload":{"message":"","replacement_history":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Chart the ridge"}]},{"type":"compaction","encrypted_content":"opaque"}],"latest_token_usage_record":null,"window_id":"window-2","previous_window_id":"window-1","first_window_id":"window-1","window_number":2}}`

func TestLoadEventsRendersOneRowPerCodexCompaction(t *testing.T) {
	// Legacy rollouts follow the compacted record with a context_compacted
	// event, and paginated rollouts with a ContextCompaction item.
	for name, companion := range map[string]string{
		"legacy":    `{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"context_compacted"}}`,
		"paginated": `{"timestamp":"2026-01-02T03:04:01Z","type":"event_msg","payload":{"type":"item_completed","thread_id":"thread-root","turn_id":"turn-1","item":{"type":"ContextCompaction","id":"item-1"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout-compact.jsonl")
			if err := os.WriteFile(path, []byte(codexCompactedRecord+"\n"+companion+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session := &model.Session{Path: path, Agent: model.AgentCodex}

			if err := testParser().LoadEvents(context.Background(), session); err != nil {
				t.Fatal(err)
			}
			if len(session.Events) != 1 || session.Events[0].Kind != model.EventCompact || session.Events[0].RecordRef.Offset != 0 {
				t.Fatalf("events = %#v, want one compact boundary from the compacted record", session.Events)
			}
		})
	}
}

func TestLoadEventsRejectsSymlinkSwap(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.jsonl")
	linkPath := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(realPath, []byte(`{"type":"event_msg","payload":{"type":"user_message","message":"hidden"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := testParser().ParseContext(context.Background(), linkPath); err == nil {
		t.Fatal("ParseContext() accepted a symlinked session")
	}
	session := &model.Session{Path: linkPath, Agent: model.AgentCodex}
	if err := testParser().LoadEvents(context.Background(), session); err == nil {
		t.Fatal("LoadEvents() accepted a symlinked session")
	}
}

func TestCodexElideEncryptedPreservesShortAndPlainText(t *testing.T) {
	for _, input := range []string{
		"ordinary lunar telemetry",
		"gAAAAshort",
		"gAAAA" + strings.Repeat("a", 58),
	} {
		if got := codexElideEncrypted(input); got != input {
			t.Errorf("codexElideEncrypted(%q) = %q, want unchanged", input, got)
		}
	}
}

func TestCodexElideEncryptedReplacesFernetToken(t *testing.T) {
	token := "gAAAA" + strings.Repeat("a", 59)
	if got := codexElideEncrypted(token); got != "<encrypted 64 chars>" {
		t.Fatalf("codexElideEncrypted() = %q, want 64-character placeholder", got)
	}
}

func TestCodexElideEncryptedPreservesSurroundingJSON(t *testing.T) {
	token := "gAAAA" + strings.Repeat("Ab9_-", 12) + "=="
	input := `{"target":"/root/x","message":"` + token + `","plain":"visible"}`
	want := `{"target":"/root/x","message":"<encrypted 67 chars>","plain":"visible"}`
	got := codexElideEncrypted(input)
	if got != want {
		t.Fatalf("codexElideEncrypted() = %q, want %q", got, want)
	}
	if !json.Valid([]byte(got)) {
		t.Fatalf("codexElideEncrypted() produced invalid JSON: %q", got)
	}
}

func TestCodexElideEncryptedReplacesMultipleTokens(t *testing.T) {
	first := "gAAAA" + strings.Repeat("b", 59)
	second := "gAAAA" + strings.Repeat("C7_-", 15) + "="
	input := "gAAAAshort " + first + " between " + second + " done"
	want := "gAAAAshort <encrypted 64 chars> between <encrypted 66 chars> done"
	if got := codexElideEncrypted(input); got != want {
		t.Fatalf("codexElideEncrypted() = %q, want %q", got, want)
	}
}

func TestCodexElideEncryptedPreservesEmbeddedPrefix(t *testing.T) {
	input := "prefixgAAAA" + strings.Repeat("a", 59)
	if got := codexElideEncrypted(input); got != input {
		t.Fatalf("codexElideEncrypted() = %q, want embedded prefix unchanged", got)
	}
}

func TestLoadEventsElidesEncryptedToolInput(t *testing.T) {
	path := filepath.Join("testdata", "rollout-encrypted-payloads.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[0]
	for label, input := range map[string]string{
		"ToolInput":    call.ToolInput,
		"Detail.Input": call.Detail.Input,
	} {
		if !strings.Contains(input, `"target"`) || !strings.Contains(input, "/root/x") || !strings.Contains(input, "<encrypted 64 chars>") {
			t.Errorf("%s = %q, want target and encrypted placeholder", label, input)
		}
		if strings.Contains(input, "gAAAA") {
			t.Errorf("%s = %q, want encrypted token removed", label, input)
		}
		if !json.Valid([]byte(input)) {
			t.Errorf("%s = %q, want valid JSON", label, input)
		}
	}
}

func TestLoadEventsElidesEncryptedToolOutput(t *testing.T) {
	path := filepath.Join("testdata", "rollout-encrypted-payloads.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	call := session.Events[0]
	for label, output := range map[string]string{
		"Detail.Output": call.Detail.Output,
		"ResultSummary": call.ResultSummary,
	} {
		if !strings.Contains(output, "<encrypted 64 chars>") || !strings.Contains(output, "delivered") {
			t.Errorf("%s = %q, want encrypted placeholder and sibling status", label, output)
		}
		if strings.Contains(output, "gAAAA") {
			t.Errorf("%s = %q, want encrypted token removed", label, output)
		}
	}
}

func TestLoadEventsElidesEncryptedMessageText(t *testing.T) {
	path := filepath.Join("testdata", "rollout-encrypted-payloads.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	wantSibling := map[model.EventKind]string{
		model.EventUser:          `"sender":"/root/x"`,
		model.EventThinking:      `"phase":"planning"`,
		model.EventAssistantText: `"reply":"ready"`,
	}
	for kind, sibling := range wantSibling {
		var text string
		for _, event := range session.Events {
			if event.Kind == kind {
				text = event.Text
				break
			}
		}
		if !strings.Contains(text, "<encrypted 64 chars>") || !strings.Contains(text, sibling) {
			t.Errorf("%s text = %q, want encrypted placeholder and sibling field", kind, text)
		}
		if strings.Contains(text, "gAAAA") {
			t.Errorf("%s text = %q, want encrypted token removed", kind, text)
		}
	}
}

func TestLoadEventsPreservesPlaintextToolMessage(t *testing.T) {
	path := filepath.Join("testdata", "rollout-encrypted-payloads.jsonl")
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	want := `{"target":"/root/x","message":"Review the lunar route."}`
	for _, event := range session.Events {
		if event.Kind == model.EventToolCall && event.ToolName == "send_message" {
			if event.ToolInput != want {
				t.Fatalf("plaintext ToolInput = %q, want %q", event.ToolInput, want)
			}
			if event.Detail == nil || !strings.Contains(event.Detail.Input, "Review the lunar route.") {
				t.Fatalf("plaintext Detail.Input = %#v, want message preserved", event.Detail)
			}
			return
		}
	}
	t.Fatal("plaintext send_message tool call not found")
}

func TestLoadEventsPreservesDistinctEncryptedMessages(t *testing.T) {
	first := `{"encrypted_content":"gAAAA` + strings.Repeat("a", 59) + `"}`
	second := `{"encrypted_content":"gAAAA` + strings.Repeat("b", 59) + `"}`
	path := filepath.Join(t.TempDir(), "rollout-encrypted-mirrors.jsonl")
	content := strings.Join([]string{
		`{"timestamp":"2026-01-02T03:00:00.000Z","type":"event_msg","payload":{"type":"user_message","message":` + strconv.Quote(first) + `}}`,
		`{"timestamp":"2026-01-02T03:00:00.005Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + strconv.Quote(first) + `}]}}`,
		`{"timestamp":"2026-01-02T03:00:01.000Z","type":"event_msg","payload":{"type":"user_message","message":` + strconv.Quote(second) + `}}`,
		`{"timestamp":"2026-01-02T03:00:01.005Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + strconv.Quote(second) + `}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentCodex}

	if err := testParser().LoadEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 2 {
		t.Fatalf("encrypted messages = %#v, want two distinct events with mirrored copies coalesced", session.Events)
	}
	wantText := `{"encrypted_content":"<encrypted 64 chars>"}`
	for index, event := range session.Events {
		if event.Kind != model.EventUser || event.Text != wantText {
			t.Errorf("encrypted event %d = %#v, want elided user message", index, event)
		}
		wantTimestamp := time.Date(2026, 1, 2, 3, 0, index, 5_000_000, time.UTC)
		if !event.Timestamp.Equal(wantTimestamp) {
			t.Errorf("encrypted event %d timestamp = %v, want preferred mirror timestamp %v", index, event.Timestamp, wantTimestamp)
		}
	}
}

func segmentTokenLine(second string, total, last *tokenUsage) string {
	record := map[string]any{"timestamp": "2026-01-02T03:" + second + "Z", "type": "event_msg", "payload": map[string]any{"type": "token_count", "info": map[string]any{"total_token_usage": total, "last_token_usage": last}}}
	line, _ := json.Marshal(record)
	return string(line)
}

func TestParseCounterSegments(t *testing.T) {
	tokens := func(n int64) *tokenUsage { return &tokenUsage{InputTokens: n, TotalTokens: n} }
	for _, test := range []struct {
		name      string
		lines     []string
		want      int64
		requests  []int64
		aggregate []bool
	}{
		{"two clean segments", []string{segmentTokenLine("04:01", tokens(100), tokens(100)), segmentTokenLine("04:02", tokens(150), tokens(50)), segmentTokenLine("04:03", tokens(20), tokens(20)), segmentTokenLine("04:04", tokens(50), tokens(30))}, 200, []int64{100, 50, 20, 30}, nil},
		{"clean then unclean", []string{segmentTokenLine("04:01", tokens(100), tokens(100)), segmentTokenLine("04:02", tokens(20), tokens(20)), segmentTokenLine("04:03", tokens(50), nil)}, 150, []int64{100, 50}, []bool{false, true}},
		{"rewind baseline", []string{segmentTokenLine("04:01", tokens(100), tokens(100)), segmentTokenLine("04:02", tokens(80), tokens(20)), segmentTokenLine("04:03", tokens(90), tokens(10))}, 130, []int64{100, 20, 10}, nil},
		{"later duplicate", []string{segmentTokenLine("04:01", tokens(100), tokens(100)), segmentTokenLine("04:02", tokens(20), tokens(20)), segmentTokenLine("04:03", tokens(20), tokens(20)), segmentTokenLine("04:04", tokens(30), tokens(10))}, 130, []int64{100, 20, 10}, nil},
		{"missing restart last", []string{segmentTokenLine("04:01", tokens(100), tokens(100)), segmentTokenLine("04:02", tokens(20), nil)}, 120, []int64{100, 20}, []bool{false, true}},
		{"invalid restart last", []string{segmentTokenLine("04:01", tokens(100), tokens(100)), segmentTokenLine("04:02", tokens(20), tokens(-1))}, 120, []int64{100, 20}, []bool{false, true}},
		{"invalid field subtraction", []string{segmentTokenLine("04:01", tokens(100), tokens(100)), segmentTokenLine("04:02", tokens(20), &tokenUsage{InputTokens: 10, CachedInputTokens: 1, TotalTokens: 10})}, 120, []int64{100, 20}, []bool{false, true}},
		{"replay then reset", []string{`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-child","thread_source":"subagent"}}`, segmentTokenLine("04:01.100", tokens(100), tokens(100)), segmentTokenLine("04:01.200", tokens(80), tokens(20)), segmentTokenLine("04:02", tokens(110), tokens(30)), segmentTokenLine("04:03", tokens(20), tokens(20))}, 50, []int64{30, 20}, nil},
		{"replay only", []string{`{"timestamp":"2026-01-02T03:04:00Z","type":"session_meta","payload":{"id":"thread-child","thread_source":"subagent"}}`, segmentTokenLine("04:01.100", tokens(100), tokens(100)), segmentTokenLine("04:01.200", tokens(200), tokens(100))}, 0, nil, nil},
		{"zero request", []string{segmentTokenLine("04:01", tokens(50), &tokenUsage{}), segmentTokenLine("04:02", tokens(100), tokens(100))}, 100, []int64{100}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := parseTieredSession(t, test.lines...)
			if got := session.TotalUsage().TotalTokens(); got != test.want {
				t.Fatalf("tokens = %d, want %d", got, test.want)
			}
			if len(session.Requests) != len(test.requests) {
				t.Fatalf("requests = %#v", session.Requests)
			}
			for i, request := range session.Requests {
				aggregate := len(test.aggregate) > 0 && test.aggregate[i]
				if request.Usage.InputTokens != test.requests[i] || (request.Offset < 0) != aggregate {
					t.Fatalf("request %d = %#v", i, request)
				}
			}
		})
	}
}

func TestLoadEventsAcrossCounterSegments(t *testing.T) {
	for _, unclean := range []bool{false, true} {
		t.Run(strconv.FormatBool(unclean), func(t *testing.T) {
			tokens := func(n int64) *tokenUsage { return &tokenUsage{InputTokens: n, TotalTokens: n} }
			last := tokens(10)
			if unclean {
				last = nil
			}
			session := parseTieredSession(t,
				`{"timestamp":"2026-01-02T03:04:06Z","type":"event_msg","payload":{"type":"agent_message","message":"First route"}}`,
				segmentTokenLine("04:07", tokens(100), tokens(100)),
				`{"timestamp":"2026-01-02T03:04:08Z","type":"event_msg","payload":{"type":"agent_message","message":"Second route"}}`,
				segmentTokenLine("04:09", tokens(20), tokens(20)),
				`{"timestamp":"2026-01-02T03:04:10Z","type":"event_msg","payload":{"type":"agent_message","message":"Final route"}}`,
				segmentTokenLine("04:11", tokens(30), last),
			)
			if err := tieredTestParser().LoadEvents(context.Background(), session); err != nil {
				t.Fatal(err)
			}
			if len(session.Events) != 3 {
				t.Fatalf("events = %#v, want only three physical replies", session.Events)
			}
			var rowUSD float64
			for i, event := range session.Events {
				if event.Kind != model.EventAssistantText {
					t.Fatalf("event %d = %#v, want reply", i, event)
				}
				if wantPriced := i == 0 || !unclean; event.Priced != wantPriced || (event.Usage != nil) != wantPriced {
					t.Fatalf("event %d = %#v, priced want %v", i, event, wantPriced)
				}
				rowUSD += event.Cost.Total()
			}
			var aggregateUSD float64
			for _, request := range session.Requests {
				if request.Offset < 0 {
					aggregateUSD += request.USD
				}
			}
			if math.Abs(rowUSD+aggregateUSD-session.Cost.USD) > 1e-12 {
				t.Fatalf("row USD %g + aggregate USD %g != session USD %g", rowUSD, aggregateUSD, session.Cost.USD)
			}
		})
	}
}

func TestParseCounterSegmentsPreservesModelAttribution(t *testing.T) {
	usage := func(input, cache, output, reasoning int64) *tokenUsage {
		return &tokenUsage{InputTokens: input, CachedInputTokens: cache, OutputTokens: output, ReasoningOutputTokens: reasoning, TotalTokens: input + output}
	}
	session := parseTieredSession(t,
		segmentTokenLine("04:06", usage(100, 40, 20, 5), usage(100, 40, 20, 5)),
		`{"timestamp":"2026-01-02T03:04:07Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		segmentTokenLine("04:08", usage(60, 30, 10, 4), usage(20, 10, 4, 2)),
		segmentTokenLine("04:09", usage(80, 40, 14, 6), nil),
		`{"timestamp":"2026-01-02T03:04:10Z","type":"turn_context","payload":{"model":"gpt-5.6"}}`,
		segmentTokenLine("04:11", usage(10, 5, 2, 1), usage(10, 5, 2, 1)),
	)
	want := []model.Usage{
		{Model: "gpt-5.6", InputTokens: 110, CacheReadTokens: 45, OutputTokens: 22, InputIncludesCacheRead: true},
		{Model: "gpt-5.4", InputTokens: 40, CacheReadTokens: 20, OutputTokens: 8, InputIncludesCacheRead: true},
	}
	if !reflect.DeepEqual(usageByModel(session), want) {
		t.Fatalf("usage = %#v, want %#v", usageByModel(session), want)
	}
	if len(session.Requests) != 3 {
		t.Fatalf("requests = %#v, want clean, aggregate, clean", session.Requests)
	}
	for i, request := range session.Requests {
		if (request.Offset < 0) != (i == 1) || request.Usage.Model != []string{"gpt-5.6", "gpt-5.4", "gpt-5.6"}[i] ||
			request.Usage.InputTokens != []int64{100, 40, 10}[i] {
			t.Fatalf("request %d = %#v", i, request)
		}
	}
	if session.Requests[0].Offset >= session.Requests[2].Offset {
		t.Fatalf("request offsets out of file order: %#v", session.Requests)
	}
}
