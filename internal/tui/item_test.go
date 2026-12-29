package tui

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/claude"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

func newTestItem(event model.Event, agent model.AgentKind, path []string, width, height int, styles styles) *itemView {
	return newItemView(event, agent, path, width, height, styles, event.Timestamp)
}

func TestOpenItemFollowsRootLiveUpdate(t *testing.T) {
	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	running := []byte(`{"status":"running","padding":"` + strings.Repeat("x", 300) + `"}`)
	recordRef := writeRawRecord(t, running)
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: recordRef.Path, Project: "starship", Title: "Plan route",
		Events: []model.Event{
			{Kind: model.EventUser, Text: "Check the route"},
			{Timestamp: now.Add(-5 * time.Minute), Kind: model.EventToolCall, CallID: "call-route", ToolName: "Bash", ToolInput: "check-route", RecordRef: recordRef, Detail: &model.ToolDetail{Input: "check-route", Output: "running"}},
		},
	}
	m := newModelWithClock([]*model.Session{root}, nil, func() time.Time { return now })
	m, raw := step(send(m, tea.WindowSizeMsg{Width: 80, Height: 10}, "enter"), "enter")
	m = send(m, raw(), row(last))
	before := m.detail.(*itemView)
	oldOffset := before.offset
	oldGeneration := before.generation
	if oldOffset == 0 {
		t.Fatal("the fixture must scroll")
	}

	finished := []byte(`{"status":"finished","padding":"` + strings.Repeat("y", 300) + `"}`)
	if err := os.WriteFile(recordRef.Path, append(finished, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	finishedRef := model.RecordRef{Path: recordRef.Path, Length: int64(len(finished)), Digest: sha256.Sum256(finished)}
	replacement := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: recordRef.Path, Project: "voyage", Title: "Plan updated route",
		Events: []model.Event{
			{Kind: model.EventUser, Text: "Check the route"},
			{Timestamp: now.Add(-7 * time.Minute), Kind: model.EventToolCall, CallID: "call-route", ToolName: "Bash", ToolInput: "check-route", RecordRef: finishedRef, Detail: &model.ToolDetail{Input: "check-route", Output: "finished"}},
		},
	}
	m, cmd := step(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	if cmd == nil {
		t.Fatal("live refresh did not re-request the visible raw record")
	}
	firstRawCmd := cmd
	m, cmd = step(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	if cmd == nil {
		t.Fatal("second live refresh did not re-request the visible raw record")
	}
	m = send(m, firstRawCmd())
	if item := m.detail.(*itemView); !item.rawLoading || strings.Contains(itemLinesText(item.lines()), "finished\",") {
		t.Fatalf("refreshed item accepted generation %d into generation %d", oldGeneration+1, item.generation)
	}
	m = send(m, cmd())

	view := ansi.Strip(m.View().Content)
	item, ok := m.detail.(*itemView)
	if !ok || len(m.detailStack) != 1 {
		t.Fatalf("live update left screen=%T stack=%d, want refreshed item", m.detail, len(m.detailStack))
	}
	if item.offset != oldOffset {
		t.Fatalf("refreshed item offset = %d, want %d", item.offset, oldOffset)
	}
	for _, want := range []string{"‹ back  Bash ─", "─ voyage › Plan updated route ─"} {
		if !strings.Contains(view, want) {
			t.Fatalf("refreshed item missing %q:\n%s", want, view)
		}
	}
	content := itemLinesText(item.lines())
	for _, want := range []string{"finished", "\nRaw\n", "relative time  7m", `"status": "finished"`} {
		if !strings.Contains(content, want) {
			t.Fatalf("refreshed item content missing %q:\n%s", want, content)
		}
	}
	if strings.Contains(content, "running") {
		t.Fatalf("refreshed item retained stale output:\n%s", content)
	}
}

func TestOpenItemFallsBackWhenEventDisappears(t *testing.T) {
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl",
		Events: []model.Event{
			{Kind: model.EventUser, Text: "Check the route"},
			{Kind: model.EventToolCall, CallID: "call-route", ToolName: "Bash", ToolInput: "check-route"},
		},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, "enter", "down", "down", "enter")

	replacement := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl",
		Events: []model.Event{{Kind: model.EventUser, Text: "Check the route"}},
	}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})

	if detailStateFromScreen(t, m.detail).session != replacement || len(m.detailStack) != 0 {
		t.Fatalf("removed item event left screen=%T stack=%d, want refreshed root detail", m.detail, len(m.detailStack))
	}
}

