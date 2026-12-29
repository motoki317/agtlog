package pi_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/pi"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func parse(t *testing.T, log string) *model.Session {
	t.Helper()
	path := filepath.Join(t.TempDir(), "watch.jsonl")
	write(t, path, log)
	s := pi.NewSource(cost.NewCalculator(cost.Table{"blue": {Input: 1, Tiers: []cost.PriceTier{{Threshold: 20, Input: 3}}}}), nil, "")
	session, err := s.ParseContext(t.Context(), path)
	if err != nil || session == nil {
		t.Fatalf("parse: %v, %v", session, err)
	}
	if err := s.LoadNodeEvents(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestBranchesAndBilling(t *testing.T) {
	s := parse(t, `{"type":"session","version":3,"id":"deck","cwd":"/port/reef","timestamp":"2026-01-02T03:00:00Z"}
{"type":"message","id":"a","parentId":null,"message":{"role":"user","content":"First watch"}}
{"type":"session_info","id":"b","parentId":"a","name":"Old title"}
{"type":"message","id":"c","parentId":"b","timestamp":"2026-01-02T03:05:00Z","message":{"role":"assistant","model":"blue","responseModel":"served","content":[{"type":"thinking","thinking":"Check"},{"type":"text","text":"Steady"}],"usage":{"input":60,"output":20,"reasoning":6,"cacheRead":30,"cacheWrite":10,"cacheWrite1h":4,"cost":{"total":0.25}}}}
{"type":"session_info","id":"d","parentId":"c","name":"Reef watch"}
{"type":"model_change","id":"e","parentId":"d","modelId":"blue"}
{"type":"branch_summary","id":"f","parentId":"a","summary":"First route","usage":{"input":2,"cost":{"total":0}}}
{"type":"compaction","id":"g","parentId":"f","tokensBefore":99,"summary":"Both routes","usage":{"input":40}}
{"type":"usage","id":"h","parentId":"g","model":"blue","kind":"cache_warm","usage":{"input":3,"cost":{"total":0,"totalFromProvider":true}}}
{"type":"message","id":"i","parentId":"h","message":{"role":"toolResult","toolName":"probe","usage":{"output":1}}}
{"type":"branch_summary","id":"j","parentId":"i","fromHook":true,"summary":"Custom","usage":{"input":2,"cost":{"total":0.5}}}`)
	if s.Title != "Reef watch" || s.Project != "reef" || s.Steps() != 2 || s.UpdatedAt.Sub(s.StartedAt) != 5*time.Minute {
		t.Fatalf("summary: %+v", s)
	}
	if len(s.Requests) != 6 || s.Cost.USD != 42.75 || len(s.Cost.MissingPricingModels) != 1 {
		t.Fatalf("requests: %+v, cost: %+v", s.Requests, s.Cost)
	}
	first := s.Requests[0]
	if first.Unix != s.UpdatedAt.Unix() || first.Usage.Model != "served" || first.Usage.PromptTokens() != 100 || first.Usage.FlowTokens() != 90 || first.Usage.CacheCreation5mTokens != 6 || first.Usage.CacheCreation1hTokens != 4 {
		t.Errorf("assistant: %+v", first)
	}
	if u := s.Requests[2].Usage; u.Model != "blue" || !u.Aggregate || u.ContextTokens() != 0 {
		t.Errorf("compaction: %+v", u)
	}
	if s.Requests[4].Usage.Model != "" || s.Requests[5].Usage.Model != "" {
		t.Errorf("invented a tool or extension model: %+v", s.Requests)
	}
	var billed, branches, compact int
	for _, e := range s.Events {
		if e.Kind == model.EventSystem && strings.Contains(e.Text, "Branch switch") {
			branches++
		}
		if e.Kind == model.EventCompact && e.Usage == nil && e.ContextBefore == 99 && e.ContextAfter == 0 && e.CompactTrigger == "" {
			compact++
		}
		if e.Usage != nil {
			r := s.Requests[billed]
			if !reflect.DeepEqual(*e.Usage, r.Usage) || e.Cost.Total() != r.USD || e.Priced != (billed != 4) || e.RecordRef.Offset != r.Offset {
				t.Errorf("billed event %d = %+v, request %+v", billed, e, r)
			}
			billed++
		}
	}
	if branches != 1 || compact != 1 || billed != len(s.Requests) {
		t.Errorf("branches %d compact %d billed %d", branches, compact, billed)
	}
}

func TestInlineMessagesSurviveCloningAndCache(t *testing.T) {
	const messages = `{"type":"message","id":"answer","parentId":null,"timestamp":"2026-01-02T03:01:00Z","message":{"role":"assistant","model":"lamp","content":[{"type":"toolCall","name":"subagent","id":"start"}],"usage":{"input":1,"cost":{"total":1}}}}
{"type":"label","id":"mark","parentId":"answer"}
{"type":"message","id":"group","parentId":"mark","timestamp":"2026-01-02T03:02:00Z","message":{"role":"toolResult","toolName":"subagent","toolCallId":"start","details":{"results":[{"agent":"lens","task":"Watch","usage":{"input":200},"messages":[{"role":"assistant","timestamp":1767322891000,"usage":{"input":2,"cost":{"total":2}}},{"role":"toolResult","toolName":"subagent","toolCallId":"wick","details":{"results":[{"agent":"wick","messages":[{"role":"assistant","content":[{"type":"text","text":"Dawn"}],"usage":{"input":4,"cost":{"total":4}}}]}]}}]},{"agent":"bell","messages":[{"role":"assistant","usage":{"input":8,"cost":{"total":8}}}]}]}}}`
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.jsonl"), `{"type":"session","id":"original","version":3,"timestamp":"2026-01-02T03:00:00Z"}`+"\n"+messages)
	clone := strings.Replace(messages, `"parentId":"mark"`, `"parentId":"answer"`, 1)
	write(t, filepath.Join(dir, "b.jsonl"), `{"type":"session","id":"clone","version":3,"timestamp":"2026-01-02T03:04:00Z","parentSession":"absent"}`+"\n"+clone)
	registry := source.NewRegistry([]source.Source{pi.NewSource(cost.Calculator{}, []string{dir}, "")}, source.Options{CacheDir: t.TempDir()})
	for range 2 {
		sessions, err := registry.Discover(t.Context())
		if err != nil || len(sessions) != 2 {
			t.Fatalf("discovery: %v, %v", sessions, err)
		}
		var tokens int64
		var usd float64
		for _, s := range sessions {
			if s.DescendantAgentCount() != 3 || s.TotalUsage().TotalTokens() != 15 || s.TotalCost().USD != 15 {
				t.Fatalf("children or gross usage: %+v", s)
			}
			tokens += s.OwnedUsage().TotalTokens()
			usd += s.OwnedCost().USD
			lens := s.Subagents[0]
			wick := lens.Subagents[0]
			if err := registry.LoadNodeDetail(t.Context(), wick); err != nil || len(wick.Events) != 1 || wick.Events[0].Text != "Dawn" {
				t.Fatalf("direct inline detail: %+v, %v", wick, err)
			}
			raw, err := source.ReadRecord(t.Context(), wick.Events[0].RecordRef)
			if err != nil || !strings.HasPrefix(string(raw), `{"type":"message","id":"group"`) {
				t.Fatalf("inline raw: %s, %v", raw, err)
			}
			registry.ReleaseNodeDetail(wick)
			if err := registry.LoadNodeDetail(t.Context(), s); err != nil || len(wick.Events) != 1 || lens.SpawnCallID != "start" || !slices.ContainsFunc(lens.Events, func(e model.Event) bool { return e.Subagent == wick }) {
				t.Fatalf("parent load did not link nested child: %v, %+v", err, lens.Events)
			}
		}
		if tokens != 15 || usd != 15 {
			t.Fatalf("owned %d tokens, $%f", tokens, usd)
		}
	}
}

func TestLegacyAndRewrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.jsonl")
	const prompt = `{"type":"message","message":{"role":"user","content":"Old watch"}}`
	const log = `{"type":"session","id":"seed"}` + "\r\n" + `{"type":"message","message":{"role":"hookMessage","content":"Alert"}}
not json
` + prompt
	s := pi.NewSource(cost.Calculator{}, nil, "")
	write(t, path, prompt+"\n"+log)
	if session, err := s.ParseContext(t.Context(), path); session != nil || err != nil {
		t.Fatalf("accepted unrelated JSONL: %v, %v", session, err)
	}
	write(t, path, log)
	session, err := s.ParseContext(t.Context(), path)
	if err != nil || session == nil || session.Title != "Old watch" || session.SourceSize != int64(len(log)) {
		t.Fatalf("legacy: %+v, %v", session, err)
	}
	write(t, path, log+"\n"+prompt)
	if err := s.LoadNodeEvents(t.Context(), session); err != nil || len(session.Events) != 2 || !session.Events[0].Harness {
		t.Fatalf("bounded detail: %+v, %v", session.Events, err)
	}
	ref := session.Events[1].RecordRef
	write(t, path, strings.Replace(log, "Old watch", "New watch", 1))
	if err := s.LoadNodeEvents(t.Context(), session); !errors.Is(err, source.ErrRecordChanged) {
		t.Fatalf("rewrite accepted: %v", err)
	}
	if _, err := source.ReadRecord(t.Context(), ref); !errors.Is(err, source.ErrRecordChanged) {
		t.Fatalf("stale raw: %v", err)
	}
}