func TestEnterOnToolOpensFullItemView(t *testing.T) {
	input := make([]string, detailPreviewLineCap+2)
	diff := make([]string, detailPreviewLineCap+2)
	output := make([]string, detailPreviewLineCap+2)
	for index := range input {
		input[index] = fmt.Sprintf("command-%02d", index)
		diff[index] = fmt.Sprintf("+route-%02d", index)
		output[index] = fmt.Sprintf("result-%02d", index)
	}
	session := &model.Session{
		ID: "lunar", Agent: model.AgentCodex, Project: "starship", Title: "Plan route",
		Events: []model.Event{
			{Kind: model.EventUser, Text: "Update the route"},
			{Kind: model.EventToolCall, ToolName: "exec_command", ToolInput: "check route", Detail: &model.ToolDetail{
				Input: strings.Join(input, "\n"), Diff: strings.Join(diff, "\n"), Output: strings.Join(output, "\n"),
			}},
		},
	}
	m := NewModel([]*model.Session{session}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 140}, "enter", "enter")

	view := ansi.Strip(m.View().Content)
	if len(m.detailStack) != 1 {
		t.Fatalf("tool open stack depth = %d, want 1:\n%s", len(m.detailStack), view)
	}
	for _, want := range []string{"‹ back  Bash ─", "─ starship › Plan route ─", "Input", "command-41", "+route-41", "Output", "result-41"} {
		if !strings.Contains(view, want) {
			t.Fatalf("tool item view missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "lines hidden") {
		t.Fatalf("tool item view applied the timeline line cap:\n%s", view)
	}
}

func TestItemToolLinesUseFallbacksAndDiffRoles(t *testing.T) {
	for _, test := range []struct {
		name   string
		detail *model.ToolDetail
		roles  map[string]detailRole
	}{
		{name: "nil detail"},
		{name: "partial detail", detail: &model.ToolDetail{Diff: "-old route\n context route\n+new route"}, roles: map[string]detailRole{
			"-old route": detailDiffRemove, " context route": detailDiffContext, "+new route": detailDiffAdd,
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines := itemEventLines(model.Event{
				Kind: model.EventToolCall, ToolName: "Bash", ToolInput: "fallback input", ResultSummary: "fallback output", Detail: test.detail,
			})
			texts := make([]string, len(lines))
			seenRoles := make(map[string]bool, len(test.roles))
			for index, line := range lines {
				texts[index] = line.text
				if want, ok := test.roles[line.text]; ok {
					seenRoles[line.text] = true
					if line.role != want {
						t.Errorf("diff line %q role = %v, want %v", line.text, line.role, want)
					}
				}
			}
			for _, want := range []string{"Input", "fallback input", "Output", "fallback output"} {
				if !slices.Contains(texts, want) {
					t.Errorf("item tool lines missing fallback %q: %#v", want, texts)
				}
			}
			for text := range test.roles {
				if !seenRoles[text] {
					t.Errorf("item tool lines missing diff role for %q: %#v", text, texts)
				}
			}
		})
	}
}

func TestItemToolLinesShowInputAndDiffBeforeOutput(t *testing.T) {
	lines := itemEventLines(model.Event{
		Kind: model.EventToolCall, ToolName: "exec", ToolInput: "make build", Detail: &model.ToolDetail{
			Input: "make build\nmake test", Diff: "+build target", Output: "build ready",
		},
	})
	indexes := map[string]int{"Input": -1, "+build target": -1, "Output": -1}
	for index, line := range lines {
		if _, ok := indexes[line.text]; ok {
			indexes[line.text] = index
		}
	}
	if indexes["Input"] < 0 || indexes["+build target"] < 0 || indexes["Output"] < 0 ||
		indexes["Input"] >= indexes["Output"] || indexes["+build target"] >= indexes["Output"] {
		t.Fatalf("section indexes = %#v, want input and diff before output", indexes)
	}
}

func TestItemViewStartsWithPresentMetadataAndOmitsEmptyFields(t *testing.T) {
	event := model.Event{
		Kind: model.EventToolCall, Model: "gpt-5.6-sol", ToolName: "exec_command",
		CallID: "call-route", AgentID: "agent-scout", Duration: 1250 * time.Millisecond,
		ToolInput: "check route",
	}
	item := newTestItem(event, model.AgentCodex, nil, 80, 18, styles{})

	var lines []string
	for _, line := range item.lines() {
		lines = append(lines, line.text)
	}
	for _, want := range []string{
		"Event",
		"kind      tool-call",
		"model     gpt-5.6-sol",
		"tool      exec_command",
		"call-id   call-route",
		"agent-id  agent-scout",
		"duration  1.2s",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("item metadata missing %q: %#v", want, lines)
		}
	}
	for _, omitted := range []string{"relative time", "absolute time"} {
		for _, line := range lines {
			if strings.HasPrefix(line, omitted) {
				t.Errorf("zero timestamp rendered %q", line)
			}
		}
	}
}

func TestItemViewUsesOrderedDetailSections(t *testing.T) {
	item := newTestItem(model.Event{
		Kind: model.EventToolCall, ToolName: "exec_command",
		Detail: &model.ToolDetail{Input: "check route", Diff: "+route ready", Output: "checks passed"},
	}, model.AgentCodex, nil, 80, 18, styles{})

	var headers []string
	for _, line := range item.lines() {
		if line.role == detailHeader {
			headers = append(headers, line.text)
		}
	}
	want := []string{"Event", "Input", "Diff", "Output"}
	if !slices.Equal(headers, want) {
		t.Fatalf("item section headers = %#v, want %#v", headers, want)
	}
}

func TestItemViewSeparatesToolContentFromPrecedingSections(t *testing.T) {
	usage := model.Usage{Model: "model-a", InputTokens: 10}
	for _, test := range []struct {
		name  string
		usage *model.Usage
	}{
		{name: "event only"},
		{name: "request", usage: &usage},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := newTestItem(model.Event{
				Kind: model.EventToolCall, ToolName: "exec_command", Usage: test.usage,
				ToolInput: "check route",
			}, model.AgentCodex, nil, 80, 18, styles{})

			lines := item.lines()
			for index, line := range lines {
				if line.role != detailHeader || line.text != "Input" {
					continue
				}
				if index == 0 || lines[index-1].text != "" {
					t.Fatalf("Input section is not separated:\n%s", itemLinesText(lines))
				}
				return
			}
			t.Fatalf("Input section missing:\n%s", itemLinesText(lines))
		})
	}
}

func TestItemRequestSectionShowsAuditableRateArithmetic(t *testing.T) {
	usage := model.Usage{
		Model: "model-a", InputTokens: 1_200, OutputTokens: 20,
		CacheReadTokens: 1_000, InputIncludesCacheRead: true,
	}
	item := newTestItem(model.Event{
		Kind: model.EventAssistantText, Model: "model-a", Usage: &usage, Priced: true,
		Cost: model.CostBreakdown{RatedUSD: 0.0021,
			Input:     model.CostBuckets{{RatePerToken: 0.000005, Tokens: 200}},
			CacheRead: model.CostBuckets{{RatePerToken: 0.0000005, Tokens: 1_000}},
			Output:    model.CostBuckets{{RatePerToken: 0.000030, Tokens: 20}},
		},
	}, model.AgentCodex, nil, 80, 18, styles{})

	text := ""
	for _, line := range item.lines() {
		text += line.text + "\n"
	}
	for _, want := range []string{
		"Request",
		"tokens  ↑1000/0/200 ↓20 · ctx 1220",
		"input         200 × $5/Mtok   = $0.001",
		"cache read   1000 × $0.5/Mtok = $0.0005",
		"output         20 × $30/Mtok  = $0.0006",
		"total                         = $0.0021",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Request section missing %q:\n%s", want, text)
		}
	}
	equalsColumn := -1
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, " = $") {
			continue
		}
		if column := ansi.StringWidth(line[:strings.Index(line, "=")]); equalsColumn < 0 {
			equalsColumn = column
		} else if column != equalsColumn {
			t.Errorf("Request arithmetic equals columns = %d and %d:\n%s", equalsColumn, column, text)
		}
	}

	outputOnly := model.Event{Usage: &model.Usage{OutputTokens: 20}}
	if text := itemLinesText(itemRequestLines(outputOnly)); !strings.Contains(text, "ctx 20") {
		t.Fatalf("output-only Request section omitted post-output context:\n%s", text)
	}
}

func TestItemRequestSectionShowsUnavailablePriceAndRequiresUsage(t *testing.T) {
	usage := model.Usage{Model: "future-model", InputTokens: 25}
	withUsage := newTestItem(model.Event{
		Kind: model.EventUsage, Model: "future-model", Usage: &usage,
	}, model.AgentCodex, nil, 80, 14, styles{})
	withoutUsage := newTestItem(model.Event{
		Kind: model.EventAssistantText, Model: "future-model",
	}, model.AgentCodex, nil, 80, 14, styles{})

	withText := itemLinesText(withUsage.lines())
	if !strings.Contains(withText, "Request") || !strings.Contains(withText, "price unavailable for future-model") {
		t.Fatalf("unpriced request did not name unavailable model:\n%s", withText)
	}
	if strings.Contains(itemLinesText(withoutUsage.lines()), "Request") {
		t.Fatalf("event without usage rendered a Request section:\n%s", itemLinesText(withoutUsage.lines()))
	}
}

func TestItemRequestNamesSubstitutionOnlyWhenApplied(t *testing.T) {
	usage := model.Usage{Model: "agents-a1", InputTokens: 10}
	breakdown := model.CostBreakdown{RatedUSD: 0.00005, Input: model.CostBuckets{{RatePerToken: 0.000005, Tokens: 10}}}
	substituted := newTestItem(model.Event{
		Kind: model.EventAssistantText, Model: "agents-a1", Usage: &usage,
		Cost: breakdown, Priced: true, CostEstimated: true, PricingModel: "gpt-5",
	}, model.AgentCodex, nil, 80, 14, styles{})
	exactUsage := usage
	exactUsage.Model = "gpt-5"
	exact := newTestItem(model.Event{
		Kind: model.EventAssistantText, Model: "gpt-5", Usage: &exactUsage,
		Cost: breakdown, Priced: true,
	}, model.AgentCodex, nil, 80, 14, styles{})

	substitutedText := itemLinesText(substituted.lines())
	if !strings.Contains(substitutedText, "rate  priced as gpt-5 — no published rate for agents-a1") ||
		!strings.Contains(substitutedText, "~$0.00005") {
		t.Fatalf("substituted request did not disclose its rate:\n%s", substitutedText)
	}
	exactText := itemLinesText(exact.lines())
	if strings.Contains(exactText, "priced as") || strings.Contains(exactText, "published rate") || strings.Contains(exactText, "~$") {
		t.Fatalf("exact request contained estimate language:\n%s", exactText)
	}
}