func TestToolResultsStayWithTheirCalls(t *testing.T) {
	s := parse(t, `{"type":"session","id":"tools","version":2}
{"type":"message","id":"a","parentId":null,"timestamp":"2026-01-02T00:01:00Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"shell","name":"bash","arguments":{"command":"test -s lamp"}},{"type":"toolCall","id":"patch","name":"edit","arguments":{"path":"lamp"}},{"type":"toolCall","id":"save","name":"write","arguments":{"path":"bell","content":"gold"}},{"type":"toolCall","id":"other","name":"bash"}]}}
{"type":"message","id":"b","timestamp":"2026-01-02T00:01:03Z","message":{"role":"toolResult","toolName":"edit","toolCallId":"patch","details":{"patch":"-red\n+green"}}}
{"type":"message","id":"c","parentId":"b","message":{"role":"toolResult","toolName":"bash","toolCallId":"shell","isError":true,"durationMs":32,"content":"fog\n\nCommand exited with code 7"}}
{"type":"message","id":"d","parentId":"c","message":{"role":"assistant","content":[{"type":"toolCall","id":"echo","name":"bash"}]}}
{"type":"message","id":"e","parentId":"d","message":{"role":"toolResult","toolName":"bash","toolCallId":"echo","content":"Command exited with code 7"}}
{"type":"message","id":"f","parentId":null,"message":{"role":"toolResult","toolName":"bash","toolCallId":"other","content":"different branch"}}`)
	if s.HasError || s.Steps() != 5 || len(s.Events) < 7 {
		t.Fatalf("tool activity: %+v", s)
	}
	bash, edit, write, unanswered, echo := s.Events[0], s.Events[1], s.Events[2], s.Events[3], s.Events[6]
	if bash.Detail.Input != "test -s lamp" || bash.ResultSummary != "Exit 7" || bash.Duration != 32*time.Millisecond || !strings.HasPrefix(bash.Detail.Output, "fog") || echo.ResultSummary != "Completed" || unanswered.ResultSummary != "" {
		t.Errorf("shell calls: %+v, %+v, %+v", bash, echo, unanswered)
	}
	if edit.Detail.Diff != "-red\n+green" || edit.Duration != 3*time.Second || write.Detail.Diff != "+gold" {
		t.Errorf("edit %+v, write %+v", edit, write)
	}
}