func TestItemRequestWrapsWithinFortyColumns(t *testing.T) {
	usage := model.Usage{
		Model: "agents-a1", InputTokens: 450_000, OutputTokens: 20_000,
		CacheReadTokens: 300_000, InputIncludesCacheRead: true,
	}
	item := newTestItem(model.Event{
		Kind: model.EventAssistantText, Model: "agents-a1", Usage: &usage,
		Cost: model.CostBreakdown{RatedUSD: 1.75,
			Input: model.CostBuckets{
				{RatePerToken: 0.000005, Tokens: 100_000},
				{RatePerToken: 0.000010, Tokens: 50_000, AboveThreshold: true},
			},
			CacheRead: model.CostBuckets{{RatePerToken: 0.0000005, Tokens: 300_000}},
			Output:    model.CostBuckets{{RatePerToken: 0.000030, Tokens: 20_000}},
		},
		Priced: true, CostEstimated: true, PricingModel: "gpt-5",
	}, model.AgentCodex, nil, 40, 18, styles{})

	view := ansi.Strip(item.frame().render(nil))
	for number, line := range strings.Split(view, "\n") {
		if width := ansi.StringWidth(line); width > 40 {
			t.Fatalf("40-column item line %d width = %d: %q", number+1, width, line)
		}
	}
	var wrappedBody strings.Builder
	for _, line := range strings.Split(view, "\n") {
		if strings.HasPrefix(line, "│") && strings.HasSuffix(line, "│") {
			wrappedBody.WriteString(strings.TrimRight(strings.TrimSuffix(strings.TrimPrefix(line, "│  "), "│"), " "))
		}
	}
	if !strings.Contains(wrappedBody.String(), "rate  priced as gpt-5 — no published rate for agents-a1") {
		t.Fatalf("40-column wrapped view lost rate substitution:\n%s", view)
	}
}

func itemLinesText(lines []detailLine) string {
	text := make([]string, len(lines))
	for index, line := range lines {
		text[index] = line.text
	}
	return strings.Join(text, "\n")
}

func TestOpeningItemLoadsTerminalSafePrettyRawRecord(t *testing.T) {
	raw := []byte(`{"type":"system","message":{"content":"first\nsecond\u001b[2J` + "\u202e\u009b\x7f\xff" + `C:\\new"},"ready":true}`)
	session := &model.Session{
		ID: "route", Agent: model.AgentCodex,
		Events: []model.Event{{
			Kind: model.EventSystem, Text: "Route ready", RecordRef: writeRawRecord(t, raw),
		}},
	}
	m := NewModel([]*model.Session{session}, nil)
	m = send(m, "enter")
	m, cmd := step(m, "enter")

	if cmd == nil {
		t.Fatal("opening an item with a record did not request raw")
	}
	if content := itemLinesText(m.detail.(*itemView).lines()); !strings.HasSuffix(content, "Raw\nloading raw…") {
		t.Fatalf("opening item content did not end with the loading Raw section:\n%s", content)
	}

	item := send(m, cmd()).detail.(*itemView)
	want := "{\n" +
		`  "type": "system",` + "\n" +
		`  "message": {` + "\n" +
		`    "content": "first\nsecond\u001b[2J\u202e\u009b\x7f\xffC:\\new"` + "\n" +
		"  },\n" +
		`  "ready": true` + "\n" +
		"}"
	if content := itemLinesText(item.lines()); !strings.HasSuffix(content, "Raw\n"+want) {
		t.Fatalf("loaded item content did not end with terminal-safe pretty raw:\n%s", content)
	}
}

func TestItemViewShowsBothTimesAndLoadsRawRecordAsynchronously(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	raw := []byte(`{"type":"user","message":{"content":"Inspect the route"}}`)
	event := model.Event{
		Timestamp: now.Add(-5 * time.Minute), Kind: model.EventUser, Text: "Inspect the route",
		RecordRef: writeRawRecord(t, raw),
	}
	item := newTestItem(event, model.AgentClaude, nil, 80, 18, styles{})
	item.setNow(now)

	plain := ansi.Strip(item.frame().render(nil))
	for _, want := range []string{"relative time  5m", "absolute time  Jan 2 11:55:00"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("item view missing %q before raw load:\n%s", want, plain)
		}
	}

	cmd := item.requestRaw()
	if cmd == nil || !strings.Contains(ansi.Strip(item.frame().render(nil)), "loading raw…") {
		t.Fatalf("raw request did not start an asynchronous load:\n%s", ansi.Strip(item.frame().render(nil)))
	}
	item.update(cmd())
	plain = ansi.Strip(item.frame().render(nil))
	for _, want := range []string{"Raw", `"type": "user"`, `"message": {`, `"content": "Inspect the route"`} {
		if !strings.Contains(plain, want) {
			t.Fatalf("item view missing %q after raw load:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "R raw") || strings.Contains(plain, "R hide raw") {
		t.Fatalf("item view retained a raw toggle hint:\n%s", plain)
	}
}

func TestItemWithoutReadableRecordOmitsRawSection(t *testing.T) {
	for name, ref := range map[string]model.RecordRef{
		"missing reference": {},
		"unmatched offset":  {Path: "/fictional/session.jsonl", Offset: 42},
	} {
		t.Run(name, func(t *testing.T) {
			item := newTestItem(model.Event{
				Kind: model.EventUsage, Text: "unattributed usage", RecordRef: ref,
			}, model.AgentCodex, nil, 80, 12, styles{})

			if content := itemLinesText(item.lines()); strings.Contains(content, "\nRaw\n") {
				t.Fatalf("usage item rendered unavailable Raw section:\n%s", content)
			}
		})
	}
}

func TestItemRawRequestReusesInFlightRead(t *testing.T) {
	raw := []byte(`{"status":"ready"}`)
	item := newTestItem(model.Event{
		Kind: model.EventSystem, RecordRef: writeRawRecord(t, raw),
	}, model.AgentCodex, nil, 80, 12, styles{})

	cmd := item.requestRaw()
	if cmd == nil || !item.rawLoading {
		t.Fatal("first raw request did not schedule one visible load")
	}
	if duplicate := item.requestRaw(); duplicate != nil {
		t.Fatal("second raw request duplicated the in-flight load")
	}
	item.update(cmd())
	if item.rawLoading {
		t.Fatal("raw completion left the item loading")
	}
	if !strings.Contains(itemLinesText(item.lines()), `"status": "ready"`) {
		t.Fatal("cached raw record was not visible after loading")
	}
}

func TestItemConstructorDoesNotClaimUnscheduledRawLoad(t *testing.T) {
	event := model.Event{
		Kind:      model.EventSystem,
		RecordRef: model.RecordRef{Path: "/fictional/session.jsonl", Length: 24},
	}
	item := newTestItem(event, model.AgentCodex, nil, 80, 12, styles{})

	if item.rawLoading {
		t.Fatal("state-preserving constructor marked raw loading without returning a command")
	}
	if content := itemLinesText(item.lines()); !strings.HasSuffix(content, "\nRaw\n") {
		t.Fatalf("valid record reference did not render an unconditional Raw section:\n%s", content)
	}
	if cmd := item.requestRaw(); cmd == nil || !item.rawLoading {
		t.Fatal("requestRaw did not pair the loading state with a command")
	}
	if cmd := item.requestRaw(); cmd != nil {
		t.Fatal("requestRaw scheduled a duplicate in-flight load")
	}
}

func TestItemViewReportsRawReadFailuresWithoutFallback(t *testing.T) {
	tests := []struct {
		name    string
		replace func(t *testing.T, path string)
	}{
		{
			name: "missing file",
			replace: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "non-regular file",
			replace: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := []byte(`{"status":"authoritative"}`)
			ref := writeRawRecord(t, raw)
			test.replace(t, ref.Path)
			item := newTestItem(model.Event{
				Kind: model.EventSystem, Text: "derived fallback", RecordRef: ref,
			}, model.AgentCodex, nil, 80, 12, styles{})

			cmd := item.requestRaw()
			if cmd == nil {
				t.Fatal("raw request did not schedule the failing read")
			}
			item.update(cmd())
			content := itemLinesText(item.lines())
			if !strings.HasSuffix(content, "\nRaw\nraw unavailable: read failed") {
				t.Fatalf("item content did not name the read failure:\n%s", content)
			}
			if strings.Contains(content, string(raw)) {
				t.Fatalf("item content presented fallback raw after a read failure:\n%s", content)
			}
		})
	}
}