func TestErrorsAndPromptSources(t *testing.T) {
	s := parse(t, `{"type":"session","id":"retry"}
{"type":"message","message":{"role":"system","sections":{"intro":"Beacon","gone":null,"deck":"Steps"}}}
{"type":"custom_message","display":false,"content":"Watch the tide"}
{"type":"message","message":{"role":"bashExecution","command":"test -s bell","output":"quiet","exitCode":1,"excludeFromContext":true}}
{"type":"message","message":{"role":"user","content":[{"type":"text","text":"<system-reminder>skip</system-reminder>Light"},{"type":"image","data":"opaque"}]}}
{"type":"session_info","name":"Temporary"}
{"type":"session_info"}
{"type":"message","message":{"role":"assistant","model":"blue","content":[],"stopReason":"error","errorMessage":"Overloaded","usage":{"input":0,"cost":{"total":0}}}}
{"type":"context_edit","targetId":"bad","replacement":null}`)
	if !s.HasError || s.Title != "Light" || s.Steps() != 2 || len(s.Requests) != 0 || len(s.Events) != 6 {
		t.Fatalf("summary: %+v", s)
	}
	for i, text := range []string{"Beacon\n\nSteps", "Watch the tide", "!!test -s bell\nquiet\nExit 1", "Light", "API error: Overloaded", "Context edit: removed bad"} {
		if e := s.Events[i]; e.Text != text || e.Harness != (i < 3) {
			t.Errorf("event %d: %+v", i, e)
		}
	}
}