func TestItemViewReportsChangedRawWithoutFallback(t *testing.T) {
	original := []byte(`{"message":"original"}`)
	ref := writeRawRecord(t, original)
	changed := []byte(`{"message":"modified"}`)
	if err := os.WriteFile(ref.Path, append(changed, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	item := newTestItem(model.Event{Kind: model.EventSystem, RecordRef: ref}, model.AgentClaude, nil, 80, 12, styles{})

	cmd := item.requestRaw()
	item.update(cmd())

	rendered := itemLinesText(item.lines())
	if !strings.Contains(rendered, "raw unavailable: source changed") || strings.Contains(rendered, "original") || strings.Contains(rendered, "modified") {
		t.Fatalf("changed raw rendered a fallback body:\n%s", rendered)
	}
}

func TestCurrentItemDiscardsPreviousItemsRawResult(t *testing.T) {
	rawA := []byte(`{"item":"a"}`)
	itemA := newTestItem(model.Event{
		Kind: model.EventSystem, RecordRef: writeRawRecord(t, rawA),
	}, model.AgentCodex, nil, 80, 12, styles{})
	itemA.generation = 1
	cmdA := itemA.requestRaw()

	rawB := []byte(`{"item":"b"}`)
	itemB := newTestItem(model.Event{
		Kind: model.EventSystem, RecordRef: writeRawRecord(t, rawB),
	}, model.AgentCodex, nil, 80, 12, styles{})
	itemB.generation = 2
	cmdB := itemB.requestRaw()
	m := NewModel(nil, nil)
	m.detail = itemB

	m = send(m, cmdA())
	current := m.detail.(*itemView)
	if !current.rawLoading || current.rawLines != nil {
		t.Fatalf("current item accepted generation 1 while generation %d was loading", current.generation)
	}

	current = send(m, cmdB()).detail.(*itemView)
	if text := itemLinesText(current.lines()); current.rawLoading || !strings.Contains(text, `"item": "b"`) {
		t.Fatalf("current item loading=%t, want item B:\n%s", current.rawLoading, text)
	}
}

func TestFullFidelityCompactionSummaryAcrossParserTimelineAndItem(t *testing.T) {
	summary := "first-" + strings.Repeat("界", 5_000) + "-last"
	line := `{"type":"user","timestamp":"2026-01-02T03:04:05Z","isCompactSummary":true,"message":{"content":` + strconv.Quote(summary) + `}}`
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{Path: path, Agent: model.AgentClaude}
	parser := claude.NewParser(cost.NewCalculator(cost.Table{}))

	if err := parser.LoadNodeEvents(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 1 || session.Events[0].Text != summary {
		t.Fatalf("parsed compaction summary has %d runes, want %d", len([]rune(session.Events[0].Text)), len([]rune(summary)))
	}
	bounded := string([]rune(summary)[:detailPreviewRuneCap-1]) + "…"
	detail := newDetailState(session, 80, 12, styles{})
	detail.press(use("expand all"))
	foundBounded := false
	for _, timelineLine := range detail.lines {
		foundBounded = foundBounded || strings.Contains(timelineLine.text, bounded)
		if strings.Contains(timelineLine.text, summary) {
			t.Fatal("timeline rendered the unbounded compaction summary")
		}
	}
	if !foundBounded {
		t.Fatal("timeline did not render the 4096-rune trailing-ellipsis form")
	}

	item := newTestItem(session.Events[0], model.AgentClaude, nil, 80, 12, styles{})
	foundFull := false
	for _, itemLine := range item.lines() {
		foundFull = foundFull || itemLine.text == summary
	}
	if !foundFull {
		t.Fatal("item view did not retain the complete compaction summary")
	}
	cmd := item.requestRaw()
	item.update(cmd())
	if !strings.Contains(itemLinesText(item.lines()), `"content": `+strconv.Quote(summary)) {
		t.Fatal("the raw record lost a part of the summary")
	}

	changed := []byte(line)
	changed[len(changed)-2] ^= 1
	if err := os.WriteFile(path, append(changed, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	changedItem := newTestItem(session.Events[0], model.AgentClaude, nil, 80, 12, styles{})
	cmd = changedItem.requestRaw()
	changedItem.update(cmd())
	if got := itemLinesText(changedItem.lines()); !strings.Contains(got, "raw unavailable: source changed") || strings.Contains(got, line) {
		t.Fatalf("rewritten fixture rendered stale raw content:\n%s", got)
	}
}

func TestItemViewDiscardsRawResultAfterBackNavigation(t *testing.T) {
	raw := []byte(`{"message":"source"}`)
	event := model.Event{Kind: model.EventSystem, Text: "Derived", RecordRef: writeRawRecord(t, raw)}
	session := &model.Session{ID: "route", Agent: model.AgentClaude, Events: []model.Event{event}}
	m := NewModel([]*model.Session{session}, nil)
	m = send(m, "enter")
	m, cmd := step(m, "enter")
	if cmd == nil {
		t.Fatal("opening the item did not return a load command")
	}
	m = send(m, "esc", cmd())

	if _, itemOpen := m.detail.(*itemView); itemOpen {
		t.Fatal("late raw result reopened or mutated the item after back navigation")
	}
}

func TestItemRawPanelKeepsEncryptedTokensSourceExact(t *testing.T) {
	token := "gAAAA" + strings.Repeat("A", 70)
	raw := []byte(`{"secret":` + strconv.Quote(token) + `}`)
	item := newTestItem(model.Event{
		Kind: model.EventSystem, RecordRef: writeRawRecord(t, raw),
	}, model.AgentCodex, nil, 80, 12, styles{})
	cmd := item.requestRaw()
	item.update(cmd())

	if text := itemLinesText(item.lines()); !strings.Contains(text, token) {
		t.Fatalf("raw panel did not keep the encrypted token source-exact:\n%s", text)
	}
}

func TestItemRawPanelSanitizesMalformedTerminalText(t *testing.T) {
	raw := []byte("malformed\x1b[2J\u202erecord")
	item := newTestItem(model.Event{
		Kind: model.EventSystem, RecordRef: writeRawRecord(t, raw),
	}, model.AgentCodex, nil, 40, 10, styles{})
	cmd := item.requestRaw()
	item.update(cmd())

	view := item.frame().render(nil)
	lines := item.lines()
	if len(lines) < 2 || lines[len(lines)-2].text != "Raw" || lines[len(lines)-1].text != `malformed\x1b[2J\u202erecord` {
		t.Fatalf("malformed raw did not render as one sanitized line: %#v", lines)
	}
	if strings.Contains(view, "\x1b[2J") || strings.Contains(view, "\u202e") || !strings.Contains(ansi.Strip(view), `malformed\x1b[2J\u202erecord`) {
		t.Fatalf("raw panel did not sanitize terminal text:\n%q", view)
	}
}

func TestTerminalSafeRawRecordEscapesOnlyUnsafeCharacters(t *testing.T) {
	raw := append([]byte(`safe \ path "界"`), '\t', '\n', '\r', 0, 0x1b, 0x7f)
	raw = append(raw, []byte("\u202e")...)
	raw = append(raw, 0xff)
	want := `safe \ path "界"\t\n\r\x00\x1b\x7f\u202e\xff`

	if got := terminalSafeRawRecord(raw, false); got != want {
		t.Fatalf("terminalSafeRawRecord() = %q, want %q", got, want)
	}
}

func TestTerminalSafeRawRecordDisambiguatesEscapedText(t *testing.T) {
	tests := []struct {
		name    string
		unsafe  []byte
		literal []byte
	}{
		{name: "tab", unsafe: []byte{'\t'}, literal: []byte(`\t`)},
		{name: "newline", unsafe: []byte{'\n'}, literal: []byte(`\n`)},
		{name: "escape", unsafe: []byte{0x1b}, literal: []byte(`\x1b`)},
		{name: "format rune", unsafe: []byte("\u202e"), literal: []byte(`\u202e`)},
		{name: "invalid UTF-8", unsafe: []byte{0xff}, literal: []byte(`\xff`)},
		{name: "backslash then tab", unsafe: []byte{'\\', '\t'}, literal: []byte(`\t`)},
		{name: "backslash then newline", unsafe: []byte{'\\', '\n'}, literal: []byte(`\n`)},
		{name: "backslash then escape", unsafe: []byte{'\\', 0x1b}, literal: []byte(`\x1b`)},
		{name: "backslash then format rune", unsafe: append([]byte{'\\'}, []byte("\u202e")...), literal: []byte(`\u202e`)},
		{name: "backslash then invalid UTF-8", unsafe: []byte{'\\', 0xff}, literal: []byte(`\xff`)},
		{name: "repeated backslash then newline", unsafe: []byte{'\\', '\\', '\n'}, literal: []byte(`\\n`)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			escapedUnsafe := terminalSafeRawRecord(test.unsafe, false)
			escapedLiteral := terminalSafeRawRecord(test.literal, false)
			if escapedUnsafe == escapedLiteral {
				t.Fatalf("unsafe %q and literal %q both rendered as %q", test.unsafe, test.literal, escapedUnsafe)
			}
		})
	}
}

func TestItemToolLinesKeepResultSummarySeparateFromFullOutput(t *testing.T) {
	lines := itemEventLines(model.Event{
		Kind: model.EventToolCall, ToolName: "exec_command", ToolInput: "check route",
		ResultSummary: "exit 0", Detail: &model.ToolDetail{Output: "route ready"},
	})
	var texts []string
	for _, line := range lines {
		texts = append(texts, line.text)
	}
	for _, want := range []string{"Output", "route ready", "Result summary", "exit 0"} {
		if !slices.Contains(texts, want) {
			t.Errorf("tool item missing %q: %#v", want, texts)
		}
	}
}

func TestItemToolBodyRendersReadableContent(t *testing.T) {
	lines := itemEventLines(model.Event{
		Kind: model.EventToolCall, ToolName: "exec", ToolInput: "make build",
		Detail: &model.ToolDetail{Input: "make build", Output: "build ready"},
	})
	roles := make(map[string]detailRole, len(lines))
	for _, line := range lines {
		roles[line.text] = line.role
	}
	for text, want := range map[string]detailRole{
		"Input": detailHeader, "make build": detailRow,
		"Output": detailHeader, "build ready": detailRow,
	} {
		if roles[text] != want {
			t.Errorf("item body %q role = %v, want %v", text, roles[text], want)
		}
	}
}

func TestItemTextRolesMatchTimelinePromptSemantics(t *testing.T) {
	for _, test := range []struct {
		kind model.EventKind
		want detailRole
	}{
		{kind: model.EventUser, want: detailUserPrompt},
		{kind: model.EventAssistantText, want: detailRow},
		{kind: model.EventThinking, want: detailSecondary},
		{kind: model.EventSystem, want: detailSystemPrompt},
		{kind: model.EventCompact, want: detailSystemPrompt},
		{kind: model.EventUsage, want: detailSystemPrompt},
	} {
		lines := itemEventLines(model.Event{Kind: test.kind, Text: "ordinary prose"})
		if len(lines) != 1 || lines[0].role != test.want {
			t.Errorf("item %s roles = %#v, want one role %v", test.kind, lines, test.want)
		}
	}
}

func TestItemLabelsMatchTimelineRoles(t *testing.T) {
	for _, test := range []struct {
		name      string
		event     model.Event
		wantLabel string
		wantRole  detailRole
	}{
		{name: "harness", event: model.Event{Kind: model.EventUser, Text: "Injected instructions", Harness: true}, wantLabel: "Harness", wantRole: detailSystemPrompt},
		{name: "human", event: model.Event{Kind: model.EventUser, Text: "Survey the crater"}, wantLabel: "User", wantRole: detailUserPrompt},
		{name: "usage", event: model.Event{Kind: model.EventUsage, Text: "unattributed usage"}, wantLabel: "Usage", wantRole: detailSystemPrompt},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := itemLabel(test.event, model.AgentClaude); got != test.wantLabel {
				t.Errorf("itemLabel() = %q, want %q", got, test.wantLabel)
			}
			lines := itemEventLines(test.event)
			if len(lines) != 1 || lines[0].role != test.wantRole {
				t.Errorf("itemEventLines() = %#v, want one line with role %v", lines, test.wantRole)
			}
		})
	}
}

func TestItemContentSectionTitlesReflectKind(t *testing.T) {
	tests := []struct {
		event model.Event
		want  string
	}{
		{event: model.Event{Kind: model.EventAssistantText}, want: "Message"},
		{event: model.Event{Kind: model.EventUser}, want: "Prompt"},
		{event: model.Event{Kind: model.EventUser, Harness: true}, want: "Harness"},
		{event: model.Event{Kind: model.EventThinking}, want: "Thinking"},
		{event: model.Event{Kind: model.EventAdvisor}, want: "Advisor"},
		{event: model.Event{Kind: model.EventSystem}, want: "System"},
		{event: model.Event{Kind: model.EventCompact}, want: "Compact"},
		{event: model.Event{Kind: model.EventUsage}, want: "Usage"},
	}
	for _, test := range tests {
		test.event.Text = "section body"
		item := newTestItem(test.event, model.AgentCodex, nil, 80, 12, styles{})
		var headers []string
		for _, line := range item.lines() {
			if line.role == detailHeader {
				headers = append(headers, line.text)
			}
		}
		if !slices.Contains(headers, test.want) {
			t.Errorf("%s item headers = %#v, want %q", test.event.Kind, headers, test.want)
		}
	}
}

func TestItemViewContentIsPlainTerminalTextAndWidthBounded(t *testing.T) {
	item := newTestItem(model.Event{
		Kind: model.EventToolCall, ToolName: "Bash\x1b[2J", ToolInput: "fallback",
		Detail: &model.ToolDetail{
			Input:  "route\tinput\u202e\nsecond line",
			Diff:   "\x1b[31m-old\x1b[0m\n context\n\x1b[32m+new\x1b[0m",
			Output: "route\rready\x1b]8;;https://invalid.example\a link\x1b]8;;\a 航路🚀",
		},
	}, model.AgentClaude, []string{"starship", "Plan route"}, 20, 10, styles{})

	for name, value := range map[string]string{
		"title": item.frame().tabs[0].text,
		"view":  item.frame().render(nil),
	} {
		if strings.ContainsAny(value, "\r\t\x1b\a") || strings.ContainsRune(value, '\u202e') {
			t.Fatalf("item %s retained unsafe terminal data %q", name, value)
		}
	}
	for number, line := range strings.Split(item.frame().render(nil), "\n") {
		if width := ansi.StringWidth(line); width > 20 {
			t.Fatalf("item line %d width = %d, want <= 20: %q", number+1, width, line)
		}
	}
}

func TestEnterOnTextRowOpensFullItemView(t *testing.T) {
	text := make([]string, detailPreviewLineCap+2)
	for index := range text {
		text[index] = fmt.Sprintf("observation-%02d", index)
	}
	session := &model.Session{
		ID: "lunar", Agent: model.AgentClaude, Project: "starship", Title: "Survey ridge",
		Events: []model.Event{{Kind: model.EventAssistantText, Text: strings.Join(text, "\n")}},
	}
	m := NewModel([]*model.Session{session}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 50}, "enter", "enter")

	view := ansi.Strip(m.View().Content)
	for _, want := range []string{"‹ back  claude message ─", "─ starship › Survey ridge ─", "observation-00", "observation-41"} {
		if !strings.Contains(view, want) {
			t.Fatalf("text item view missing %q:\n%s", want, view)
		}
	}
	if len(m.detailStack) != 1 {
		t.Fatalf("text open stack depth = %d, want 1", len(m.detailStack))
	}
}

func TestItemViewStaysFilledAcrossResizes(t *testing.T) {
	item := newTestItem(model.Event{Kind: model.EventThinking, Text: strings.Repeat("observation "+strings.Repeat("route ", 8)+"\n", 12)}, model.AgentClaude, nil, 30, 7, styles{})
	for _, size := range []tea.WindowSizeMsg{{Width: 30, Height: 12}, {Width: 80, Height: 7}, {Width: 80, Height: 12}} {
		item.press(row(last))
		item.resize(size.Width, size.Height)
		if want := max(0, item.count-item.page); item.offset > want {
			t.Fatalf("%v: offset %d leaves empty rows, want at most %d", size, item.offset, want)
		}
	}
}

func BenchmarkItemRenderer16MiB(b *testing.B) {
	const envelope = `{"payload":""}`
	raw := []byte(`{"payload":"` + strings.Repeat("x", jsonl.MaxLineBytes-len(envelope)) + `"}`)
	item := newTestItem(model.Event{
		Kind:      model.EventSystem,
		RecordRef: model.RecordRef{Path: "/fictional/session.jsonl", Length: int64(len(raw)), Digest: sha256.Sum256(raw)},
	}, model.AgentCodex, nil, 120, 24, styles{})
	item.rawLines = rawDetailLines(terminalSafePrettyRawRecordLines(raw))
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		item.rebuild()
	}
}

func TestItemReadsDatabaseRecord(t *testing.T) {
	data := []byte(`{"id":"one"}`)
	row := &model.RowRef{Table: "message", RowID: 1, Read: func(context.Context, string, string, int64) ([]byte, error) { return data, nil }}
	i := itemView{ctx: t.Context(), event: model.Event{RecordRef: model.RecordRef{Path: "store.db", Row: row, Digest: sha256.Sum256(data)}}}
	cmd := i.requestRaw()
	if cmd == nil {
		t.Fatal("no raw request for database event")
	}
	if got := cmd().(rawRecordLoadedMsg); got.err != nil || !strings.Contains(strings.Join(got.safeLines, ""), "one") {
		t.Fatalf("raw=%+v", got)
	}
}

func TestAggregateOmitsContextFromPromptTimelineAndItem(t *testing.T) {
	e := model.Event{Kind: model.EventUsage, Usage: &model.Usage{Aggregate: true, InputTokens: 120, OutputTokens: 4}}
	if ctx := nextRequestContext([]model.Event{{Kind: model.EventUser}, e}, 0); ctx != 0 {
		t.Errorf("prompt context=%d", ctx)
	}
	for _, text := range []string{strings.Join(eventMetricParts(e), " "), strings.Join(timelineLineTexts(itemRequestLines(e)), " ")} {
		if strings.Contains(text, "ctx") || !strings.Contains(text, "120") {
			t.Errorf("aggregate metrics=%q", text)
		}
	}
}