func TestBadUsageDoesNotHideContent(t *testing.T) {
	s := parse(t, `{"type":"session","id":"interrupted"}
{"type":"usage","usage":{"output":-1}}
{"type":"usage","usage":{"input":3,"cost":{"total":-1}}}
{"type":"message","message":{"role":"assistant","usage":{"input":2,"cacheWrite":3,"cacheWrite1h":4},"content":[{"type":"text","text":"Partial"}],"stopReason":"aborted"}}
{"type":"message","message":{"role":"assistant","usage":{"cost":{"total":0.5}},"content":[]}}`)
	if s.HasError || len(s.Requests) != 1 || s.Cost.USD != 0.5 || len(s.Events) != 3 || s.Events[0].Text != "Partial" || s.Events[1].Text != "Aborted" || s.Events[2].Kind != model.EventUsage || s.Events[2].Cost.Total() != 0.5 {
		t.Fatalf("session: %+v", s)
	}
}

func TestCombinedUsageDoesNotSelectAPriceTier(t *testing.T) {
	s := parse(t, `{"type":"session","id":"billing"}
{"type":"message","message":{"role":"toolResult","model":"blue","usage":{"input":40}}}
{"type":"usage","kind":"subagent","model":"blue","usage":{"input":40}}
{"type":"usage","kind":"extension","model":"blue","usage":{"input":40}}
{"type":"usage","kind":"cache_warm","model":"blue","usage":{"input":40}}`)
	if len(s.Requests) != 4 || s.Cost.USD != 240 {
		t.Errorf("ledger: %d entries, $%g, want 4 and $240", len(s.Requests), s.Cost.USD)
	}
	var contexts []int64
	for _, event := range s.Events {
		if event.Usage != nil {
			contexts = append(contexts, event.Usage.PromptTokens())
		}
	}
	if !slices.Equal(contexts, []int64{0, 0, 0, 40}) {
		t.Errorf("prompt sizes = %v, want [0 0 0 40]", contexts)
	}
}

func TestNestedToolsAppearInOuterOutputOnly(t *testing.T) {
	token := "gAAAA" + strings.Repeat("a", 70)
	s := parse(t, `{"type":"session","id":"code"}
{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","name":"codemode","id":"run"}]}}
{"type":"message","message":{"role":"toolResult","toolName":"codemode","toolCallId":"run","content":"Outer output","nestedCalls":{"complete":false,"calls":[{"name":"mcp_watch","arguments":{"station":"pier"},"status":"ok"},{"name":"mcp_bell","status":"error","error":"No signal `+token+`"},{"name":"slow","argumentsBytes":9000,"status":"unfinished"}]}}}`)
	if s.Steps() != 1 || len(s.Events) != 2 {
		t.Fatalf("steps %d, events %d", s.Steps(), len(s.Events))
	}
	out := s.Events[0].Detail.Output
	for _, want := range []string{"Outer output", "mcp_watch", "station", "pier", "ok", "mcp_bell", "error", "No signal", "<encrypted", "slow", "unfinished", "9000"} {
		if !strings.Contains(out, want) || strings.Contains(out, token) {
			t.Fatalf("missing %q or unelided text in %q", want, out)
		}
	}
}

func TestToolUsageOnlyWhenChildrenHaveNoRequests(t *testing.T) {
	s := parse(t, `{"type":"session","id":"nested"}
{"type":"message","message":{"role":"toolResult","toolName":"subagent","usage":{"input":6,"cost":{"total":6}},"details":{"results":[{"messages":[{"role":"toolResult","toolName":"subagent","usage":{"input":6,"cost":{"total":6}},"details":{"results":[{"messages":[{"role":"assistant","usage":{"input":6,"cost":{"total":6}}}]}]}}]}]}}}
{"type":"message","message":{"role":"toolResult","toolName":"subagent","usage":{"input":4,"cost":{"total":4}},"details":{"results":[{"messages":[{"role":"assistant","usage":{"input":0}}]}]}}}`)
	var events int64
	for n := range s.Tree() {
		for _, e := range n.Events {
			if e.Usage != nil {
				events += e.Usage.TotalTokens()
			}
		}
	}
	if s.TotalUsage().TotalTokens() != 10 || s.TotalCost().USD != 10 || events != 10 || len(s.Requests) != 1 || s.Requests[0].USD != 4 {
		t.Fatalf("tree %d tokens, $%g, timeline %d tokens, want 10 each and only $4 on parent", s.TotalUsage().TotalTokens(), s.TotalCost().USD, events)
	}
}
