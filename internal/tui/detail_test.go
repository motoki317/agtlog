package tui

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

type detailTestSource struct {
	session        *model.Session
	loadEvents     func(context.Context, *model.Session) error
	loadNodeEvents func(context.Context, *model.Session) error
}

func writeRawRecord(t testing.TB, raw []byte) model.RecordRef {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	content := append(append([]byte(nil), raw...), '\n')
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return model.RecordRef{Path: path, Length: int64(len(raw)), Digest: sha256.Sum256(raw)}
}

func detailStateFromScreen(t testing.TB, screen detailScreen) *detailState {
	t.Helper()
	detail, ok := screen.(*detailState)
	if !ok {
		t.Fatalf("detail screen type = %T, want *detailState", screen)
	}
	return detail
}

func (s detailTestSource) Agent() model.AgentKind   { return model.AgentClaude }
func (s detailTestSource) CacheFingerprint() string { return "test-detail-parser-v1" }
func (s detailTestSource) Roots() []string          { return []string{"/workspace"} }
func (s detailTestSource) Discover(context.Context) ([]string, error) {
	return []string{s.session.Path}, nil
}

func (s detailTestSource) Parse(string) (*model.Session, error) { return s.session, nil }
func (s detailTestSource) ParseContext(_ context.Context, path string) (*model.Session, error) {
	return s.Parse(path)
}

func (s detailTestSource) Reprice(*model.Session) {}
func (s detailTestSource) LoadEvents(ctx context.Context, session *model.Session) error {
	if s.loadEvents != nil {
		return s.loadEvents(ctx, session)
	}
	session.Events = []model.Event{{Kind: model.EventUser, Text: "Loaded on open"}}
	return nil
}

func (s detailTestSource) LoadNodeEvents(ctx context.Context, session *model.Session) error {
	if s.loadNodeEvents != nil {
		return s.loadNodeEvents(ctx, session)
	}
	return s.LoadEvents(ctx, session)
}

func TestDrilledSubagentInheritsTheReadersChoices(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Subagents: []*model.Session{{ID: "relay", Agent: model.AgentClaude}}}
	parent := &model.Session{ID: "route", Agent: model.AgentClaude, Subagents: []*model.Session{child}}
	m := NewModel([]*model.Session{parent}, nil)
	m = send(m, "enter", use("expand all"), use("Cost"), use("day"), use("Subagents (2)"), use("TITLE"), "enter")

	for tab, want := range map[use]string{"Timeline": "[x] expand all", "Cost": "[x] day  [ ] own/subagents  [x] model", "Subagents (1)": "TITLE↑"} {
		if shown := view(send(m, tab)); !strings.Contains(shown, want) || !strings.Contains(shown, "scout") {
			t.Errorf("the child misses %q:\n%s", want, shown)
		}
	}
}

func TestRowCounterTracksTimelineCursorNotScroll(t *testing.T) {
	var events []model.Event
	for i := 0; i < 40; i++ {
		events = append(events, model.Event{Kind: model.EventAssistantText, Text: fmt.Sprintf("reply %d", i)})
	}
	detail := newDetailState(&model.Session{ID: "route", Agent: model.AgentClaude, Events: events}, 80, 20, newStyles())

	rows := len(events)
	if view := ansi.Strip(detail.frame().render(nil)); !strings.Contains(view, fmt.Sprintf("%d/%d", rows, rows)) {
		t.Fatalf("last-row border missing %d/%d counter:\n%s", rows, rows, view)
	}

	detail.press("up")
	if view := ansi.Strip(detail.frame().render(nil)); !strings.Contains(view, "39/40") {
		t.Fatal(view)
	}
}

func TestWindowSizeResizesStackedDetailScreens(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude}
	parent := &model.Session{
		ID: "route", Agent: model.AgentClaude, Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	m := NewModel([]*model.Session{parent}, nil)
	m = send(m, "enter", "enter", tea.WindowSizeMsg{Width: 104, Height: 31})

	if detailStateFromScreen(t, m.detail).width != 104 || detailStateFromScreen(t, m.detail).height != 31 {
		t.Fatalf("top detail size = %dx%d, want 104x31", detailStateFromScreen(t, m.detail).width, detailStateFromScreen(t, m.detail).height)
	}
	if parentDetail := detailStateFromScreen(t, m.detailStack[0]); parentDetail.width != 104 || parentDetail.height != 31 {
		t.Fatalf("stacked detail size = %dx%d, want 104x31", parentDetail.width, parentDetail.height)
	}
}

func TestWindowSizeResizesItemAndParentDetailScreens(t *testing.T) {
	session := &model.Session{
		ID: "route", Agent: model.AgentClaude,
		Events: []model.Event{{Kind: model.EventUser, Text: strings.Repeat("Chart the lunar route ", 20)}},
	}
	m := NewModel([]*model.Session{session}, nil)
	m = send(m, "enter", "enter", tea.WindowSizeMsg{Width: 104, Height: 31})

	item, ok := m.detail.(*itemView)
	if !ok || item.width != 104 || item.height != 31 {
		t.Fatalf("resized active screen = %T %#v, want 104x31 item", m.detail, m.detail)
	}
	parent := detailStateFromScreen(t, m.detailStack[0])
	if parent.width != 104 || parent.height != 31 {
		t.Fatalf("resized item parent = %dx%d, want 104x31", parent.width, parent.height)
	}
	for number, line := range strings.Split(m.View(), "\n") {
		if width := ansi.StringWidth(line); width > 104 {
			t.Fatalf("resized item line %d width = %d, want <= 104: %q", number+1, width, line)
		}
	}
}

func TestNestedSubagentDrillAccumulatesBreadcrumbs(t *testing.T) {
	verifier := &model.Session{ID: "verify", Agent: model.AgentCodex, Title: "Verify cavern"}
	scout := &model.Session{
		ID: "scout", Agent: model.AgentClaude, Title: "Scout ridge", Subagents: []*model.Session{verifier},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: verifier}},
	}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Project: "starship", Title: "Plan route", Subagents: []*model.Session{scout},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: scout}},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, "enter", "enter", "enter")

	if detailStateFromScreen(t, m.detail).session != verifier || len(m.detailStack) != 2 {
		t.Fatalf("nested drill detail=%q stack=%d, want verifier over two parents", detailStateFromScreen(t, m.detail).session.ID, len(m.detailStack))
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "starship › Plan route › Scout ridge › Verify cavern ") {
		t.Fatalf("nested drill missing accumulated breadcrumb:\n%s", view)
	}
}

func TestFormatTokenFlowKeepsTypeOrderAndFreshInput(t *testing.T) {
	tests := []struct {
		name  string
		usage model.Usage
		want  string
	}{
		{
			name:  "separate Claude cache read",
			usage: model.Usage{InputTokens: 3_000, OutputTokens: 40, CacheCreation5mTokens: 500, CacheCreation1hTokens: 200, CacheReadTokens: 8_000},
			want:  "↑8000/700/3000 ↓40",
		},
		{
			name:  "inclusive Codex cache read",
			usage: model.Usage{InputTokens: 3_000, OutputTokens: 40, CacheReadTokens: 2_000, InputIncludesCacheRead: true},
			want:  "↑2000/0/1000 ↓40",
		},
		{name: "zero groups", want: "↑0/0/0 ↓0"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := formatTokenFlow(test.usage); got != test.want {
				t.Fatalf("formatTokenFlow() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestFormatMillionRateUsesReadableTokenPricing(t *testing.T) {
	tests := []struct {
		rate float64
		want string
	}{
		{rate: 0.000005, want: "$5/Mtok"},
		{rate: 0.0000005, want: "$0.5/Mtok"},
		{rate: 0.00000625, want: "$6.25/Mtok"},
		{rate: 0, want: "$0/Mtok"},
	}
	for _, test := range tests {
		if got := formatMillionRate(test.rate); got != test.want {
			t.Errorf("formatMillionRate(%v) = %q, want %q", test.rate, got, test.want)
		}
	}
}

func TestCostShowsWholeTreeModelRates(t *testing.T) {
	prices := cost.Table{"model-a": {Input: 0.001, Output: 0.001, CacheRead: new(0.001)}, "model-b": {Input: 0.001, Output: 0.001}}
	child := ledgerSession(&model.Session{ID: "scout", Agent: model.AgentClaude, Title: "Scout ridge"}, prices, model.Usage{Model: "model-b", InputTokens: 40, OutputTokens: 10})
	root := ledgerSession(&model.Session{ID: "route", Agent: model.AgentClaude, Title: "Plan route", Subagents: []*model.Session{child}}, prices,
		model.Usage{Model: "model-a", InputTokens: 100, OutputTokens: 20, CacheReadTokens: 10})
	detail := newDetailState(root, 100, 30, newStyles())
	detail.press(use("Cost"))
	view := ansi.Strip(detail.frame().render(nil))
	for _, want := range []string{"CACHE R", "CACHE W", "INPUT", "OUTPUT", "model-a", "input        100 × $1000/Mtok ≈ $0.10", "cache read    10 × $1000/Mtok ≈ $0.01", "model-b", "input        40 × $1000/Mtok  ≈ $0.04"} {
		if !strings.Contains(view, want) {
			t.Errorf("Cost missing %q:\n%s", want, view)
		}
	}
	for _, removed := range []string{"subtotal", "Scout ridge", "STEPS"} {
		if strings.Contains(view, removed) {
			t.Errorf("Cost retained %q", removed)
		}
	}
	if detail.focusedSubagent() != nil || detail.focused().expandable {
		t.Fatal("model rows must not open children")
	}
}

func TestCostTabDisclosesOwnedGrossAndReplayOwners(t *testing.T) {
	session := ledgerSession(&model.Session{
		ID: "replay", Agent: model.AgentClaude,
		DuplicatedUSD:      0.04,
		DuplicatedUsage:    model.Usage{InputTokens: 40},
		DuplicatedCount:    2,
		DuplicatedRequests: []bool{true, true, false},
		DuplicatedOwners: []model.DuplicateOwner{
			{SessionID: "session-origin", Title: "Original route", USD: 0.03, Count: 1},
			{SessionID: "session-parent", Title: "Parent branch", USD: 0.01, Count: 1},
		},
	}, cost.Table{"model-a": {Input: 0.001}},
		model.Usage{Model: "model-a", InputTokens: 30}, model.Usage{Model: "model-a", InputTokens: 10}, model.Usage{Model: "model-a", InputTokens: 60})

	text := ""
	for _, line := range costSessionLines(session, model.ByActivity) {
		text += line.text + "\n"
	}
	for _, want := range []string{
		"owned: $0.06",
		"gross: $0.10",
		"replayed total: −$0.04, 2 requests",
		"replayed −$0.03, 1 request, from Original route (session-origin)",
		"replayed −$0.01, 1 request, from Parent branch (session-parent)",
		"gross tokens:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("duplicate Cost tab missing %q:\n%s", want, text)
		}
	}
	modelText := strings.Join(timelineLineTexts(costSessionLines(session, model.ByModel)), "\n")
	if !strings.Contains(modelText, "replayed") || !strings.Contains(modelText, "−$0.04") ||
		!strings.Contains(modelText, "↑0/0/40 ↓0") || !strings.Contains(modelText, "$0.06") {
		t.Fatalf("owned model breakdown did not subtract replayed cost:\n%s", modelText)
	}
}

func TestCostModelRowUsesAuthoritativeLoggedCost(t *testing.T) {
	session := ledgerSession(&model.Session{DuplicatedUSD: 0.04, DuplicatedCount: 1, DuplicatedRequests: []bool{true, false}}, cost.Table{"model-a": {Input: 0.0008}},
		model.Usage{Model: "model-a", InputTokens: 40, CostUSD: new(0.04)}, model.Usage{Model: "model-a", InputTokens: 60, CostUSD: new(0.06)})

	text := strings.Join(timelineLineTexts(costSessionLines(session, model.ByModel)), "\n")
	for _, want := range []string{"logged cost", "$0.10", "replayed", "−$0.04", "$0.06"} {
		if !strings.Contains(text, want) {
			t.Errorf("logged-cost model breakdown missing %q:\n%s", want, text)
		}
	}
}

func TestCostTabWithoutDuplicatesOmitsOwnershipRows(t *testing.T) {
	session := ledgerSession(&model.Session{}, cost.Table{"model-a": {Input: 0.01}}, model.Usage{Model: "model-a", InputTokens: 10})
	text := ""
	for _, line := range costSessionLines(session, model.ByActivity) {
		text += line.text + "\n"
	}

	if !strings.Contains(text, "$0.10") ||
		strings.Contains(text, "owned:") || strings.Contains(text, "gross:") ||
		strings.Contains(text, "replayed") || strings.Contains(text, "Owned model costs") {
		t.Fatalf("non-duplicate Cost tab changed ownership disclosure:\n%s", text)
	}
}

func TestDuplicateCostRowsWrapWithinNarrowWidth(t *testing.T) {
	session := ledgerSession(&model.Session{
		ID: "replay", Agent: model.AgentClaude,
		DuplicatedUSD: 0.25, DuplicatedCount: 1, DuplicatedRequests: []bool{true, false},
		DuplicatedOwners: []model.DuplicateOwner{{
			SessionID: "session-origin", Title: "Earlier origin route", USD: 0.25, Count: 1,
		}},
	}, nil, model.Usage{CostUSD: new(0.25)}, model.Usage{CostUSD: new(0.75)})
	detail := newDetailState(session, 40, 30, newStyles())
	detail.openTab(tabCost)
	view := ansi.Strip(detail.frame().render(nil))

	if !strings.Contains(view, "replayed total") || !strings.Contains(view, "replayed −$0.25") ||
		!strings.Contains(view, "Earlier origin route") {
		t.Fatalf("narrow duplicate Cost omitted replay disclosure:\n%s", view)
	}
	for lineNumber, line := range strings.Split(view, "\n") {
		if got := ansi.StringWidth(line); got > 40 {
			t.Errorf("narrow duplicate Cost line %d width = %d: %q", lineNumber+1, got, line)
		}
	}
}

func TestCostTokenFlowNormalizesInclusiveInputBeforeSessionAggregation(t *testing.T) {
	child := &model.Session{Usage: []model.Usage{{
		InputTokens: 80, OutputTokens: 3, CacheReadTokens: 50, InputIncludesCacheRead: true,
	}}}
	root := &model.Session{
		Usage:     []model.Usage{{InputTokens: 100, OutputTokens: 2, CacheReadTokens: 20}},
		Subagents: []*model.Session{child},
	}

	if got := formatTokenFlow(sessionFlowUsage(root)); got != "↑70/0/130 ↓5" {
		t.Fatalf("mixed-source flow = %q", got)
	}
}

func TestCostLeafShowsOnlyOwnActivity(t *testing.T) {
	session := ledgerSession(&model.Session{ID: "route", Agent: model.AgentCodex}, cost.Table{"gpt-5": {Input: 0.00125, Output: 0.005}}, model.Usage{Model: "gpt-5", InputTokens: 80, OutputTokens: 20})
	detail := newDetailState(session, 80, 28, newStyles())
	detail.press(use("Cost"))
	view := ansi.Strip(detail.frame().render(nil))
	for _, want := range []string{"[Cost]", "input        80 × $1250/Mtok ≈ $0.10", "output       20 × $5000/Mtok ≈ $0.10"} {
		if !strings.Contains(view, want) {
			t.Errorf("leaf Cost missing %q:\n%s", want, view)
		}
	}
	rows := costSessionLines(session, model.ByActivity)
	if len(rows) != 2 || !strings.HasPrefix(rows[1].text, "  own") {
		t.Fatalf("leaf activity = %#v", rows)
	}
	if detail.focusedSubagent() != nil {
		t.Fatal("leaf must have no selection")
	}
}

func TestCostModelMathHandlesInclusiveCacheAndMissingPricing(t *testing.T) {
	session := ledgerSession(&model.Session{Agent: model.AgentCodex}, cost.Table{"gpt-5.6": {Input: 0.001, Output: 0.001, CacheRead: new(0.001)}},
		model.Usage{Model: "gpt-5.6", InputTokens: 100, OutputTokens: 10, CacheReadTokens: 20, InputIncludesCacheRead: true},
		model.Usage{Model: "unknown-model", InputTokens: 5})
	text := ""
	for _, line := range costSessionLines(session, model.ByModel) {
		text += line.text + "\n"
	}
	for _, want := range []string{
		"~$0.00!",
		"gpt-5.6",
		"input        80 × $1000/Mtok ≈ $0.08",
		"cache read   20 × $1000/Mtok ≈ $0.02",
		"output       10 × $1000/Mtok ≈ $0.01",
		"$0.11",
		"unknown-model",
		"input        5 · price unavailable",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Cost model math missing %q:\n%s", want, text)
		}
	}
	readAt := strings.Index(text, "cache read   20")
	inputAt := strings.Index(text, "input        80")
	outputAt := strings.Index(text, "output       10")
	if readAt < 0 || inputAt <= readAt || outputAt <= inputAt || strings.Contains(text, "effective") || strings.Contains(text, "/token") {
		t.Fatalf("Cost model groups are out of order or retained a blended rate:\n%s", text)
	}
}

func TestCostModelMathNamesOnlySubstitutedRate(t *testing.T) {
	session := ledgerSession(&model.Session{Agent: model.AgentCodex}, cost.Table{"gpt-5": {Input: 0.001}},
		model.Usage{Model: "gpt-5", InputTokens: 10}, model.Usage{Model: "agents-a1", InputTokens: 20})

	text := strings.Join(timelineLineTexts(costSessionLines(session, model.ByModel)), "\n")
	if !strings.Contains(text, "priced as gpt-5") {
		t.Fatalf("substituted model did not name its stand-in:\n%s", text)
	}
	if strings.Contains(text, "~$0.01") || !strings.Contains(text, "$0.01") {
		t.Fatalf("exact model inherited session estimate state:\n%s", text)
	}
}

func TestCostExplainsEstimateMarkerOnlyWhenApplicable(t *testing.T) {
	for name, estimated := range map[string]bool{"gpt-5": false, "agents-a1": true} {
		session := ledgerSession(&model.Session{Agent: model.AgentCodex}, cost.Table{"gpt-5": {}}, model.Usage{Model: name})
		text := strings.Join(timelineLineTexts(costSessionLines(session, model.ByModel)), "\n")
		if strings.Contains(text, "~ means") != estimated {
			t.Fatalf("estimated=%t explanation:\n%s", estimated, text)
		}
	}
}

func TestCostModelMathDoesNotTreatRecordedCostAsRatePricing(t *testing.T) {
	session := ledgerSession(&model.Session{}, nil, model.Usage{Model: "unknown-model", InputTokens: 10, CostUSD: new(1.23)})
	text := ""
	for _, line := range costSessionLines(session, model.ByModel) {
		text += line.text + "\n"
	}
	if !strings.Contains(text, "input        10 · price unavailable") || strings.Contains(text, "$0/Mtok") || !strings.Contains(text, "$1.23") {
		t.Fatalf("recorded unknown cost was presented as rate pricing:\n%s", text)
	}
}

func TestCostModelMathJoinsEmptyModelKeysBeforeDisplay(t *testing.T) {
	session := ledgerSession(&model.Session{}, nil, model.Usage{InputTokens: 4, CostUSD: new(0.02)}, model.Usage{InputTokens: 6})
	text := ""
	for _, line := range costSessionLines(session, model.ByModel) {
		text += line.text + "\n"
	}
	if strings.Count(text, "unknown") != 1 || !strings.Contains(text, "input        10 · price unavailable") || !strings.Contains(text, "$0.02!") {
		t.Fatalf("empty model key was not joined before display:\n%s", text)
	}
}

func TestCostModelBlocksRenderWithinNarrowWidths(t *testing.T) {
	session := ledgerSession(&model.Session{ID: "route", Agent: model.AgentCodex},
		cost.Table{"gpt-5.6": {Input: 30.0 / 6_000_000, Output: 10.0 / 350_000, CacheRead: new(20.0 / 42_000_000)}},
		model.Usage{Model: "gpt-5.6-sol", InputTokens: 48_000_000, OutputTokens: 350_000, CacheReadTokens: 42_000_000, InputIncludesCacheRead: true})
	for _, width := range []int{40, 80} {
		detail := newDetailState(session, width, 40, newStyles())
		detail.openTab(tabCost)
		view := ansi.Strip(detail.frame().render(nil))
		for _, want := range []string{"gpt-5.6-sol", "42M × $0.47619/Mtok", "6.0M × $5/Mtok", "350k × $28.571429/Mtok", "$60"} {
			if !strings.Contains(view, want) {
				t.Errorf("%d-column Cost view missing rate block %q:\n%s", width, want, view)
			}
		}
		for lineNumber, line := range strings.Split(view, "\n") {
			if got := ansi.StringWidth(line); got > width {
				t.Errorf("%d-column Cost line %d width = %d: %q", width, lineNumber+1, got, line)
			}
		}
	}
}

func TestCostWordWrappingKeepsRatesAndCurrencyAtomic(t *testing.T) {
	calculator := cost.NewCalculator(cost.Table{"gpt-5.6": {
		Input: 0.000005, Tiers: []cost.PriceTier{{Threshold: 272_000, Input: 0.000010}},
	}})
	// One request below the threshold and one above it give the input line two rate terms.
	base := model.Usage{Model: "gpt-5.6-sol", InputTokens: 200_000}
	tiered := model.Usage{Model: "gpt-5.6-sol", InputTokens: 450_000}
	session := &model.Session{
		Agent:    model.AgentCodex,
		Usage:    []model.Usage{base, tiered},
		Requests: []model.RequestUsage{{Usage: base}, {Usage: tiered}},
	}
	calculator.ApplySessionCodex(session, "gpt-5.6")
	currency := formatCost(session.Cost)

	for _, width := range []int{40, 80} {
		detail := newDetailState(session, width, 40, newStyles())
		detail.openTab(tabCost)
		for _, atom := range []string{"200k × $5/Mtok", "450k × $10/Mtok", currency} {
			found := false
			for _, row := range detail.rendered {
				found = found || strings.Contains(ansi.Strip(row.text), atom)
			}
			if !found {
				t.Errorf("%d-column Cost wrapping split %q:\n%s", width, atom, ansi.Strip(detail.frame().render(nil)))
			}
		}
	}
}

func TestCostModelMathAggregatesRealRateBucketsAcrossRecords(t *testing.T) {
	// The first prompt stays below the threshold on the base card. The second
	// crosses it, so each line mixes two real rates.
	session := ledgerSession(&model.Session{Agent: model.AgentCodex}, cost.Table{"gpt-5.6": {
		Input: 0.000005, CacheRead: new(0.0000005),
		Tiers: []cost.PriceTier{{Threshold: 272_000, Input: 0.000010, CacheRead: new(0.000001)}},
	}},
		model.Usage{Model: "gpt-5.6-sol", InputTokens: 200_000, CacheReadTokens: 50_000, InputIncludesCacheRead: true},
		model.Usage{Model: "gpt-5.6-sol", InputTokens: 25_078_000, CacheReadTokens: 25_000_000, InputIncludesCacheRead: true})

	text := strings.Join(timelineLineTexts(costSessionLines(session, model.ByModel)), "\n")
	for _, want := range []string{
		"150k × $5/Mtok +  78k × $10/Mtok",
		" 50k × $0.5/Mtok +  25M × $1/Mtok",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("real-rate breakdown missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "$6.") || strings.Contains(text, "$0.9") {
		t.Fatalf("Cost model math rendered an effective rate:\n%s", text)
	}
}

func TestCostModelMathRendersCacheWriteBaseRatesBeforeAboveTierRates(t *testing.T) {
	// The tiered record comes first, so the base bucket must move ahead of it.
	session := ledgerSession(&model.Session{}, cost.Table{"model-a": {
		Input: 0.000002, CacheWrite: new(0.000006),
		Tiers: []cost.PriceTier{{Threshold: 200_000, Input: 0.000003, CacheWrite: new(0.000007)}},
	}}, model.Usage{Model: "model-a", CacheCreation5mTokens: 250_000}, model.Usage{Model: "model-a", CacheCreation1hTokens: 150_000})

	text := strings.Join(timelineLineTexts(costSessionLines(session, model.ByModel)), "\n")
	want := "150k × $4/Mtok + 250k × $7/Mtok"
	if !strings.Contains(text, want) {
		t.Fatalf("cache-write rates not rendered base-first; missing %q:\n%s", want, text)
	}
}

func TestCostTabRoundTripPreservesTimelineFocus(t *testing.T) {
	session := &model.Session{ID: "route", Events: []model.Event{
		{Kind: model.EventUser, Text: "Chart the route"},
		{Kind: model.EventAssistantText, Text: "Cross the ridge"},
		{Kind: model.EventUser, Text: "Check the pass"},
	}}
	detail := newDetailState(session, 80, 12, newStyles())
	detail.press("up")
	wantFocus := detail.cursor
	wantKey := detail.focusKey()
	if wantFocus == 0 {
		t.Fatal("focus fixture did not select a non-zero Timeline row")
	}

	detail.press(use("Cost"))
	if detail.tab != tabCost || detail.cursor != 0 {
		t.Fatalf("Cost active=%v selected=%d, want first Cost row", detail.tab, detail.cursor)
	}
	detail.press(use("Timeline"))
	if detail.tab != tabTimeline || detail.cursor != wantFocus || detail.focused().key != wantKey {
		t.Fatalf("Timeline round trip tab=%v focus=%d key=%q, want tab=%v focus=%d key=%q", detail.tab, detail.cursor, detail.focused().key, tabTimeline, wantFocus, wantKey)
	}
}

func TestCostTabRoundTripKeepsFollowingTheTail(t *testing.T) {
	events := []model.Event{{Kind: model.EventUser, Text: "Survey the crater"}}
	for index := range 20 {
		events = append(events, model.Event{Kind: model.EventThinking, Text: fmt.Sprintf("Observation %02d", index)})
	}
	events = append(events, model.Event{Kind: model.EventAssistantText, Text: "Route found\nridge clear\npass open"})
	root := &model.Session{ID: "lunar", Agent: model.AgentCodex, Path: "/workspace/crater/rollout.jsonl", Events: events}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 16}, "enter")
	opened := detailStateFromScreen(t, m.detail)
	offset := opened.offset
	if !opened.followingTail() {
		t.Fatal("test setup did not open a tail-following timeline")
	}

	m = send(m, use("Cost"), use("Timeline"))
	if returned := detailStateFromScreen(t, m.detail); !returned.followingTail() || returned.offset != offset {
		t.Fatalf("tab round trip follow=%t offset=%d, want follow at offset %d", returned.followingTail(), returned.offset, offset)
	}

	m = send(m, use("Cost"))
	replacement := cloneSession(root)
	replacement.Events = append(replacement.Events, model.Event{Kind: model.EventAssistantText, Text: "Newest telemetry sample"})
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}}, use("Timeline"))
	followed := detailStateFromScreen(t, m.detail)
	if !followed.followingTail() || !strings.Contains(followed.focused().event.Text, "Newest") {
		t.Fatalf("Timeline after an update on Cost follow=%t focus %d/%d, want the newest event", followed.followingTail(), followed.cursor, len(followed.lines)-1)
	}
}

func TestCostResizePreservesAValidViewport(t *testing.T) {
	usage := make([]model.Usage, 15)
	for index := range usage {
		usage[index] = model.Usage{Model: fmt.Sprintf("very-long-model-name-%02d-with-extra-detail", index), InputTokens: int64(index + 1)}
	}
	detail := newDetailState(ledgerSession(&model.Session{ID: "route"}, nil, usage...), 40, 12, newStyles())
	detail.press(use("Cost"))
	detail.press(row(last))
	if detail.offset == 0 {
		t.Fatal("Cost fixture did not scroll at 40 columns")
	}
	detail.place(detail.cursor - 5)
	wantAnchor := detail.focusKey()

	detail.resize(60, 12)
	maxOffset := max(0, len(detail.rendered)-detail.page)
	if detail.offset < 0 || detail.offset > maxOffset {
		t.Fatalf("wider Cost offset=%d, want within 0..%d", detail.offset, maxOffset)
	}
	if got := detail.focusKey(); got != wantAnchor {
		t.Fatalf("wider Cost focused %q, want the same line %q", got, wantAnchor)
	}
	detail.resize(100, 80)
	if detail.offset != 0 {
		t.Fatalf("expanded Cost offset=%d, want top after all content fits", detail.offset)
	}
}

func TestSubagentsTabShowsEmptyState(t *testing.T) {
	detail := newDetailState(&model.Session{ID: "route", Agent: model.AgentClaude}, 80, 18, newStyles())
	detail.openTab(tabSubagents)

	if view := ansi.Strip(detail.frame().render(nil)); !strings.Contains(view, "No subagents") {
		t.Fatalf("empty Subagents table missing empty state:\n%s", view)
	}
}

func TestSubagentsErrorStateClearsHiddenSelection(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude}
	detail := newDetailState(&model.Session{ID: "route", Subagents: []*model.Session{child}}, 80, 12, newStyles())
	detail.openTab(tabSubagents)
	detail.markLoadFailed(errors.New("fictional load failure"))
	detail.rebuild()
	detail.press("up", "right", "enter")

	if subagent := detail.focusedSubagent(); subagent != nil {
		t.Fatalf("error state retained hidden subagent selection %q", subagent.ID)
	}
	if detail.tab != tabSubagents || !strings.Contains(ansi.Strip(detail.frame().render(nil)), "detail error: fictional load failure") {
		t.Fatalf("error-state input hid the load error: tab=%v\n%s", detail.tab, ansi.Strip(detail.frame().render(nil)))
	}
}

func TestLoadingSummaryTabsRemainInteractiveForRootAndChild(t *testing.T) {
	leafA := &model.Session{ID: "alpha", Agent: model.AgentClaude, Title: "Map the ridge", Cost: model.Cost{USD: 0.25}}
	leafB := &model.Session{ID: "bravo", Agent: model.AgentCodex, Title: "Check the valley", Cost: model.Cost{USD: 0.50}}
	child := &model.Session{
		ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Title: "Scout terrain",
		Cost: model.Cost{USD: 1}, Subagents: []*model.Session{leafA, leafB},
	}
	sibling := &model.Session{ID: "mapper", Agent: model.AgentCodex, Title: "Map terrain", Cost: model.Cost{USD: 0.75}}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Title: "Plan route",
		Cost: model.Cost{USD: 2}, Subagents: []*model.Session{child, sibling},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	registry := source.NewRegistry([]source.Source{detailTestSource{session: root}}, source.Options{})

	for _, test := range []struct {
		name       string
		open       func(Model) (Model, tea.Cmd)
		firstChild string
		nextChild  string
	}{
		{
			name: "root",
			open: func(m Model) (Model, tea.Cmd) {
				return step(m, "enter")
			},
			firstChild: child.Title,
			nextChild:  leafA.ID,
		},
		{
			name: "child",
			open: func(m Model) (Model, tea.Cmd) {
				m.detail = newDetailState(root, m.width, m.height, m.styles)
				m.detailGeneration = 1
				return step(m, "enter")
			},
			firstChild: leafA.Title,
			nextChild:  leafB.ID,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, cmd := test.open(NewModel([]*model.Session{root}, registry))
			if cmd == nil {
				t.Fatal("open returned no node-load command")
			}
			if view := ansi.Strip(m.View()); !strings.Contains(view, "Loading timeline…") {
				t.Fatalf("Timeline did not show the loading placeholder:\n%s", view)
			}

			m = clickText(t, m, "Subagents (")
			view := ansi.Strip(m.View())
			if detail := detailStateFromScreen(t, m.detail); detail.tab != tabSubagents || !strings.Contains(view, test.firstChild) || strings.Contains(view, "Loading timeline…") {
				t.Fatalf("loading Subagents table did not render summary rows: tab=%v\n%s", detail.tab, view)
			}
			m = send(m, "down")
			if selected := detailStateFromScreen(t, m.detail).focusedSubagent(); selected == nil || selected.ID != test.nextChild {
				t.Fatalf("loading Subagents navigation selected %#v, want %q", selected, test.nextChild)
			}

			before := detailStateFromScreen(t, m.detail)
			wantKey, wantOffset := before.focusKey(), before.offset
			m = send(m, cmd())
			detail := detailStateFromScreen(t, m.detail)
			if detail.loadStatus != detailStatusLoaded || detail.tab != tabSubagents || detail.focusKey() != wantKey || detail.offset != wantOffset {
				t.Fatalf("load discarded the Subagents state: tab=%v focus=%q offset=%d", detail.tab, detail.focusKey(), detail.offset)
			}
			m = clickText(t, m, "Timeline")
			if view := ansi.Strip(m.View()); detailStateFromScreen(t, m.detail).tab != tabTimeline || !strings.Contains(view, "Loaded on open") {
				t.Fatalf("loaded Timeline did not expose node events:\n%s", view)
			}
		})
	}
}

func TestSubagentsTabListsAllDescendantsInPreOrder(t *testing.T) {
	verifier := &model.Session{
		ID: "verify", Agent: model.AgentCodex, Title: "Verify cavern", Models: []string{"gpt-5.6-sol"},
		Cost: model.Cost{USD: 0.25, Estimated: true},
	}
	mapper := &model.Session{
		ID: "map", Agent: model.AgentClaude, Title: "Map cavern", Models: []string{"claude-sonnet-4-7"},
		Cost: model.Cost{USD: 0.50}, Subagents: []*model.Session{verifier},
	}
	scout := &model.Session{
		ID: "scout", Agent: model.AgentClaude, Title: "Scout ridge", Models: []string{"claude-opus-4-8"},
		Cost: model.Cost{USD: 1.00}, Subagents: []*model.Session{mapper},
	}
	root := &model.Session{ID: "route", Agent: model.AgentClaude, Subagents: []*model.Session{scout}}
	detail := newDetailState(root, 120, 24, newStyles())
	detail.openTab(tabSubagents)
	view := ansi.Strip(detail.frame().render(nil))

	wants := []struct {
		prefix string
		cells  []string
	}{
		{prefix: "│› claude   Scout ridge", cells: []string{"opus-4.8", "~$1.75"}},
		{prefix: "│  claude   └─ Map cavern", cells: []string{"sonnet-4-7", "~$0.75"}},
		{prefix: "│  codex       └─ Verify cavern", cells: []string{"gpt-5.6", "~$0.25"}},
	}
	position := 0
	for _, want := range wants {
		next := strings.Index(view[position:], want.prefix)
		if next < 0 {
			t.Fatalf("Subagents table missing indented prefix %q:\n%s", want.prefix, view)
		}
		position += next
		end := strings.IndexByte(view[position:], '\n')
		row := view[position : position+max(0, end)]
		if end < 0 {
			t.Fatalf("Subagents row for %q has no line ending:\n%s", want.prefix, view)
		}
		for _, cell := range want.cells {
			if !strings.Contains(row, cell) {
				t.Fatalf("Subagents row %q missing cell %q:\n%s", row, cell, view)
			}
		}
		position += end
	}
}

func TestSubagentsDefaultSortsSiblingsNewestUpdateFirstWithinTree(t *testing.T) {
	start := time.Date(2026, time.July, 22, 8, 0, 0, 0, time.UTC)
	earlyChild := &model.Session{ID: "early-child", UpdatedAt: start.Add(time.Hour)}
	early := &model.Session{ID: "early", StartedAt: start.Add(time.Hour), UpdatedAt: start, Subagents: []*model.Session{earlyChild}}
	lateChild := &model.Session{ID: "late-child", UpdatedAt: start.Add(3 * time.Hour)}
	laterChild := &model.Session{ID: "later-child", UpdatedAt: start.Add(4 * time.Hour)}
	unknownChild := &model.Session{ID: "unknown-child"}
	late := &model.Session{ID: "late", StartedAt: start, UpdatedAt: start.Add(2 * time.Hour), Subagents: []*model.Session{unknownChild, lateChild, laterChild}}
	tie := &model.Session{ID: "tie", UpdatedAt: late.UpdatedAt}
	unknown := &model.Session{ID: "unknown"}
	root := &model.Session{ID: "root", Subagents: []*model.Session{unknown, tie, early, late}}
	rootBefore := append([]*model.Session(nil), root.Subagents...)
	childBefore := append([]*model.Session(nil), late.Subagents...)

	flattened := flattenSubagents(root, sortState{})
	want := []struct {
		id    string
		depth int
	}{
		{"late", 0}, {"later-child", 1}, {"late-child", 1}, {"unknown-child", 1},
		{"tie", 0}, {"early", 0}, {"early-child", 1}, {"unknown", 0},
	}
	if len(flattened) != len(want) {
		t.Fatalf("rows = %d, want %d", len(flattened), len(want))
	}
	for index, expected := range want {
		if got := flattened[index]; got.s.ID != expected.id || got.depth != expected.depth {
			t.Fatalf("flattened[%d] = %s at depth %d, want %s at depth %d", index, got.s.ID, got.depth, expected.id, expected.depth)
		}
	}
	if !slices.Equal(root.Subagents, rootBefore) || !slices.Equal(late.Subagents, childBefore) {
		t.Fatal("cleared sort mutated source children")
	}
}

func TestSubagentActiveSortPreservesParentChildPreorder(t *testing.T) {
	child := &model.Session{ID: "child", Title: "Aardvark"}
	alpha := &model.Session{ID: "alpha", Title: "Alpha"}
	zulu := &model.Session{ID: "zulu", Title: "Zulu", Subagents: []*model.Session{child}}
	root := &model.Session{ID: "root", Subagents: []*model.Session{zulu, alpha}}

	for _, test := range []struct {
		name string
		desc bool
		want []string
	}{
		{name: "ascending", want: []string{"alpha", "zulu", "child"}},
		{name: "descending", desc: true, want: []string{"zulu", "child", "alpha"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			flattened := flattenSubagents(root, sortState{kind: columnTitle, desc: test.desc, active: true})
			for index, want := range test.want {
				if flattened[index].s.ID != want {
					t.Fatalf("flattened[%d] = %q, want %q", index, flattened[index].s.ID, want)
				}
			}
			for index, item := range flattened {
				if item.s == child && (index == 0 || flattened[index-1].s != zulu || item.depth != 1) {
					t.Fatalf("child at index %d depth %d is not directly under zulu", index, item.depth)
				}
			}
		})
	}
}

func TestSubagentRowsRenderSortedTreeGuides(t *testing.T) {
	deep := &model.Session{ID: "deep", Title: "Deep survey"}
	mid := &model.Session{ID: "mid", Title: "Bravo branch", Subagents: []*model.Session{deep}}
	last := &model.Session{ID: "last", Title: "Zulu branch"}
	alpha := &model.Session{ID: "alpha", Title: "Alpha root", Subagents: []*model.Session{last, mid}}
	omega := &model.Session{ID: "omega", Title: "Omega root"}
	root := &model.Session{ID: "root", Subagents: []*model.Session{omega, alpha}}

	flattened := flattenSubagents(root, sortState{kind: columnTitle, active: true})
	wants := []string{
		"Alpha root",
		"├─ Bravo branch",
		"│  └─ Deep survey",
		"└─ Zulu branch",
		"Omega root",
	}
	for index, want := range wants {
		if got := subagentTitleCell(flattened[index], 40); got != want {
			t.Errorf("row %d title = %q, want %q", index, got, want)
		}
	}
}

func TestSubagentSortingDoesNotMutateSessionGraph(t *testing.T) {
	firstChild := &model.Session{ID: "first-child", Title: "Zulu"}
	secondChild := &model.Session{ID: "second-child", Title: "Alpha"}
	first := &model.Session{ID: "first", Title: "Zulu", Subagents: []*model.Session{firstChild, secondChild}}
	second := &model.Session{ID: "second", Title: "Alpha"}
	root := &model.Session{ID: "root", Subagents: []*model.Session{first, second}}
	rootBefore := append([]*model.Session(nil), root.Subagents...)
	childBefore := append([]*model.Session(nil), first.Subagents...)

	flattenSubagents(root, sortState{kind: columnTitle, active: true})

	if !slices.Equal(root.Subagents, rootBefore) {
		t.Fatalf("root children mutated from %#v to %#v", rootBefore, root.Subagents)
	}
	if !slices.Equal(first.Subagents, childBefore) {
		t.Fatalf("nested children mutated from %#v to %#v", childBefore, first.Subagents)
	}
}

func TestSubagentAgeHeaderCyclesBackToNewestUpdateOrder(t *testing.T) {
	start := time.Date(2026, time.July, 22, 8, 0, 0, 0, time.UTC)
	oldUpdate := &model.Session{ID: "old-update", StartedAt: start.Add(time.Hour), UpdatedAt: start}
	newUpdate := &model.Session{ID: "new-update", StartedAt: start, UpdatedAt: start.Add(time.Hour)}
	detail := newDetailState(&model.Session{ID: "root", Subagents: []*model.Session{oldUpdate, newUpdate}}, 100, 12, newStyles())
	detail.openTab(tabSubagents)

	for step, want := range []string{"old-update", "new-update", "new-update"} {
		detail.press(use("AGE"))
		if got := detail.lines[0].subagentSession.ID; got != want {
			t.Fatalf("age header step %d first = %q, want %q", step+1, got, want)
		}
	}
	if detail.sort.active {
		t.Fatalf("age header final state = sort %#v", detail.sort)
	}
}

func TestSubagentSortStateSurvivesLiveUpdateAndDrill(t *testing.T) {
	child := &model.Session{ID: "worker", Agent: model.AgentCodex, Path: "/workspace/worker.jsonl", Title: "Before"}
	root := &model.Session{ID: "root", Agent: model.AgentClaude, Path: "/workspace/root.jsonl", Subagents: []*model.Session{child}}
	m := NewModel([]*model.Session{root}, nil)
	m = send(openSubagents(m), use("TITLE"))
	wantSort := detailStateFromScreen(t, m.detail).sort
	if !wantSort.active || wantSort.kind != columnTitle {
		t.Fatalf("sort %#v, want active title", wantSort)
	}

	replacement := cloneSession(root)
	replacement.Subagents[0].Title = "After"
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	refreshed := detailStateFromScreen(t, m.detail)
	if refreshed.sort != wantSort {
		t.Fatalf("live-update state = sort %#v, want sort %#v", refreshed.sort, wantSort)
	}

	m = send(m, "enter")
	drilled := detailStateFromScreen(t, m.detail)
	if drilled.sort != wantSort {
		t.Fatalf("drilled state = sort %#v, want inherited sort %#v", drilled.sort, wantSort)
	}
}

func TestMaximumSupportedSubagentDepthDrillsDirectly(t *testing.T) {
	deepest := &model.Session{ID: "node-64", Agent: model.AgentCodex, Title: "Node 64"}
	child := deepest
	for depth := 63; depth >= 1; depth-- {
		child = &model.Session{
			ID: fmt.Sprintf("node-%02d", depth), Agent: model.AgentClaude, Title: fmt.Sprintf("Node %02d", depth),
			Subagents: []*model.Session{child},
		}
	}
	root := &model.Session{ID: "root", Agent: model.AgentClaude, Title: "Root", Subagents: []*model.Session{child}}
	m := NewModel([]*model.Session{root}, nil)
	m = send(openSubagents(m), row(last), "enter")

	if detailStateFromScreen(t, m.detail).session != deepest || len(m.detailStack) != 1 || len(detailStateFromScreen(t, m.detail).crumbs) != 64 {
		t.Fatalf("deep direct drill: session=%q stack=%d crumbs=%d", detailStateFromScreen(t, m.detail).session.ID, len(m.detailStack), len(detailStateFromScreen(t, m.detail).crumbs))
	}
	m = send(m, tea.WindowSizeMsg{Width: 1, Height: 3})
	for number, line := range strings.Split(m.View(), "\n") {
		if width := ansi.StringWidth(line); width > 1 {
			t.Fatalf("deep drill line %d width = %d, want <= 1: %q", number+1, width, line)
		}
	}
	if detailStateFromScreen(t, m.detail).width != 1 || detailStateFromScreen(t, m.detailStack[0]).width != 1 {
		t.Fatalf("deep resize widths: top=%d stack=%d, want 1", detailStateFromScreen(t, m.detail).width, detailStateFromScreen(t, m.detailStack[0]).width)
	}
}

func TestEnterOnSubagentsTabDrillsIntoSelection(t *testing.T) {
	mapper := &model.Session{ID: "map", Agent: model.AgentClaude, Title: "Map cavern"}
	scout := &model.Session{ID: "scout", Agent: model.AgentClaude, Title: "Scout ridge", Subagents: []*model.Session{mapper}}
	root := &model.Session{ID: "route", Agent: model.AgentClaude, Project: "starship", Title: "Plan route", Subagents: []*model.Session{scout}}
	m := NewModel([]*model.Session{root}, nil)
	m = send(openSubagents(m), "down", "enter")

	if detailStateFromScreen(t, m.detail).session != mapper || detailStateFromScreen(t, m.detail).tab != tabTimeline || len(m.detailStack) != 1 {
		t.Fatalf("drilled detail=%q tab=%v stack=%d, want mapper Timeline over one parent", detailStateFromScreen(t, m.detail).session.ID, detailStateFromScreen(t, m.detail).tab, len(m.detailStack))
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "starship › Plan route › Scout ridge › Map cavern ") {
		t.Fatalf("direct nested drill omitted intermediate breadcrumb:\n%s", view)
	}
}

func TestSubagentsRowAppliesCellStylesAfterFitting(t *testing.T) {
	trueColor(t)
	first := &model.Session{ID: "scout", Agent: model.AgentClaude, Title: "Scout ridge"}
	now := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	selected := &model.Session{
		ID: "map", Agent: model.AgentCodex, Title: "Map 洞窟 14 cavern", Messages: 3, ToolCalls: 11, Models: []string{"gpt-5.6-sol"},
		UpdatedAt: now.Add(-2 * time.Minute),
		Usage:     []model.Usage{{InputTokens: 2_500}}, Cost: model.Cost{USD: 0.75, Estimated: true},
	}
	styleSet := newStyles(themes["default"])
	detail := newDetailState(&model.Session{ID: "route", Subagents: []*model.Session{first, selected}}, 100, 14, styleSet)
	detail.now = now
	detail.openTab(tabSubagents)
	styled := detail.line(0).styled

	for name, want := range map[string]string{
		"agent": styleSet.agentStyle(model.AgentCodex).Render("codex   "),
		"steps": styleSet.muted.Render("   14"),
		"cost":  styleSet.estimated.Render(" ~$0.75"),
	} {
		if !strings.Contains(styled, want) {
			t.Errorf("Subagents row missing %s cell style in %q", name, styled)
		}
	}
}

func TestSubagentColumnsDropAgeThenSteps(t *testing.T) {
	for _, test := range []struct {
		width      int
		age, steps bool
	}{
		{62, true, true}, {61, false, true}, {57, false, true}, {56, false, false},
	} {
		columns := subagentColumns(test.width)
		if columnVisible(columnAge, columns) != test.age || columnVisible(columnSteps, columns) != test.steps {
			t.Errorf("width %d columns = %#v, want age %t, steps %t", test.width, columns, test.age, test.steps)
		}
		if listColumnsWidth(columns) != test.width {
			t.Errorf("width %d: used %d", test.width, listColumnsWidth(columns))
		}
	}
}

func TestSubagentColumnsAllocateRemainingWidthToTitle(t *testing.T) {
	columns := subagentColumns(86)
	var titles []string
	for _, column := range columns {
		titles = append(titles, column.title)
		if column.kind == columnTitle && column.width != 44 {
			t.Errorf("TITLE width = %d, want 44", column.width)
		}
	}
	if want := []string{"AGENT", "TITLE", "MODEL", "STEPS", "COST", "AGE"}; !slices.Equal(titles, want) {
		t.Fatalf("columns = %v, want %v", titles, want)
	}
}

func TestSubagentClearedOrderPreservesSelectionAcrossRebuildAndLiveUpdate(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	first := &model.Session{ID: "first", Agent: model.AgentClaude, UpdatedAt: now}
	second := &model.Session{ID: "second", Agent: model.AgentClaude, UpdatedAt: now.Add(-time.Minute)}
	root := &model.Session{ID: "root", Agent: model.AgentClaude, Subagents: []*model.Session{first, second}}
	m := NewModel([]*model.Session{root}, nil)
	m = openSubagents(m)
	detail := detailStateFromScreen(t, m.detail)
	second.UpdatedAt = now.Add(time.Minute)
	detail.rebuild()
	if detail.focusedSubagent() != first || detail.lines[0].subagentSession != second {
		t.Fatal("rebuild lost selected identity or newest-first order")
	}
	replacement := cloneSession(root)
	replacement.Subagents[0].UpdatedAt = now.Add(2 * time.Minute)
	detail = detailStateFromScreen(t, send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}}).detail)
	if detail.focusedSubagent().ID != first.ID || detail.lines[0].subagentSession.ID != first.ID || detail.sort.active {
		t.Fatal("live update lost cleared order or selected identity")
	}
}

func TestSubagentColumnsStayAlignedAtNarrowWidths(t *testing.T) {
	child := &model.Session{ID: "map", Agent: model.AgentCodex, Title: "Map fictional cavern"}
	root := &model.Session{ID: "scout", Subagents: []*model.Session{{
		ID: "branch", Subagents: []*model.Session{child},
	}}}
	item := flattenSubagents(root, sortState{})[1]

	tests := []struct {
		width int
		want  []listColumn
	}{
		{width: 21, want: []listColumn{
			{kind: columnAgent, title: "AGENT", width: listAgentWidth},
			{kind: columnTitle, title: "TITLE", width: 4},
			{kind: columnCost, title: "COST", width: listCostWidth, right: true},
		}},
		{width: 33, want: []listColumn{
			{kind: columnAgent, title: "AGENT", width: listAgentWidth},
			{kind: columnTitle, title: "TITLE", width: 4},
			{kind: columnModel, title: "MODEL", width: 11},
			{kind: columnCost, title: "COST", width: listCostWidth, right: true},
		}},
	}
	for _, test := range tests {
		t.Run(strconv.Itoa(test.width), func(t *testing.T) {
			columns := subagentColumns(test.width)
			if !slices.Equal(columns, test.want) {
				t.Fatalf("columns = %#v, want %#v", columns, test.want)
			}
			if got := subagentTitleCell(item, columns[1].width); !strings.HasPrefix(got, "└─ ") {
				t.Errorf("%d-column TITLE cell = %q, want child connector", test.width, got)
			}
		})
	}
}

func TestSubagentsRendersModelessWorkflowGroup(t *testing.T) {
	group := &model.Session{
		ID: "wf-expedition", Agent: model.AgentClaude, Title: "Coastal expedition", Group: true,
		Subagents: []*model.Session{{ID: "observer", Agent: model.AgentClaude, Title: "Observe the inlet"}},
	}
	detail := newDetailState(&model.Session{ID: "route", Subagents: []*model.Session{group}}, 100, 14, newStyles())
	detail.openTab(tabSubagents)

	if len(detail.lines) < 2 || !strings.Contains(detail.lines[0].text, "—") {
		t.Fatalf("modeless workflow row = %#v, want model placeholder", detail.lines)
	}
}

func TestDeepSubagentRowKeepsItsTitleVisible(t *testing.T) {
	deep := &model.Session{ID: "depth-0", Agent: model.AgentCodex, Title: "Inspect fictional depth"}
	root := &model.Session{ID: "root", Subagents: []*model.Session{deep}}
	for depth := 1; depth < 12; depth++ {
		child := &model.Session{ID: fmt.Sprintf("depth-%d", depth), Agent: model.AgentCodex, Title: "Inspect fictional depth"}
		deep.Subagents = []*model.Session{child}
		deep = child
	}
	deep.Subagents = []*model.Session{
		{ID: "deep-mid", Agent: model.AgentCodex, Title: "Inspect fictional mid depth"},
		{ID: "deep-last", Agent: model.AgentCodex, Title: "Inspect fictional last depth"},
	}
	items := flattenSubagents(root, sortState{})
	const width = 53
	if got, want := subagentTitleCell(items[11], width), strings.Repeat(" ", 30)+"└─ "; !strings.HasPrefix(got, want) {
		t.Errorf("depth-11 title cell = %q, want full prefix %q", got, want)
	}
	for index, want := range []string{"…├─ ", "…└─ "} {
		if got := subagentTitleCell(items[12+index], width); !strings.HasPrefix(got, want) {
			t.Errorf("deep title cell = %q, want elided prefix %q", got, want)
		}
	}
}

func TestAssistantLineColorsOnlyTheAgentLabel(t *testing.T) {
	trueColor(t)
	styleSet := newStyles(themes["default"])
	plain := "  codex: ordinary prose"

	got := styleSet.renderLine(renderedRow{line: &detailLine{label: "codex:", role: detailAssistant, agent: model.AgentCodex}, text: plain, first: true})
	want := styleSet.row.Render("  ") + styleSet.agentStyle(model.AgentCodex).Render("codex:") + styleSet.row.Render(" ordinary prose")
	if got != want {
		t.Fatalf("assistant line styling = %q, want only the label agent-colored as %q", got, want)
	}
}

func TestWrappedAssistantProseDoesNotColorLabelTextOnContinuation(t *testing.T) {
	trueColor(t)
	styleSet := newStyles(themes["default"])
	// The reply exceeds the preview cap, so its text renders as body rows below the
	// head. The filler is wider than the body, so the embedded "codex:" wraps onto a
	// continuation row, where it must keep the neutral style.
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Events: []model.Event{{
		Kind: model.EventAssistantText, Text: strings.Repeat("x", 80) + " codex: still ordinary prose past the preview cap",
	}}}
	detail := newDetailState(session, 80, 16, styleSet)
	detail.press(use("expand all"))
	found := false
	for _, row := range detail.rendered {
		if row.first || !strings.Contains(row.text, "codex:") {
			continue
		}
		found = true
		if got, want := styleSet.renderLine(row), styleSet.row.Render(row.text); got != want {
			t.Fatalf("wrapped assistant prose styling = %q, want neutral continuation %q", got, want)
		}
	}
	if !found {
		t.Fatalf("fixture did not place agent label text on a wrapped continuation: %#v", detail.rendered)
	}
}

func TestUserPromptColorsOnlyTheLabelOverTheFullRowTint(t *testing.T) {
	trueColor(t)
	styleSet := newStyles(themes["default"])
	detail := newDetailState(&model.Session{ID: "lunar", Events: []model.Event{{Kind: model.EventUser, Text: "ordinary prose"}}}, 40, 12, styleSet)
	body, label := detail.rendered[0].text, "you:"
	start := strings.Index(body, label)
	base := lipgloss.NewStyle().Foreground(lipgloss.Color("#ABB2BF")).Background(lipgloss.Color("#262B33"))
	labelStyle := base.Foreground(lipgloss.Color("#98C379")).Bold(true)
	want := base.Render(body[:start]) + labelStyle.Render(label) + base.Render(body[start+len(label):])

	if got := styleSet.renderLine(detail.rendered[0]); got != want {
		t.Fatalf("user prompt styling = %q, want neutral prose and a full-row tint as %q", got, want)
	}
}

func TestRoleLabelsCarryDistinctIdentityColors(t *testing.T) {
	trueColor(t)
	styleSet := newStyles(themes["default"])

	roles := map[string]detailLine{
		"you":     {role: detailUserPrompt},
		"claude":  {role: detailAssistant, agent: model.AgentClaude},
		"harness": {role: detailSystemPrompt},
		"tool":    {role: detailTool},
	}
	seen := make(map[string]string, len(roles))
	for name, line := range roles {
		color := fmt.Sprint(styleSet.labelStyle(&line).GetForeground())
		if prior, clash := seen[color]; clash {
			t.Fatalf("%s and %s share label color %s; roles must be distinguishable", prior, name, color)
		}
		seen[color] = name
	}
}

func TestSubagentAndAdvisorRowsWithMetricsColorTheirLabel(t *testing.T) {
	trueColor(t)
	styleSet := newStyles(themes["default"])
	usage := &model.Usage{InputTokens: 1200, OutputTokens: 300}
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Title: "Scout the ridge", Events: []model.Event{{Kind: model.EventUser, Text: "Scout"}}}
	for _, test := range []struct {
		name  string
		event model.Event
		label string
	}{
		{name: "task", event: model.Event{Kind: model.EventSubagent, ToolInput: "Scout the ridge", Subagent: child}, label: glyphSubagent + " Task"},
		{name: "advisor", event: model.Event{Kind: model.EventAdvisor, Model: "claude-opus-4-1", Usage: usage}, label: glyphSubagent + " advisor(" + shortModelName("claude-opus-4-1") + ")"},
	} {
		t.Run(test.name, func(t *testing.T) {
			detail := newDetailState(&model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{test.event}}, 100, 12, styleSet)
			line := detail.lines[0]
			if line.metrics == "" {
				t.Fatalf("fixture row %q has no metrics", line.text)
			}
			got := styleSet.renderLine(detail.rendered[0])
			if want := styleSet.accent.Render(test.label); !strings.Contains(got, want) {
				t.Fatalf("styled row = %q, want accent label %q", got, want)
			}
		})
	}
}

func TestUserPromptLabelsHarnessAndHumanTurns(t *testing.T) {
	detail := &detailState{}
	for _, test := range []struct {
		name      string
		event     model.Event
		wantLabel string
		wantRole  detailRole
	}{
		{name: "harness", event: model.Event{Kind: model.EventUser, Text: "Injected instructions", Harness: true}, wantLabel: "harness:", wantRole: detailSystemPrompt},
		{name: "human", event: model.Event{Kind: model.EventUser, Text: "Survey the crater"}, wantLabel: "you:", wantRole: detailUserPrompt},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines := detail.userPromptLines(test.event, "prompt", 0)
			if len(lines) != 1 || lines[0].label != test.wantLabel || lines[0].role != test.wantRole {
				t.Fatalf("userPromptLines() = %#v, want one %q line with role %v", lines, test.wantLabel, test.wantRole)
			}
			if !strings.Contains(lines[0].text, test.wantLabel+" "+test.event.Text) {
				t.Errorf("prompt text = %q, want labelled preview", lines[0].text)
			}
		})
	}
}

func TestUserPromptFoldRevealsTheFullPrompt(t *testing.T) {
	prompt := "First instruction line\nSecond instruction line\nThird instruction line"
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{{Kind: model.EventUser, Text: prompt}}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))

	if !detail.lines[0].expandable {
		t.Fatalf("multi-line user prompt expandable = false, want true")
	}
	joined := func() string { return strings.Join(timelineLineTexts(detail.lines), "\n") }
	assert := func(marker string, wantFull bool) {
		t.Helper()
		if header := strings.TrimLeft(detail.lines[0].text, " "); !strings.HasPrefix(header, marker) {
			t.Fatalf("prompt header = %q, want leading %q", header, marker)
		}
		if strings.Contains(joined(), "Third instruction line") != wantFull {
			t.Fatalf("full prompt visible = %t, want %t:\n%s", !wantFull, wantFull, joined())
		}
	}

	assert(glyphExpanded, true)

	detail.press("left")
	assert(glyphCollapsed, false)
	if !strings.Contains(detail.lines[0].text, "First instruction line") {
		t.Fatalf("collapsed prompt = %q, want first-line summary", detail.lines[0].text)
	}

	detail.press("right")
	assert(glyphExpanded, true)
}

func TestTimelineFoldGlyphMatchesExpandableRows(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/lunar/session.jsonl", Events: []model.Event{
		{Kind: model.EventUser, Text: "Single line prompt"},
		{Kind: model.EventUser, Text: "Multi\nline\nprompt"},
		{Kind: model.EventThinking, Text: "Consider the route"},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/lunar/map.go", Detail: &model.ToolDetail{Output: "map ready"}},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/lunar/plain.go"},
		{Kind: model.EventAssistantText, Text: "Route ready"},
	}}
	detail := newDetailState(session, 80, 40, newStyles())

	for _, line := range detail.lines {
		if line.key == "" {
			continue // body rows are not focusable
		}
		trimmed := strings.TrimLeft(line.text, " ")
		hasGlyph := strings.HasPrefix(trimmed, glyphCollapsed) || strings.HasPrefix(trimmed, glyphExpanded)
		if hasGlyph != line.expandable {
			t.Errorf("row %q shows fold glyph = %t, but expandable = %t", line.text, hasGlyph, line.expandable)
		}
	}
}

func timelineLineTexts(lines []detailLine) []string {
	texts := make([]string, len(lines))
	for index, line := range lines {
		texts[index] = line.text
	}
	return texts
}

func TestTimelineIsOneFlatChronologicalList(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Title: "Scout ridge", Models: []string{"claude-opus-4-8"},
		Usage: []model.Usage{{InputTokens: 40_000, OutputTokens: 5_000}}, Cost: model.Cost{USD: 0.32}}
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/lunar/session.jsonl", Subagents: []*model.Session{child}, Events: []model.Event{
		{Kind: model.EventUser, Text: "Chart the route"},
		{Kind: model.EventThinking, Text: "Compare routes"},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/lunar/map.go", Priced: true,
			Usage: &model.Usage{InputTokens: 5_000, OutputTokens: 1_000, CacheReadTokens: 20_000},
			Cost:  model.CostBreakdown{Output: model.CostBuckets{{Tokens: 1_000, RatePerToken: 0.00002}}}},
		{Kind: model.EventSubagent, ToolName: "Task", ToolInput: "Scout ridge", Subagent: child},
		{Kind: model.EventAssistantText, Text: "Route ready",
			Usage: &model.Usage{InputTokens: 3_000, OutputTokens: 4_000, CacheReadTokens: 37_000}},
	}}
	detail := newDetailState(session, 110, 40, newStyles())

	type row struct{ text, metrics string }
	var got []row
	for _, line := range detail.lines {
		got = append(got, row{strings.TrimSpace(line.text), line.metrics})
	}
	// The prompt shows the starting context of the request that it triggered. Each
	// request row shows its context after the output. The subagent row shows the
	// child's own totals because the parent log does not bill them.
	want := []row{
		{"you: Chart the route", "ctx 25k"},
		{"◇ thinking: Compare routes", ""},
		{"⚙ Read(/workspace/lunar/map.go)", "↑20k/0/5000 ↓1000 · $0.02 · ctx 26k"},
		{"⑃ Task(Scout ridge) opus-4.8", "45k · $0.32"},
		{"claude: Route ready", "↑37k/0/3000 ↓4000 · ctx 44k"},
	}
	if len(got) != len(want) {
		t.Fatalf("timeline rows = %d, want %d:\n%s", len(got), len(want), strings.Join(timelineLineTexts(detail.lines), "\n"))
	}
	for index, line := range got {
		if line != want[index] {
			t.Errorf("row %d = %+v, want %+v", index, line, want[index])
		}
	}
}

func TestTimelineLabelsWorkflowAndTaskSubagents(t *testing.T) {
	direct := &model.Session{ID: "direct-scout", Agent: model.AgentClaude, Title: "Inspect shoreline"}
	group := &model.Session{ID: "wf-river-run", Agent: model.AgentClaude, Title: "River survey", Group: true}
	session := &model.Session{ID: "session-workflow", Agent: model.AgentClaude, Subagents: []*model.Session{direct, group}, Events: []model.Event{
		{Kind: model.EventSubagent, ToolName: "Agent", ToolInput: "Inspect shoreline", Subagent: direct},
		{Kind: model.EventSubagent, ToolName: "Workflow", ToolInput: `{"workflow":"unresolved-input"}`, Subagent: group},
	}}
	detail := newDetailState(session, 100, 20, newStyles())
	text := strings.Join(timelineLineTexts(detail.lines), "\n")
	if !strings.Contains(text, "Task(Inspect shoreline)") {
		t.Fatalf("Task row changed:\n%s", text)
	}
	if !strings.Contains(text, "Workflow(River survey)") || strings.Contains(text, "Task({\"workflow\"") {
		t.Fatalf("Workflow row did not use its type and linked title:\n%s", text)
	}
}

func TestTimelineKeepsGrossEventCost(t *testing.T) {
	session := &model.Session{
		ID: "replay", Agent: model.AgentClaude,
		Cost: model.Cost{USD: 0.10}, DuplicatedUSD: 0.04,
		Events: []model.Event{{
			Kind: model.EventAssistantText, Text: "Route ready", Priced: true,
			Usage: &model.Usage{OutputTokens: 10},
			Cost:  model.CostBreakdown{Output: model.CostBuckets{{Tokens: 10, RatePerToken: 0.01}}},
		}},
	}

	detail := newDetailState(session, 100, 20, newStyles())

	if len(detail.lines) != 1 || !strings.Contains(detail.lines[0].metrics, "$0.10") {
		t.Fatalf("timeline metrics = %#v, want gross event cost", detail.lines)
	}
}

func TestHarnessPromptKeepsNextRequestContext(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{
		{Kind: model.EventUser, Text: "Injected instructions", Harness: true},
		{Kind: model.EventAssistantText, Text: "Ready", Usage: &model.Usage{InputTokens: 2_000, CacheReadTokens: 40_000}},
	}}
	detail := newDetailState(session, 80, 20, newStyles())

	if line := detail.lines[0]; line.event.Kind != model.EventUser || line.metrics != "ctx 42k" {
		t.Fatalf("harness prompt = %#v, want EventUser with next request context", line)
	}
}

func TestContextColumnShowsPromptStartAndRequestTotals(t *testing.T) {
	request := func(kind model.EventKind, context int64) model.Event {
		return model.Event{Kind: kind, ToolName: "Read", Text: "Route ready",
			Usage: &model.Usage{InputTokens: 1_000, OutputTokens: 1_000, CacheReadTokens: context - 1_000}}
	}
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/lunar/session.jsonl", Events: []model.Event{
		{Kind: model.EventUser, Text: "Chart the route"},
		request(model.EventToolCall, 10_000),
		request(model.EventAssistantText, 20_000),
		{Kind: model.EventUser, Text: "Now plot the descent"},
		request(model.EventToolCall, 30_000),
		request(model.EventAssistantText, 40_000),
	}}
	detail := newDetailState(session, 120, 40, newStyles())

	var got []string
	for _, line := range detail.lines {
		_, context, found := strings.Cut(line.metrics, "ctx ")
		if !found {
			continue
		}
		got = append(got, context)
	}
	// A prompt shows the starting context of the request that it triggered. A
	// request shows its context after the output.
	want := []string{"10k", "11k", "21k", "30k", "31k", "41k"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("context column = %v, want %v:\n%s", got, want, strings.Join(timelineLineTexts(detail.lines), "\n"))
	}
}

func TestEventRowsShowTheirOwnRequestMetrics(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/lunar/session.jsonl", Events: []model.Event{
		{Kind: model.EventUser, Text: "Chart the route"},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/lunar/map.go",
			Usage: &model.Usage{InputTokens: 2, OutputTokens: 400, CacheReadTokens: 60_000}},
		{Kind: model.EventAssistantText, Text: "Route ready",
			Usage: &model.Usage{InputTokens: 2, OutputTokens: 3_134, CacheReadTokens: 70_000}},
	}}
	detail := newDetailState(session, 120, 40, newStyles())

	var tool, reply detailLine
	for _, line := range detail.lines {
		switch {
		case strings.Contains(line.text, "Read("):
			tool = line
		case strings.HasPrefix(strings.TrimSpace(line.text), "claude:"):
			reply = line
		}
	}
	// humanTokens rounds the tool's 60,402 context tokens to 60k and the reply's
	// 73,136 to 73k.
	for _, want := range []string{"↓400", "ctx 60k"} {
		if !strings.Contains(tool.metrics, want) {
			t.Fatalf("tool metrics = %q, want %q", tool.metrics, want)
		}
	}
	for _, want := range []string{"↓3134", "ctx 73k"} {
		if !strings.Contains(reply.metrics, want) {
			t.Fatalf("reply metrics = %q, want %q", reply.metrics, want)
		}
	}
}

func TestRowsWithoutUsageShowNoMetrics(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{
		{Kind: model.EventUser, Text: "Chart the route"},
		{Kind: model.EventAssistantText, Text: "Route ready"},
	}}
	detail := newDetailState(session, 80, 40, newStyles())

	for _, line := range detail.lines {
		if line.metrics != "" {
			t.Fatalf("row %q shows metrics %q without usage", line.text, line.metrics)
		}
	}
}

func TestSystemAndCompactRowsUseTheSystemPromptTint(t *testing.T) {
	trueColor(t)
	styleSet := newStyles(themes["default"])
	detail := &detailState{styles: styleSet}
	wantStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#ABB2BF")).Background(lipgloss.Color("#2B2A26"))

	for _, kind := range []model.EventKind{model.EventSystem, model.EventCompact} {
		line := detail.eventLines(&model.Session{}, model.Event{Kind: kind, Text: "runtime notice"}, "event")[0]
		plain := fitPlain(line.text, 36, false)
		if got, want := styleSet.renderLine(renderedRow{line: &line, text: plain, first: true}), wantStyle.Render(plain); got != want {
			t.Errorf("%s row styling = %q, want system tint %q", kind, got, want)
		}
	}
}

func TestUsageRowShowsStandardMetricsWithSystemPromptRole(t *testing.T) {
	usage := model.Usage{
		InputTokens:            100,
		OutputTokens:           20,
		CacheReadTokens:        40,
		InputIncludesCacheRead: true,
	}
	event := model.Event{
		Kind:          model.EventUsage,
		Text:          "unattributed usage",
		Model:         "gpt-5.6-sol",
		Usage:         &usage,
		Cost:          model.CostBreakdown{Input: model.CostBuckets{{RatePerToken: 0.001, Tokens: 10}}},
		Priced:        true,
		CostEstimated: true,
	}
	lines := (&detailState{}).eventLines(&model.Session{}, event, "event")
	if len(lines) != 1 || lines[0].role != detailSystemPrompt ||
		!strings.Contains(lines[0].text, "unattributed usage") ||
		!strings.Contains(lines[0].text, "gpt-5.6") ||
		!strings.Contains(lines[0].metrics, "↓20") ||
		!strings.Contains(lines[0].metrics, "ctx 120") ||
		!strings.Contains(lines[0].metrics, "~$0.01") {
		t.Fatalf("usage row = %#v, want system row with request metrics", lines)
	}
}

func TestCompactRowShowsTriggerAndContext(t *testing.T) {
	detail := &detailState{}
	for _, test := range []struct {
		name    string
		trigger string
		post    int64
		want    string
	}{
		{name: "manual", trigger: "manual", post: 20_000, want: "Session manually compacted · ctx 20k"},
		{name: "auto", trigger: "auto", post: 8389, want: "Session automatically compacted · ctx 8389"},
		{name: "unknown trigger, no context", trigger: "", post: 0, want: "Session compacted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			event := model.Event{Kind: model.EventCompact, CompactTrigger: test.trigger, CompactPostTokens: test.post}
			line := detail.eventLines(&model.Session{}, event, "event")[0]
			if got := ansi.Strip(line.text); !strings.Contains(got, test.want) {
				t.Errorf("compact row = %q, want to contain %q", got, test.want)
			}
		})
	}
}

func TestAdvisorRowShowsModelAndMetrics(t *testing.T) {
	detail := &detailState{}
	usage := model.Usage{Model: "claude-fable-5", InputTokens: 1000, OutputTokens: 500}
	event := model.Event{Kind: model.EventAdvisor, Model: "claude-fable-5", Usage: &usage}
	line := detail.eventLines(&model.Session{}, event, "event")[0]
	if got := ansi.Strip(line.text); !strings.Contains(got, "advisor(") || !strings.Contains(got, shortModelName("claude-fable-5")) {
		t.Errorf("advisor row = %q, want advisor(model) label", got)
	}
	if line.metrics == "" {
		t.Errorf("advisor row metrics empty, want token flow from usage")
	}
}

func TestSubagentLineHasNoInlineToggle(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Title: strings.Repeat("Long delegated prompt ", 20), Models: []string{"claude-opus-4-8"}}
	parent := &model.Session{
		ID: "parent", Agent: model.AgentClaude, Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, ToolInput: "Scout terrain", Subagent: child}},
	}
	m := NewModel([]*model.Session{parent}, nil)
	m = send(m, "enter", "right")

	view := m.View()
	if !strings.Contains(view, "Task(Scout terrain) opus-4.8") || strings.Contains(view, "Task(Scout terrain) ▸") {
		t.Fatalf("subagent line retained an inline toggle:\n%s", view)
	}
}

func TestEnterLoadsDetailLazily(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	session := &model.Session{ID: "lazy", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Subagents: []*model.Session{child}}
	nodeLoads, recursiveLoads := 0, 0
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: session,
		loadEvents: func(_ context.Context, loaded *model.Session) error {
			recursiveLoads++
			loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Loaded recursively"}}
			loaded.Subagents[0].Events = []model.Event{{Kind: model.EventUser, Text: "Loaded child recursively"}}
			return nil
		},
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			nodeLoads++
			loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Loaded on open"}}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{session}, registry)

	m, cmd := step(m, "enter")
	if cmd == nil {
		t.Fatal("Enter returned no detail-loading command")
	}
	m = send(m, cmd())

	if view := m.View(); !strings.Contains(view, "Loaded on open") {
		t.Fatalf("detail view did not apply lazy events:\n%s", view)
	}
	if nodeLoads != 1 || recursiveLoads != 0 {
		t.Fatalf("detail loads: node=%d recursive=%d, want node-only root load", nodeLoads, recursiveLoads)
	}
	if got := len(detailStateFromScreen(t, m.detail).session.Subagents[0].Events); got != 0 {
		t.Fatalf("root open loaded %d descendant events, want none", got)
	}
}

func TestOpeningSubagentReloadsNodeOnRevisit(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Title: "Scout terrain"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	childLoads := 0
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			if loaded.ID == child.ID {
				childLoads++
				loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Inspect the ridge"}}
			}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detail = newDetailState(root, m.width, m.height, m.styles)
	m.detailGeneration = 1

	m, cmd := step(m, "enter")
	if cmd == nil || detailStateFromScreen(t, m.detail).loadStatus != detailStatusLoading || !strings.Contains(ansi.Strip(m.View()), "Loading timeline…") {
		t.Fatalf("subagent open did not enter loading state: cmd=%v view=\n%s", cmd != nil, ansi.Strip(m.View()))
	}
	m = send(m, cmd())
	childDetail := detailStateFromScreen(t, m.detail)
	if childDetail.loadStatus != detailStatusLoaded || !strings.Contains(ansi.Strip(m.View()), "Inspect the ridge") {
		t.Fatalf("loaded child did not render its timeline: status=%v\n%s", childDetail.loadStatus, ansi.Strip(m.View()))
	}
	m = send(m, "esc")
	m, cmd = step(m, "enter")
	if cmd == nil || childLoads != 1 || detailStateFromScreen(t, m.detail).loadStatus != detailStatusLoading {
		t.Fatalf("revisit did not start a fresh node load: cmd=%v loads=%d status=%v", cmd != nil, childLoads, detailStateFromScreen(t, m.detail).loadStatus)
	}
	m = send(m, cmd())
	if childLoads != 2 || !strings.Contains(ansi.Strip(m.View()), "Inspect the ridge") {
		t.Fatalf("revisit did not apply the fresh node load: loads=%d\n%s", childLoads, ansi.Strip(m.View()))
	}
}

func TestChildLoaderMutatesCloneUntilResultIsApplied(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	mutated := make(chan *model.Session, 1)
	release := make(chan struct{})
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Clone-only event"}}
			mutated <- loaded
			<-release
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detail = newDetailState(root, m.width, m.height, m.styles)
	m.detailGeneration = 1

	m, cmd := step(m, "enter")
	result := make(chan tea.Msg, 1)
	go func() { result <- cmd() }()
	loadedClone := <-mutated
	if loadedClone == child || len(child.Events) != 0 || len(root.Subagents[0].Events) != 0 || len(detailStateFromScreen(t, m.detail).session.Events) != 0 {
		t.Fatalf("background load crossed clone boundary: clone=%p child=%p events=%d/%d/%d", loadedClone, child, len(child.Events), len(root.Subagents[0].Events), len(detailStateFromScreen(t, m.detail).session.Events))
	}
	close(release)
	message := <-result
	if len(child.Events) != 0 || len(root.Subagents[0].Events) != 0 {
		t.Fatal("completed command mutated the live tree before its message was applied")
	}
	m = send(m, message)
	loadedChild := detailStateFromScreen(t, m.detail).session
	loadedRoot := detailStateFromScreen(t, m.detailStack[0]).session
	if loadedChild != loadedClone {
		t.Fatalf("accepted clone was not installed on its matching screen: child=%p clone=%p", loadedChild, loadedClone)
	}
	if loadedRoot.Subagents[0] != child || loadedRoot.Events[0].Subagent != child || len(child.Events) != 0 {
		t.Fatalf("accepted clone mutated the summary tree: child=%p subagent=%p event=%p events=%d", child, loadedRoot.Subagents[0], loadedRoot.Events[0].Subagent, len(child.Events))
	}
}

func TestZeroEventSubagentSettlesAsEmptyTimeline(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			loaded.Events = nil
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detail = newDetailState(root, m.width, m.height, m.styles)
	m.detailGeneration = 1

	m, cmd := step(m, "enter")
	m = send(m, cmd())
	detail := detailStateFromScreen(t, m.detail)
	view := ansi.Strip(m.View())
	if detail.loadStatus != detailStatusLoaded || !strings.Contains(view, "No timeline events.") || strings.Contains(view, "Loading timeline…") {
		t.Fatalf("zero-event child did not settle: status=%v\n%s", detail.loadStatus, view)
	}
}

func TestPoppedSubagentDiscardsStaleLoad(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Stale child event"}}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detail = newDetailState(root, m.width, m.height, m.styles)
	m.detailGeneration = 1

	m, cmd := step(m, "enter")
	m = send(m, "esc", cmd())

	if detailStateFromScreen(t, m.detail).session != root || len(m.detailStack) != 0 {
		t.Fatalf("stale child load changed the open screen: detail=%#v stack=%d", m.detail, len(m.detailStack))
	}
	if len(root.Subagents[0].Events) != 0 {
		t.Fatalf("stale child load mutated the summary tree: events=%d", len(root.Subagents[0].Events))
	}
}

func TestLateSiblingResultCannotReplaceOpenChild(t *testing.T) {
	alpha := &model.Session{ID: "alpha", Agent: model.AgentClaude, Path: "/workspace/alpha.jsonl", Title: "Alpha"}
	bravo := &model.Session{ID: "bravo", Agent: model.AgentClaude, Path: "/workspace/bravo.jsonl", Title: "Bravo"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{alpha, bravo},
	}
	alphaStarted, bravoStarted := make(chan struct{}), make(chan struct{})
	releaseAlpha, releaseBravo := make(chan struct{}), make(chan struct{})
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			switch loaded.ID {
			case alpha.ID:
				close(alphaStarted)
				<-releaseAlpha
				loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Stale alpha event"}}
			case bravo.ID:
				close(bravoStarted)
				<-releaseBravo
				loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Current bravo event"}}
			}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detail = newDetailState(root, m.width, m.height, m.styles)
	m.detailGeneration = 1
	detail := detailStateFromScreen(t, m.detail)
	detail.openTab(tabSubagents)

	m, alphaCmd := step(m, "enter")
	alphaResult := make(chan tea.Msg, 1)
	go func() { alphaResult <- alphaCmd() }()
	<-alphaStarted
	m = send(m, "esc", "down")
	m, bravoCmd := step(m, "enter")
	bravoResult := make(chan tea.Msg, 1)
	go func() { bravoResult <- bravoCmd() }()
	<-bravoStarted
	close(releaseAlpha)
	m = send(m, <-alphaResult)
	if detail := detailStateFromScreen(t, m.detail); detail.session.ID != bravo.ID || detail.loadStatus != detailStatusLoading {
		t.Fatalf("late sibling result changed open child: session=%q status=%v", detail.session.ID, detail.loadStatus)
	}
	close(releaseBravo)
	m = send(m, <-bravoResult)
	if detail := detailStateFromScreen(t, m.detail); detail.session.ID != bravo.ID || detail.loadStatus != detailStatusLoaded || !strings.Contains(ansi.Strip(m.View()), "Current bravo event") {
		t.Fatalf("matching sibling result did not settle child: session=%q status=%v\n%s", detail.session.ID, detail.loadStatus, ansi.Strip(m.View()))
	}
}

func TestOlderChildResultCannotReplaceReopenedScreen(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	loads := 0
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			loads++
			loaded.Events = []model.Event{{Kind: model.EventUser, Text: fmt.Sprintf("Child load %d", loads)}}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detail = newDetailState(root, m.width, m.height, m.styles)
	m.detailGeneration = 1

	m, oldCmd := step(m, "enter")
	m = send(m, "esc")
	m, currentCmd := step(m, "enter")
	m = send(m, oldCmd())
	if detail := detailStateFromScreen(t, m.detail); detail.loadStatus != detailStatusLoading || strings.Contains(ansi.Strip(m.View()), "Child load 1") {
		t.Fatalf("older child result replaced reopened screen: status=%v\n%s", detail.loadStatus, ansi.Strip(m.View()))
	}
	m = send(m, currentCmd())
	if detail := detailStateFromScreen(t, m.detail); detail.loadStatus != detailStatusLoaded || !strings.Contains(ansi.Strip(m.View()), "Child load 2") {
		t.Fatalf("current child result did not settle reopened screen: status=%v\n%s", detail.loadStatus, ansi.Strip(m.View()))
	}
}

func TestFailedRootRefreshSettlesStaleChildLoad(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			if loaded.ID == root.ID {
				return errors.New("root detail unavailable")
			}
			loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Stale child event"}}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detail = newDetailState(root, m.width, m.height, m.styles)
	m.detailGeneration = 1

	m, childCmd := step(m, "enter")
	replacement := cloneSession(root)
	m, rootCmd := step(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	m = send(m, childCmd())
	if detailStateFromScreen(t, m.detail).loadStatus != detailStatusLoading {
		t.Fatal("stale child result settled before the replacement root result")
	}
	m = send(m, rootCmd())
	detail := detailStateFromScreen(t, m.detail)
	if detail.loadStatus != detailStatusFailed || !strings.Contains(ansi.Strip(m.View()), "detail error: root detail unavailable") {
		t.Fatalf("failed root refresh stranded child: status=%v\n%s", detail.loadStatus, ansi.Strip(m.View()))
	}
}

func TestChildLoadErrorUsesDetailErrorState(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(context.Context, *model.Session) error {
			return errors.New("child detail unavailable")
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detail = newDetailState(root, m.width, m.height, m.styles)
	m.detailGeneration = 1

	m, cmd := step(m, "enter")
	m = send(m, cmd())
	detail := detailStateFromScreen(t, m.detail)
	if detail.loadStatus != detailStatusFailed || detail.err == nil || !strings.Contains(ansi.Strip(m.View()), "detail error: child detail unavailable") {
		t.Fatalf("child error did not use detail error state: status=%v err=%v\n%s", detail.loadStatus, detail.err, ansi.Strip(m.View()))
	}
}

func TestReplaceDetailTreeReloadsOpenChild(t *testing.T) {
	child := &model.Session{
		ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl",
		Events: []model.Event{{Kind: model.EventUser, Text: "Old child event"}},
	}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			if loaded.ID == child.ID {
				loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Fresh child event"}}
			}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detailStack = []detailScreen{newDetailState(root, m.width, m.height, m.styles)}
	m.detail = newDetailState(child, m.width, m.height, m.styles)
	m.detailGeneration = 2

	replacement := cloneSession(root)
	replacement.Subagents[0].Events = nil
	m, rootCmd := step(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	if rootCmd == nil {
		t.Fatal("session update did not reload the open root")
	}
	m, cmd := step(m, rootCmd())
	if cmd == nil || detailStateFromScreen(t, m.detail).loadStatus != detailStatusLoading || !strings.Contains(ansi.Strip(m.View()), "Old child event") {
		t.Fatalf("tree replacement did not reload open child: cmd=%v\n%s", cmd != nil, ansi.Strip(m.View()))
	}
	m = send(m, cmd())
	if detail := detailStateFromScreen(t, m.detail); detail.loadStatus != detailStatusLoaded || detail.session == detailStateFromScreen(t, m.detailStack[0]).session.Subagents[0] {
		t.Fatalf("refreshed child did not replace only its screen: status=%v", detail.loadStatus)
	}
	if events := detailStateFromScreen(t, m.detailStack[0]).session.Subagents[0].Events; len(events) != 0 {
		t.Fatalf("refreshed child mutated summary tree with %d events", len(events))
	}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "Fresh child event") || strings.Contains(view, "Old child event") {
		t.Fatalf("refreshed child timeline is stale:\n%s", view)
	}
}

func TestReplaceDetailTreeKeepsChildRowsDuringReload(t *testing.T) {
	childEvents := func(prefix string, count int) []model.Event {
		events := make([]model.Event, count)
		for index := range events {
			events[index] = model.Event{Kind: model.EventAssistantText, Text: fmt.Sprintf("%s event %02d\n%s event %02d body\n%s event %02d tail", prefix, index, prefix, index, prefix, index)}
		}
		return events
	}
	newModel := func(t *testing.T, freshCount int) Model {
		t.Helper()
		child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Events: childEvents("Old", 12)}
		root := &model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child}}
		registry := source.NewRegistry([]source.Source{detailTestSource{
			session: root,
			loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
				if loaded.ID == child.ID {
					loaded.Events = childEvents("Fresh", freshCount)
				}
				return nil
			},
		}}, source.Options{})
		m := NewModel([]*model.Session{root}, registry)
		m.width, m.height = 80, 10
		m.detailStack = []detailScreen{newDetailState(root, m.width, m.height, m.styles)}
		m.detail = newDetailState(child, m.width, m.height, m.styles)
		m.detailGeneration = 2
		return m
	}
	updateParent := func(t *testing.T, m Model) (Model, tea.Cmd) {
		t.Helper()
		replacement := cloneSession(detailStateFromScreen(t, m.detailStack[0]).session)
		replacement.Subagents[0].Events = nil
		m, rootCmd := step(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
		m, childCmd := step(m, rootCmd())
		view := ansi.Strip(m.View())
		if detailStateFromScreen(t, m.detail).loadStatus != detailStatusLoading || childCmd == nil {
			t.Fatal("parent update did not reload the open child")
		}
		if strings.Contains(view, "Loading timeline…") || !strings.Contains(view, "Old event") {
			t.Fatalf("open child lost its rows while the reload runs:\n%s", view)
		}
		return m, childCmd
	}
	focusedKey := func(detail *detailState) string { return detail.focused().key }

	t.Run("body cursor and scroll", func(t *testing.T) {
		m := newModel(t, 12)
		detail := detailStateFromScreen(t, m.detail)
		detail.press(use("expand all"))
		detail.place(detail.eventRow(3) + 1)
		detail.offset = detail.cursor - 1
		wantLine := detail.cursor
		wantKey, wantOffset := focusedKey(detail), detail.offset

		m, childCmd := updateParent(t, m)
		detail = detailStateFromScreen(t, m.detail)
		if focusedKey(detail) != wantKey || detail.offset != wantOffset || detail.cursor != wantLine {
			t.Fatalf("reloading child: key=%q offset=%d line=%d, want %q/%d/%d", focusedKey(detail), detail.offset, detail.cursor, wantKey, wantOffset, wantLine)
		}
		m = send(m, "down")
		detail = detailStateFromScreen(t, m.detail)
		wantLine++
		if detail.cursor != wantLine {
			t.Fatalf("navigation during reload cursor=%d, want body line %d", detail.cursor, wantLine)
		}
		wantKey, wantOffset = focusedKey(detail), detail.offset

		m = send(m, childCmd())
		detail = detailStateFromScreen(t, m.detail)
		view := ansi.Strip(m.View())
		if detail.loadStatus != detailStatusLoaded || !strings.Contains(view, "Fresh event") || strings.Contains(view, "Old event") {
			t.Fatalf("loaded rows did not replace the previous rows:\n%s", view)
		}
		if focusedKey(detail) != wantKey || detail.offset != wantOffset || detail.cursor != wantLine {
			t.Fatalf("reloaded child: key=%q offset=%d line=%d, want %q/%d/%d", focusedKey(detail), detail.offset, detail.cursor, wantKey, wantOffset, wantLine)
		}
	})

	t.Run("tail follow", func(t *testing.T) {
		m := newModel(t, 14)
		if !detailStateFromScreen(t, m.detail).followingTail() {
			t.Fatal("precondition: open child does not follow the tail")
		}

		m, childCmd := updateParent(t, m)
		if detail := detailStateFromScreen(t, m.detail); !detail.followingTail() {
			t.Fatalf("reloading child stopped following the tail: focus=%d of %d", detail.cursor, len(detail.lines))
		}
		m = send(m, childCmd())
		detail := detailStateFromScreen(t, m.detail)
		if !detail.followingTail() || len(detail.lines) != 14 || !strings.Contains(ansi.Strip(m.View()), "Fresh event 13") {
			t.Fatalf("reloaded child did not follow the new tail: focus=%d of %d\n%s", detail.cursor, len(detail.lines), ansi.Strip(m.View()))
		}
	})
}

func TestReplaceDetailTreePreservesReloadedChildState(t *testing.T) {
	grandchildren := []*model.Session{
		{ID: "alpha", Agent: model.AgentClaude, Path: "/workspace/alpha.jsonl", Title: "Alpha"},
		{ID: "bravo", Agent: model.AgentClaude, Path: "/workspace/bravo.jsonl", Title: "Bravo"},
	}
	events := make([]model.Event, 12)
	for index := range events {
		events[index] = model.Event{Kind: model.EventAssistantText, Text: fmt.Sprintf("Child event %02d", index)}
	}
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Events: events, Subagents: grandchildren}
	root := &model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child}}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			if loaded.ID == child.ID {
				loaded.Events = append([]model.Event(nil), events...)
			}
			return nil
		},
	}}, source.Options{})

	t.Run("timeline focus and viewport", func(t *testing.T) {
		m := NewModel([]*model.Session{root}, registry)
		m.width, m.height = 80, 10
		m.detailStack = []detailScreen{newDetailState(root, m.width, m.height, m.styles)}
		m.detail = newDetailState(child, m.width, m.height, m.styles)
		m.detailGeneration = 2
		detail := detailStateFromScreen(t, m.detail)
		detail.place(3)
		detail.offset = 2
		wantKey := detail.focused().key
		wantOffset := detail.offset

		replacement := cloneSession(root)
		replacement.Subagents[0].Events = nil
		m, cmd := step(m, detailLoadedMsg{generation: 2, session: replacement})
		m = send(m, cmd())
		detail = detailStateFromScreen(t, m.detail)
		if got := detail.focused().key; got != wantKey || detail.offset != wantOffset {
			t.Fatalf("reloaded timeline state: key=%q offset=%d, want key=%q offset=%d", got, detail.offset, wantKey, wantOffset)
		}
	})

	t.Run("subagent interaction during reload", func(t *testing.T) {
		m := NewModel([]*model.Session{root}, registry)
		m.detailStack = []detailScreen{newDetailState(root, m.width, m.height, m.styles)}
		m.detail = newDetailState(child, m.width, m.height, m.styles)
		m.detailGeneration = 2
		detail := detailStateFromScreen(t, m.detail)
		detail.openTab(tabSubagents)
		detail.place(1)

		replacement := cloneSession(root)
		replacement.Subagents[0].Events = nil
		m, cmd := step(m, detailLoadedMsg{generation: 2, session: replacement})
		m = send(m, "up")
		want := detailStateFromScreen(t, m.detail).focusedSubagent().Identity()
		m = send(m, cmd())
		detail = detailStateFromScreen(t, m.detail)
		if detail.tab != tabSubagents || detail.focusedSubagent().Identity() != want {
			t.Fatalf("reloaded Subagents state: tab=%v selected=%#v, want identity %q", detail.tab, detail.focusedSubagent(), want)
		}
	})
}

func TestReplaceDetailTreePreservesChildStateAcrossBurst(t *testing.T) {
	events := make([]model.Event, 12)
	for index := range events {
		events[index] = model.Event{Kind: model.EventAssistantText, Text: fmt.Sprintf("Child event %02d", index)}
	}
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Events: events}
	root := &model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child}}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			if loaded.ID == child.ID {
				loaded.Events = append([]model.Event(nil), events...)
			}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.width, m.height = 80, 10
	m.detailStack = []detailScreen{newDetailState(root, m.width, m.height, m.styles)}
	m.detail = newDetailState(child, m.width, m.height, m.styles)
	detail := detailStateFromScreen(t, m.detail)
	detail.place(3)
	detail.offset = 2
	wantKey := detail.focused().key
	wantOffset := detail.offset

	for generation := uint64(2); generation <= 3; generation++ {
		m.detailGeneration = generation
		replacement := cloneSession(root)
		replacement.Subagents[0].Events = nil
		var cmd tea.Cmd
		m, cmd = step(m, detailLoadedMsg{generation: generation, session: replacement})
		if generation == 3 {
			m = send(m, cmd())
		}
	}
	detail = detailStateFromScreen(t, m.detail)
	if got := detail.focused().key; got != wantKey || detail.offset != wantOffset {
		t.Fatalf("bursty reload state: key=%q offset=%d, want key=%q offset=%d", got, detail.offset, wantKey, wantOffset)
	}
}

func TestReplaceDetailTreeRebindsItemAfterChildLoad(t *testing.T) {
	oldEvent := model.Event{Kind: model.EventToolCall, CallID: "call-route", ToolName: "Bash", Detail: &model.ToolDetail{Output: "old route"}}
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Events: []model.Event{oldEvent}}
	root := &model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child}}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			if loaded.ID == child.ID {
				loaded.Events = []model.Event{{Kind: model.EventToolCall, CallID: "call-route", ToolName: "Bash", Detail: &model.ToolDetail{Output: "fresh route"}}}
			}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m.detailStack = []detailScreen{newDetailState(root, m.width, m.height, m.styles)}
	m.detail = newDetailState(child, m.width, m.height, m.styles)
	m.detailGeneration = 2
	m = send(m, "enter")
	if _, ok := m.detail.(*itemView); !ok {
		t.Fatalf("precondition: child event opened %T, want item", m.detail)
	}

	replacement := cloneSession(root)
	replacement.Subagents[0].Events = nil
	m, cmd := step(m, detailLoadedMsg{generation: 2, session: replacement})
	if _, ok := m.detail.(*itemView); !ok || len(m.detailStack) != 2 || detailStateFromScreen(t, m.detailStack[1]).loadStatus != detailStatusLoading {
		t.Fatalf("tree replacement dropped pending item: detail=%T stack=%d", m.detail, len(m.detailStack))
	}
	m = send(m, cmd())
	item, ok := m.detail.(*itemView)
	if !ok || len(m.detailStack) != 2 {
		t.Fatalf("child completion did not restore item: detail=%T stack=%d", m.detail, len(m.detailStack))
	}
	if item.event.Detail == nil || item.event.Detail.Output != "fresh route" || detailStateFromScreen(t, m.detailStack[1]).loadStatus != detailStatusLoaded {
		t.Fatalf("restored item did not use fresh child event: event=%#v", item.event)
	}
}

func TestReplaceDetailTreeLoadsNestedScreensInEitherOrder(t *testing.T) {
	for _, order := range []string{"ancestor first", "descendant first"} {
		t.Run(order, func(t *testing.T) {
			grandchild := &model.Session{
				ID: "mapper", Agent: model.AgentClaude, Path: "/workspace/mapper.jsonl",
				Events: []model.Event{{Kind: model.EventUser, Text: "Old grandchild event"}},
			}
			child := &model.Session{
				ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Subagents: []*model.Session{grandchild},
				Events: []model.Event{{Kind: model.EventUser, Text: "Old child event"}},
			}
			root := &model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child}}
			registry := source.NewRegistry([]source.Source{detailTestSource{
				session: root,
				loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
					switch loaded.ID {
					case child.ID:
						loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Fresh child event"}}
					case grandchild.ID:
						loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Fresh grandchild event"}}
					}
					return nil
				},
			}}, source.Options{})
			m := NewModel([]*model.Session{root}, registry)
			m.detailStack = []detailScreen{
				newDetailState(root, m.width, m.height, m.styles),
				newDetailState(child, m.width, m.height, m.styles),
			}
			m.detail = newDetailState(grandchild, m.width, m.height, m.styles)
			m.detailGeneration = 2

			replacement := cloneSession(root)
			replacement.Subagents[0].Events = nil
			replacement.Subagents[0].Subagents[0].Events = nil
			m, cmd := step(m, detailLoadedMsg{generation: 2, session: replacement})
			if detailStateFromScreen(t, m.detailStack[1]).loadStatus != detailStatusLoading || detailStateFromScreen(t, m.detail).loadStatus != detailStatusLoading {
				t.Fatal("tree replacement did not mark both nested child screens loading")
			}
			batchMessage := cmd()
			batch, ok := batchMessage.(tea.BatchMsg)
			if !ok || len(batch) != 2 {
				t.Fatalf("nested reload command = %T, want two-command batch", batchMessage)
			}
			messages := make(map[string]tea.Msg, len(batch))
			for _, load := range batch {
				message := load()
				messages[message.(childDetailLoadedMsg).identity] = message
			}
			identities := []string{child.Identity(), grandchild.Identity()}
			if order == "descendant first" {
				slices.Reverse(identities)
			}
			for _, identity := range identities {
				m = send(m, messages[identity])
			}

			rootDetail := detailStateFromScreen(t, m.detailStack[0])
			childDetail := detailStateFromScreen(t, m.detailStack[1])
			grandchildDetail := detailStateFromScreen(t, m.detail)
			if rootDetail.session.Subagents[0].Identity() != childDetail.session.Identity() ||
				childDetail.session.Subagents[0].Identity() != grandchildDetail.session.Identity() {
				t.Fatalf("nested loaded screens lost their summary identities: root=%q child=%q grandchild=%q", rootDetail.session.Subagents[0].Identity(), childDetail.session.Subagents[0].Identity(), grandchildDetail.session.Identity())
			}
			if rootDetail.session.Subagents[0] == childDetail.session || childDetail.session.Subagents[0] == grandchildDetail.session {
				t.Fatal("nested loaded screens mutated their parent summary graphs")
			}
			if childDetail.loadStatus != detailStatusLoaded || grandchildDetail.loadStatus != detailStatusLoaded ||
				childDetail.session.Events[0].Text != "Fresh child event" || grandchildDetail.session.Events[0].Text != "Fresh grandchild event" {
				t.Fatalf("nested reload did not settle with fresh events: child=%#v grandchild=%#v", childDetail.session.Events, grandchildDetail.session.Events)
			}
		})
	}
}

func TestDetailLoadPreservesSubagentSortInput(t *testing.T) {
	current := &model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl"}
	m := NewModel([]*model.Session{current}, nil)
	m.detail = newDetailState(current, m.width, m.height, m.styles)
	detail := detailStateFromScreen(t, m.detail)
	detail.openTab(tabSubagents)
	detail.sort = sortState{kind: columnTitle, active: true}
	m.detailGeneration = 1
	loaded := cloneSession(current)
	loaded.Subagents = []*model.Session{
		{ID: "zulu", Agent: model.AgentClaude, Title: "Zulu"},
		{ID: "alpha", Agent: model.AgentClaude, Title: "Alpha"},
		{ID: "mike", Agent: model.AgentClaude, Title: "Mike"},
	}

	m = send(m, detailLoadedMsg{generation: 1, session: loaded})
	detail = detailStateFromScreen(t, m.detail)
	if detail.tab != tabSubagents || detail.sort != (sortState{kind: columnTitle, active: true}) {
		t.Fatalf("detail load state = tab %v sort %#v, want Subagents with active title sort", detail.tab, detail.sort)
	}
	var got []string
	for _, line := range detail.lines {
		got = append(got, line.subagentSession.ID)
	}
	if !slices.Equal(got, []string{"alpha", "mike", "zulu"}) {
		t.Fatalf("loaded subagent order = %v, want alpha, mike, zulu", got)
	}

	m = clickText(t, m, "Alpha")
	m = send(m, "enter")
	if got := detailStateFromScreen(t, m.detail).session.ID; got != "alpha" {
		t.Fatalf("immediate drill opened %q, want first sorted subagent alpha", got)
	}
}

func TestDrilledDetailFollowsRootLiveUpdate(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Title: "Before"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, "enter", "enter")
	replacement := cloneSession(root)
	replacement.Subagents[0].Title = "After"

	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	if detailStateFromScreen(t, m.detail).session != replacement.Subagents[0] || detailStateFromScreen(t, m.detail).session.Title != "After" || detailStateFromScreen(t, m.detailStack[0]).session != replacement {
		t.Fatalf("drilled detail did not rebind updated root graph: detail=%#v stack=%#v", detailStateFromScreen(t, m.detail).session, detailStateFromScreen(t, m.detailStack[0]).session)
	}
}

func TestSubagentSelectionFollowsIdentityAcrossLiveReorder(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	scout := &model.Session{ID: "scout", UpdatedAt: now, Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	mapper := &model.Session{ID: "mapper", UpdatedAt: now.Add(-time.Minute), Agent: model.AgentCodex, Path: "/workspace/mapper.jsonl"}
	verifier := &model.Session{ID: "verifier", UpdatedAt: now.Add(-2 * time.Minute), Agent: model.AgentClaude, Path: "/workspace/verifier.jsonl"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl",
		Subagents: []*model.Session{scout, mapper, verifier},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(openSubagents(m), "down")

	replacement := cloneSession(root)
	replacement.Subagents = []*model.Session{
		replacement.Subagents[2],
		replacement.Subagents[0],
		replacement.Subagents[1],
	}
	replacement.Subagents[0].UpdatedAt = now.Add(time.Minute)
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})

	if got := detailStateFromScreen(t, m.detail).focusedSubagent(); got != replacement.Subagents[2] {
		t.Fatalf("live reorder selected %#v, want replacement mapper %#v", got, replacement.Subagents[2])
	}
	m = send(m, "enter")
	if detailStateFromScreen(t, m.detail).session != replacement.Subagents[2] {
		t.Fatalf("drill after live reorder opened %q, want mapper", detailStateFromScreen(t, m.detail).session.ID)
	}
}

func TestSubagentSelectionRemainsVisibleAcrossSortedLiveMove(t *testing.T) {
	target := &model.Session{ID: "target", Agent: model.AgentClaude, Path: "/workspace/target.jsonl", Title: "A target"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl",
		Subagents: []*model.Session{target},
	}
	for index := 1; index < 12; index++ {
		root.Subagents = append(root.Subagents, &model.Session{
			ID: fmt.Sprintf("worker-%02d", index), Agent: model.AgentClaude,
			Path: fmt.Sprintf("/workspace/worker-%02d.jsonl", index), Title: fmt.Sprintf("Worker %02d", index),
		})
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(openSubagents(send(m, tea.WindowSizeMsg{Width: 80, Height: 12})), use("TITLE"))

	replacement := cloneSession(root)
	replacement.Subagents[0].Title = "Zulu target"
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	detail := detailStateFromScreen(t, m.detail)
	if got := detail.focusedSubagent(); got.Identity() != target.Identity() {
		t.Fatalf("selected identity after live move = %#v, want target", got)
	}
	selectedRow := detail.cursor
	if selectedRow < detail.offset || selectedRow >= detail.offset+detail.page {
		t.Fatalf("selected row %d outside viewport offset=%d height=%d", selectedRow, detail.offset, detail.page)
	}
}

func TestLiveUpdateRefreshesDrilledBreadcrumbs(t *testing.T) {
	mapper := &model.Session{ID: "mapper", Agent: model.AgentCodex, Path: "/workspace/mapper.jsonl", Title: "Map before"}
	scout := &model.Session{
		ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Title: "Scout before",
		Subagents: []*model.Session{mapper},
	}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Project: "voyage-before", Title: "Plan before",
		Subagents: []*model.Session{scout},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(openSubagents(m), "down", "enter")

	replacement := cloneSession(root)
	replacement.Project = "voyage-after"
	replacement.Title = "Plan after"
	replacement.Subagents[0].Title = "Scout after"
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})

	want := []string{"voyage-after", "Plan after", "Scout after"}
	if !slices.Equal(detailStateFromScreen(t, m.detail).crumbs, want) {
		t.Fatalf("live breadcrumb = %#v, want %#v", detailStateFromScreen(t, m.detail).crumbs, want)
	}
	if got := detailStateFromScreen(t, m.detailStack[0]).crumbs; !slices.Equal(got, []string{"voyage-after"}) {
		t.Fatalf("live root breadcrumb = %#v, want updated project", got)
	}
}

func TestLiveUpdateRefreshesRecursiveSubagentTotals(t *testing.T) {
	mapper := &model.Session{
		ID: "mapper", Agent: model.AgentCodex, Path: "/workspace/mapper.jsonl",
		Messages: 2, ToolCalls: 1, Cost: model.Cost{USD: 0.05, Estimated: true},
	}
	scout := &model.Session{
		ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl",
		Messages: 3, ToolCalls: 2, Cost: model.Cost{USD: 0.10}, Subagents: []*model.Session{mapper},
	}
	root := &model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{scout}}
	m := NewModel([]*model.Session{root}, nil)
	m = openSubagents(m)

	replacement := cloneSession(root)
	replacement.Subagents[0].Subagents[0].ToolCalls = 6
	replacement.Subagents[0].Subagents[0].Cost = model.Cost{USD: 0.25, Estimated: true}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})

	for id, want := range map[string]string{"scout": " 13  ~$0.35 ", "mapper": " 8  ~$0.25 "} {
		found := false
		for _, line := range detailStateFromScreen(t, m.detail).lines {
			found = found || line.subagentSession.ID == id && strings.Contains(line.text, want)
		}
		if !found {
			t.Errorf("%s lacks its refreshed totals %q:\n%s", id, want, view(m))
		}
	}
}

func TestRemovingDrilledRootClearsDetailStack(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl"}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{child},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, "enter", "enter")

	m = send(m, source.SessionUpdate{RemovedPaths: []string{root.Path}})
	if m.detail != nil || len(m.detailStack) != 0 {
		t.Fatalf("removed drilled root left detail state: detail=%#v stack=%d", m.detail, len(m.detailStack))
	}
}

func TestRemovingActiveDescendantFallsBackToSurvivingAncestor(t *testing.T) {
	mapper := &model.Session{ID: "mapper", Agent: model.AgentCodex, Path: "/workspace/mapper.jsonl"}
	scout := &model.Session{
		ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Subagents: []*model.Session{mapper},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: mapper}},
	}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl", Subagents: []*model.Session{scout},
		Events: []model.Event{{Kind: model.EventSubagent, Subagent: scout}},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, "enter")
	for range 2 {
		m = send(m, "enter")
	}

	replacement := cloneSession(root)
	replacement.Subagents[0].Subagents = nil
	replacement.Subagents[0].Events = nil
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	if detailStateFromScreen(t, m.detail).session != replacement.Subagents[0] || len(m.detailStack) != 1 || detailStateFromScreen(t, m.detailStack[0]).session != replacement {
		t.Fatalf("descendant removal fallback: detail=%#v stack=%#v", detailStateFromScreen(t, m.detail).session, m.detailStack)
	}
	m = send(m, "esc")
	if detailStateFromScreen(t, m.detail).session != replacement || len(m.detailStack) != 0 {
		t.Fatalf("back after fallback: detail=%#v stack=%d", detailStateFromScreen(t, m.detail).session, len(m.detailStack))
	}
}

func TestDetailSanitizesToolAndModelFields(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	session := &model.Session{
		ID: "unsafe", Agent: model.AgentKind("claude\nforged"), Models: []string{"model\x1b[31mred"},
		Events: []model.Event{
			{Kind: model.EventToolCall, ToolName: "Read\x1b]8;;invalid\a", ToolInput: "safe\u202ereversed"},
			{Kind: model.EventAdvisor, Model: "advisor\x1b[2J\rmodel"},
			{Kind: model.EventUsage, Text: "unattributed usage", Model: "usage\x1b[31m\u202emodel"},
		},
	}
	m := NewModel([]*model.Session{session}, nil)
	m = send(m, "enter")

	view := m.View()
	if strings.ContainsAny(view, "\r\x1b\a") || strings.ContainsRune(view, '\u202e') {
		t.Fatalf("detail emitted unsafe terminal data %q", view)
	}
}

func TestSubagentsAndBreadcrumbsSanitizeTerminalText(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	child := &model.Session{
		ID:     "mapper",
		Agent:  model.AgentKind("codex\x1b[31m\nforged"),
		Title:  "Map\x1b]8;;https://invalid.example\a ridge\u202e",
		Models: []string{"gpt\t5\x1b[2J"},
	}
	root := &model.Session{
		ID: "route", Agent: model.AgentClaude, Project: "voyage\x1b[31m\u202e", Title: "Plan route\nforged",
		Subagents: []*model.Session{child},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = openSubagents(send(m, tea.WindowSizeMsg{Width: 20, Height: 8}))

	assertSafe := func(name, view string) {
		t.Helper()
		if strings.ContainsAny(view, "\r\x1b\a") || strings.ContainsRune(view, '\u202e') {
			t.Fatalf("%s emitted unsafe terminal data %q", name, view)
		}
		for number, line := range strings.Split(view, "\n") {
			if width := ansi.StringWidth(line); width > 20 {
				t.Fatalf("%s line %d width = %d, want <= 20: %q", name, number+1, width, line)
			}
		}
	}
	assertSafe("Subagents table", m.View())
	m = send(m, "enter")
	assertSafe("drilled breadcrumb", m.View())
}

func TestExpandedToolDetailIsPlainTerminalText(t *testing.T) {
	session := &model.Session{ID: "unsafe", Agent: model.AgentClaude, Events: []model.Event{
		{Kind: model.EventUser, Text: "Inspect the route"},
		{Kind: model.EventToolCall, ToolName: "Grep", ToolInput: "ridge", Detail: &model.ToolDetail{
			Diff:   "\x1b[31m-old route\x1b[0m\n\x1b[32m+new  route\u202e\x1b[0m",
			Output: "route\rrewritten\x1b]8;;https://invalid.example\a link\x1b]8;;\a",
			Input:  "{\n\t\"query\": \"ridge\"\n}",
		}},
	}}
	detail := newDetailState(session, 80, 18, newStyles())
	detail.press(use("expand all"))
	var rows []string
	for _, line := range detail.lines {
		rows = append(rows, line.text)
	}
	plain := strings.Join(rows, "\n")
	if strings.ContainsAny(plain, "\r\t\x1b\a") || strings.ContainsRune(plain, '\u202e') {
		t.Fatalf("expanded detail retained unsafe terminal data %q", plain)
	}
	for _, want := range []string{"-old route", "+new  route", "route rewritten", `"query": "ridge"`} {
		if !strings.Contains(plain, want) {
			t.Errorf("sanitized detail missing %q:\n%s", want, plain)
		}
	}
	wantRoles := map[string]detailRole{"-old route": detailDiffRemove, "+new  route ": detailDiffAdd}
	for _, line := range detail.lines {
		for text, want := range wantRoles {
			if !strings.HasSuffix(line.text, text) {
				continue
			}
			if line.role != want {
				t.Errorf("sanitized diff line %q role = %v, want %v", text, line.role, want)
			}
			delete(wantRoles, text)
		}
	}
	if len(wantRoles) != 0 {
		t.Fatalf("sanitized diff roles missing for %#v", wantRoles)
	}
}

func TestExpandedMessageKeepsBlankLinesAndIndentation(t *testing.T) {
	text := "First paragraph.\n\n    indented line\n\nLast paragraph."
	session := &model.Session{ID: "paragraphs", Agent: model.AgentClaude, Events: []model.Event{
		{Kind: model.EventUser, Text: text},
		{Kind: model.EventAssistantText, Text: text},
	}}
	detail := newDetailState(session, 80, 24, newStyles())
	detail.press(use("expand all"))

	var body []string
	for _, line := range detail.lines {
		if line.expandable {
			body = body[:0]
			continue
		}
		body = append(body, strings.TrimRight(line.text, " "))
	}
	rendered := strings.Join(body, "\n")
	if !strings.Contains(rendered, "First paragraph.\n\n") || !strings.Contains(rendered, "\n\n  Last paragraph.") {
		t.Errorf("expanded message lost its paragraph breaks:\n%q", rendered)
	}
	if !strings.Contains(rendered, "    indented line") {
		t.Errorf("expanded message lost its indentation:\n%q", rendered)
	}
}

func TestDetailOverviewLeavesOutWhatIsUnknown(t *testing.T) {
	overview := func(session *model.Session, width int) string {
		d := newDetailState(session, width, 24, newStyles(Theme{Name: "mono"}))
		d.now = goldenNow
		d.openTab(tabOverview)
		var rows []string
		for i := range d.count {
			rows = append(rows, strings.TrimRight(d.line(i).plain, " "))
		}
		return strings.Join(rows, "\n")
	}
	if got, want := overview(&model.Session{ID: "mission", Agent: model.AgentClaude}, 80), "Agent       claude\n\nTotal cost  $0.00"; got != want {
		t.Fatalf("sparse overview:\n%s", got)
	}

	child := &model.Session{Agent: model.AgentClaude, Requests: []model.RequestUsage{{USD: 2}}}
	full := &model.Session{
		ID: "mission", Agent: model.AgentClaude, Title: "Plan the lunar route\nignored", Project: "mission-control",
		CWD: "/srv/fictional/deep/telemetry", Models: []string{"claude-opus-4-8", "claude-fable-5"}, GitBranch: "orbit/alpha",
		StartedAt: goldenNow.Add(-26 * time.Hour), UpdatedAt: goldenNow.Add(-3 * time.Hour), Subagents: []*model.Session{child},
		Requests: []model.RequestUsage{{USD: 6}, {USD: 4}}, DuplicatedRequests: []bool{false, true},
	}
	want := strings.TrimSpace(`
Title       Plan the lunar
            route

Agent       claude
Models      opus-4.8, fable-5
Project     mission-control
Folder      /srv/fictional/dee
            p/telemetry
Branch      orbit/alpha

Started     2026-01-01 04:04
Updated     2026-01-02 03:04,
            3h ago

Total cost  $8.00`)
	if got := overview(full, 34); got != want {
		t.Fatalf("overview:\n%s", got)
	}

	tree := ledgerSession(&model.Session{
		Models: []string{"claude-opus-4-8", "gpt-5.6"},
		Subagents: []*model.Session{ledgerSession(&model.Session{Models: []string{"gpt-5.6-sol", "nebula"}}, cost.Table{"gpt-5.6-sol": {Input: 1}},
			model.Usage{Model: "nebula", InputTokens: 1}, model.Usage{Model: "gpt-5.6-sol", InputTokens: 9})},
	}, cost.Table{"claude-opus-4-8": {Input: 1}, "gpt-5.6": {Input: 1}}, model.Usage{Model: "gpt-5.6", InputTokens: 1}, model.Usage{Model: "claude-opus-4-8", InputTokens: 5})
	if got := overview(tree, 80); !strings.Contains(got, "Models      gpt-5.6, opus-4.8, nebula!\n") {
		t.Fatalf("models out of the order of their cost:\n%s", got)
	}
}

func TestFirstLineKeepsTimelineTerse(t *testing.T) {
	if got := firstLine("First instruction\nSecond instruction"); got != "First instruction" {
		t.Fatalf("firstLine() = %q, want first line only", got)
	}
}

func TestTimelineBodyLinesOverLineCapElidesWholeLines(t *testing.T) {
	lines := make([]string, detailPreviewLineCap+2)
	for index := range lines {
		lines[index] = fmt.Sprintf("route-%02d", index)
	}
	want := append(slices.Clone(lines[:19]), "… 3 lines hidden …")
	want = append(want, lines[22:]...)

	if got := timelineBodyLines(strings.Join(lines, "\n")); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() = %#v, want %#v", got, want)
	}
}

func TestTimelineBodyLinesOverRuneBudgetElidesWholeLines(t *testing.T) {
	head := strings.Repeat("h", 2_000)
	tail := strings.Repeat("t", 2_000)
	text := strings.Join([]string{head, strings.Repeat("m", 2_000), tail}, "\n")
	want := []string{head, "… 1 line hidden …", tail}

	if got := timelineBodyLines(text); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() = %#v, want %#v", got, want)
	}
}

func TestTimelineBodyLinesCountsLineBreaksAgainstRuneBudget(t *testing.T) {
	lines := make([]string, detailPreviewLineCap)
	for index := range lines {
		lines[index] = strings.Repeat("x", 102)
	}
	want := append(slices.Clone(lines[:19]), "… 1 line hidden …")
	want = append(want, lines[20:]...)

	if got := timelineBodyLines(strings.Join(lines, "\n")); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() returned %d lines, want one source line elided", len(got))
	}
}

func TestTimelineBodyLinesIncludesMarkerInRuneBudget(t *testing.T) {
	lines := make([]string, detailPreviewLineCap)
	for index := range lines {
		lines[index] = strings.Repeat("x", 104)
	}
	want := append(slices.Clone(lines[:19]), "… 2 lines hidden …")
	want = append(want, lines[21:]...)

	got := timelineBodyLines(strings.Join(lines, "\n"))
	if !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() returned %d lines, want two source lines elided", len(got))
	}
	if runes := utf8.RuneCountInString(strings.Join(got, "\n")); runes > detailPreviewRuneCap {
		t.Fatalf("timelineBodyLines() rendered %d runes, want <= %d", runes, detailPreviewRuneCap)
	}
}

func TestTimelineBodyLinesOverBothLimitsUsesOneAccurateMarker(t *testing.T) {
	lines := make([]string, 50)
	for index := range lines {
		lines[index] = fmt.Sprintf("route-%02d-", index) + strings.Repeat("x", 191)
	}
	want := append(slices.Clone(lines[:10]), "… 30 lines hidden …")
	want = append(want, lines[40:]...)

	if got := timelineBodyLines(strings.Join(lines, "\n")); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() = %#v, want %#v", got, want)
	}
}

func TestTimelineBodyLinesLongSingleLineEndsWithEllipsis(t *testing.T) {
	text := strings.Repeat("航", detailPreviewRuneCap+100)
	want := []string{strings.Repeat("航", detailPreviewRuneCap-1) + "…"}

	if got := timelineBodyLines(text); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() returned %d lines with %d runes, want one line with %d runes", len(got), len([]rune(strings.Join(got, "\n"))), len([]rune(want[0])))
	}
}

func TestTimelineBodyLinesLongANSISequenceKeepsVisibleContent(t *testing.T) {
	control := "\x1b]0;" + strings.Repeat("x", 5_000) + "\x07"
	text := control + strings.Repeat("A", 5_000)
	want := []string{strings.Repeat("A", detailPreviewRuneCap-1) + "…"}

	got := timelineBodyLines(text)
	if !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() rendered %q, want visible content with trailing ellipsis", model.TerminalText(strings.Join(got, "\n")))
	}
}

func TestTimelineBodyLinesTwoLongLinesKeepsTruncatedHead(t *testing.T) {
	marker := "… 1 line hidden …"
	lineRunes := detailPreviewRuneCap - utf8.RuneCountInString(marker) - 1
	text := strings.Repeat("A", 5_000) + "\n" + strings.Repeat("B", 5_000)
	want := []string{strings.Repeat("A", lineRunes-1) + "…", marker}

	if got := timelineBodyLines(text); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() = %#v, want a truncated head line and marker", got)
	}
}

func TestTimelineBodyLinesThreeLongLinesKeepsTruncatedHead(t *testing.T) {
	marker := "… 2 lines hidden …"
	lineRunes := detailPreviewRuneCap - utf8.RuneCountInString(marker) - 1
	text := strings.Join([]string{strings.Repeat("A", 5_000), strings.Repeat("B", 5_000), strings.Repeat("C", 5_000)}, "\n")
	want := []string{strings.Repeat("A", lineRunes-1) + "…", marker}

	if got := timelineBodyLines(text); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() = %#v, want a truncated head line and marker", got)
	}
}

func TestTimelineBodyLinesLongHeadAndShortTailKeepsBoth(t *testing.T) {
	tail := "short tail line"
	lineRunes := detailPreviewRuneCap - utf8.RuneCountInString(tail) - 1
	text := strings.Repeat("A", 5_000) + "\n" + tail
	want := []string{strings.Repeat("A", lineRunes-1) + "…", tail}

	if got := timelineBodyLines(text); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() = %#v, want truncated head and whole tail", got)
	}
}

func TestTimelineBodyLinesBlankHeadStillKeepsContent(t *testing.T) {
	text := "\n" + strings.Repeat("A", 5_000)
	want := []string{"", strings.Repeat("A", detailPreviewRuneCap-2) + "…"}

	if got := timelineBodyLines(text); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() = %#v, want blank head and truncated content", got)
	}
}

func TestTimelineBodyLinesBlankWindowsStillKeepMiddleContent(t *testing.T) {
	lines := make([]string, detailPreviewLineCap)
	lines[19] = strings.Repeat("A", 5_000)
	want := slices.Clone(lines)
	want[19] = strings.Repeat("A", 4_056) + "…"

	if got := timelineBodyLines(strings.Join(lines, "\n")); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() returned %d rows without the expected middle content", len(got))
	}
}

func TestTimelineBodyLinesBlankWindowsOverLineCapKeepContent(t *testing.T) {
	lines := make([]string, detailPreviewLineCap+1)
	lines[19] = strings.Repeat("A", 5_000)
	want := make([]string, detailPreviewLineCap)
	want[19] = strings.Repeat("A", 4_038) + "…"
	want[20] = "… 2 lines hidden …"

	if got := timelineBodyLines(strings.Join(lines, "\n")); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() returned %d rows without the expected content and marker", len(got))
	}
}

func TestTimelineBodyLinesBlankWindowsKeepShortMiddleWhole(t *testing.T) {
	lines := make([]string, detailPreviewLineCap+1)
	lines[19] = "visible middle"
	want := make([]string, detailPreviewLineCap)
	want[19] = lines[19]
	want[20] = "… 2 lines hidden …"

	if got := timelineBodyLines(strings.Join(lines, "\n")); !slices.Equal(got, want) {
		t.Fatalf("timelineBodyLines() = %#v, want whole middle line and marker", got)
	}
}

func TestTimelineBodyLinesFormattingOnlyWindowsKeepVisibleContent(t *testing.T) {
	lines := make([]string, detailPreviewLineCap+1)
	for index := range lines {
		lines[index] = " \t\x1b[31m\x1b[0m"
	}
	lines[19] = strings.Repeat("A", 5_000)

	got := timelineBodyLines(strings.Join(lines, "\n"))
	if !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, "A") }) {
		t.Fatalf("timelineBodyLines() hid the only visibly non-blank source line")
	}
	if len(got) > detailPreviewLineCap {
		t.Fatalf("timelineBodyLines() returned %d rows, want <= %d", len(got), detailPreviewLineCap)
	}
	if runes := utf8.RuneCountInString(strings.Join(got, "\n")); runes > detailPreviewRuneCap {
		t.Fatalf("timelineBodyLines() rendered %d runes, want <= %d", runes, detailPreviewRuneCap)
	}
}

func TestDetailHasBodyUsesTimelineInputProjection(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{name: "rune-bounded lines", input: strings.Repeat("a", 2_500) + "\n" + strings.Repeat("b", 2_500), want: true},
		{name: "newline retained in head", input: "first\n" + strings.Repeat("b", 5_000), want: true},
		{name: "long multiline preview", input: strings.Repeat("a", 5_000) + "\n" + strings.Repeat("b", 5_000), want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			event := model.Event{
				Kind: model.EventToolCall, ToolName: "exec_command",
				Detail: &model.ToolDetail{Input: test.input},
			}
			if got := detailHasBody(event); got != test.want {
				t.Fatalf("detailHasBody() = %t, want %t for timeline projection %#v", got, test.want, timelineBodyLines(test.input))
			}
		})
	}
}

func TestDetailTimelineStartsCollapsed(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Events: []model.Event{
		{Kind: model.EventUser, Text: "Survey the crater\nCheck the ridge"},
		{Kind: model.EventThinking, Text: "Choose the safest route"},
		{Kind: model.EventToolCall, ToolName: "exec_command", ToolInput: "survey --ridge", Detail: &model.ToolDetail{Output: "route clear"}},
		{Kind: model.EventAssistantText, Text: "The ridge route is clear.\nSurvey complete."},
	}}
	detail := newDetailState(session, 80, 20, newStyles())

	var rows []string
	for _, line := range detail.lines {
		rows = append(rows, strings.TrimSpace(line.text))
		if line.key == "" || line.expandable && !strings.HasPrefix(strings.TrimSpace(line.text), glyphCollapsed) {
			t.Errorf("default row = %q, want an event header with a collapsed glyph when expandable", line.text)
		}
	}
	if len(rows) != len(session.Events) || !slices.Contains(rows, glyphSecondary+" thinking: Choose the safest route") || strings.Contains(strings.Join(rows, "\n"), "route clear") {
		t.Fatalf("default timeline rows = %#v, want one header per event without tool output", rows)
	}
	if detail.defaultExpanded {
		t.Fatal("defaultExpanded = true, want false")
	}
	if len(detail.expanded) != 0 {
		t.Fatalf("default expansion overrides = %#v, want empty map", detail.expanded)
	}
}

func TestDetailTimelineOpensAtNewestEvent(t *testing.T) {
	events := []model.Event{{Kind: model.EventUser, Text: "Survey the crater"}}
	for index := range 8 {
		events = append(events, model.Event{Kind: model.EventThinking, Text: fmt.Sprintf("Observation %02d", index)})
	}
	events = append(events, model.Event{Kind: model.EventAssistantText, Text: "Newest route confirmed"})
	detail := newDetailState(&model.Session{ID: "lunar", Agent: model.AgentCodex, Events: events}, 80, 10, newStyles())

	wantOffset := max(0, len(detail.rendered)-detail.page)
	if detail.cursor != len(detail.lines)-1 || detail.offset != wantOffset {
		t.Fatalf("open state = focus %d/%d offset %d/%d, want last focusable at bottom", detail.cursor, len(detail.lines)-1, detail.offset, wantOffset)
	}
	if view := ansi.Strip(detail.frame().render(nil)); !strings.Contains(view, "Newest route confirmed") {
		t.Fatalf("newest event is not visible on open:\n%s", view)
	}
}

func TestMouseHotPathAvoidsCloningRenderedTimeline(t *testing.T) {
	events := make([]model.Event, 20_000)
	for index := range events {
		events[index] = model.Event{Kind: model.EventUser, Text: fmt.Sprintf("Instruction %04d", index)}
	}
	m := NewModel([]*model.Session{{ID: "route", Agent: model.AgentCodex, Events: events}}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 12}, "enter")
	before := detailStateFromScreen(t, m.detail)
	before.place(0)

	m = send(m, tea.MouseMsg{Action: tea.MouseActionMotion, X: 2, Y: 6})
	if detailStateFromScreen(t, m.detail) != before {
		t.Fatal("ignored mouse motion cloned the detail timeline")
	}
	m = send(m, tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	after := detailStateFromScreen(t, m.detail)
	if after == before || &after.rendered[0] != &before.rendered[0] || after.cursor != 1 {
		t.Fatalf("wheel clone detail=%t rows shared=%t cursor=%d", after != before, &after.rendered[0] == &before.rendered[0], after.cursor)
	}
	moved := detailStateFromScreen(t, send(m, "up").detail)
	if moved.cursor != 0 || after.cursor == 0 || &moved.rendered[0] != &after.rendered[0] {
		t.Fatal("up must move only the new cursor and share the rendered timeline")
	}
}

func TestPinnedDetailTimelineFollowsLiveUpdate(t *testing.T) {
	events := []model.Event{{Kind: model.EventUser, Text: "Survey the crater"}}
	for index := range 8 {
		events = append(events, model.Event{Kind: model.EventThinking, Text: fmt.Sprintf("Observation %02d", index)})
	}
	root := &model.Session{ID: "lunar", Agent: model.AgentCodex, Path: "/workspace/crater/rollout.jsonl", Events: events}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 10}, "enter")
	replacement := cloneSession(root)
	replacement.Events = append(replacement.Events, model.Event{Kind: model.EventAssistantText, Text: "Newest telemetry sample"})

	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	detail := detailStateFromScreen(t, m.detail)
	if !(detail.offset+detail.page >= detail.count) || detail.cursor != len(detail.lines)-1 {
		t.Fatalf("tail-follow state = bottom %t focus %d/%d", (detail.offset+detail.page >= detail.count), detail.cursor, len(detail.lines)-1)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Newest telemetry sample") {
		t.Fatalf("tail-follow did not reveal newest event:\n%s", view)
	}
}

func TestCursorMovedOffTheNewestEventStopsTailFollowing(t *testing.T) {
	events := []model.Event{{Kind: model.EventUser, Text: "Survey the crater"}}
	for index := range 60 {
		events = append(events, model.Event{Kind: model.EventThinking, Text: fmt.Sprintf("Observation %02d", index)})
	}
	root := &model.Session{ID: "lunar", Agent: model.AgentCodex, Path: "/workspace/crater/rollout.jsonl", Events: events}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 120, Height: 40}, "enter", "up", "up", "up")
	// The cursor moved up within the last screenful, so the viewport is still at
	// the bottom. Tail-following must depend on the cursor, not the viewport.
	before := detailStateFromScreen(t, m.detail)
	offset, focusKey := before.offset, before.focused().key
	if !(before.offset+before.page >= before.count) {
		t.Fatalf("test setup viewport offset = %d, want a bottom-pinned viewport", offset)
	}
	replacement := cloneSession(root)
	replacement.Events = append(replacement.Events, model.Event{Kind: model.EventAssistantText, Text: "Newest telemetry sample"})

	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	after := detailStateFromScreen(t, m.detail)
	if after.offset != offset || after.focused().key != focusKey {
		t.Fatalf("live update moved from offset %d key %q to offset %d key %q", offset, focusKey, after.offset, after.focused().key)
	}

	m = send(m, row(last))
	if resumed := detailStateFromScreen(t, m.detail); !resumed.followingTail() {
		t.Fatalf("end did not resume tail-following: focus %d/%d offset %d", resumed.cursor, len(resumed.lines)-1, resumed.offset)
	}
}

func TestScrolledDetailTimelinePreservesPositionOnLiveUpdate(t *testing.T) {
	events := []model.Event{{Kind: model.EventUser, Text: "Survey the crater"}}
	for index := range 8 {
		events = append(events, model.Event{Kind: model.EventThinking, Text: fmt.Sprintf("Observation %02d", index)})
	}
	root := &model.Session{ID: "lunar", Agent: model.AgentCodex, Path: "/workspace/crater/rollout.jsonl", Events: events}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 7}, "enter", row(0), row(5))
	before := detailStateFromScreen(t, m.detail)
	offset := before.offset
	focusKey := before.focused().key
	if offset == 0 || (before.offset+before.page >= before.count) {
		t.Fatalf("test setup offset = %d with bottom %t, want a non-bottom scrolled position", offset, (before.offset+before.page >= before.count))
	}
	replacement := cloneSession(root)
	replacement.Events = append(replacement.Events, model.Event{Kind: model.EventAssistantText, Text: "Newest telemetry sample"})

	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	after := detailStateFromScreen(t, m.detail)
	if after.offset != offset || after.focused().key != focusKey {
		t.Fatalf("scrolled update moved from offset %d key %q to offset %d key %q", offset, focusKey, after.offset, after.focused().key)
	}
}

func TestPinnedDetailTimelineStaysPinnedAcrossResize(t *testing.T) {
	root := &model.Session{
		ID: "lunar", Agent: model.AgentCodex, Path: "/workspace/crater/rollout.jsonl",
		Events: []model.Event{
			{Kind: model.EventUser, Text: "Survey the crater"},
			{Kind: model.EventAssistantText, Text: "Telemetry nominal"},
			{Kind: model.EventUser, Text: "Continue mapping"},
			{Kind: model.EventAssistantText, Text: "Ridge mapped cleanly"},
			{Kind: model.EventUser, Text: "Report status"},
			{Kind: model.EventAssistantText, Text: "Newest telemetry sample"},
		},
	}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 100, Height: 10}, "enter", tea.WindowSizeMsg{Width: 28, Height: 10})
	if detail := detailStateFromScreen(t, m.detail); !(detail.offset+detail.page >= detail.count) {
		t.Fatalf("resized pinned timeline offset = %d/%d, want bottom anchor", detail.offset, len(detail.rendered))
	}

	replacement := cloneSession(root)
	replacement.Events = append(replacement.Events, model.Event{Kind: model.EventAssistantText, Text: "Final telemetry sample"})
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	detail := detailStateFromScreen(t, m.detail)
	view := ansi.Strip(m.View())
	// The appended reply is the last row, so it is on screen only if the resized
	// Timeline still follows the tail.
	if !(detail.offset+detail.page >= detail.count) || !strings.Contains(view, "Final") {
		t.Fatalf("post-resize tail-follow bottom=%t:\n%s", (detail.offset+detail.page >= detail.count), view)
	}
}

func TestRightExpandsDefaultCollapsedTool(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Events: []model.Event{
		{Kind: model.EventUser, Text: "Survey the crater"},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/route.go", Detail: &model.ToolDetail{Output: "the ridge route is clear"}},
		{Kind: model.EventAssistantText, Text: "The ridge route is clear."},
	}}
	detail := newDetailState(session, 80, 20, newStyles())
	for index, item := range detail.lines {
		if item.event.Kind == model.EventToolCall {
			detail.place(detail.firstRenderedRow(index))

			break
		}
	}
	toolKey := detail.focused().key

	detail.press("right")

	if expanded, ok := detail.expanded[toolKey]; !ok || !expanded || !detail.isExpanded(toolKey) {
		t.Fatalf("tool override = %v, present %t, effective %t; want explicit expansion", expanded, ok, detail.isExpanded(toolKey))
	}
	foundOutput := false
	for _, line := range detail.lines {
		if line.key == "" && strings.Contains(line.text, "the ridge route is clear") {
			foundOutput = true
		}
	}
	if !foundOutput {
		t.Fatal("expanded tool has no output row")
	}
}

func TestShrinkingTimelineAtTheBottomKeepsTheViewportFilled(t *testing.T) {
	events := []model.Event{{Kind: model.EventUser, Text: "Survey the crater"}}
	for index := range 20 {
		events = append(events, model.Event{Kind: model.EventThinking, Text: fmt.Sprintf("Observation %02d", index)})
	}
	events = append(events, model.Event{Kind: model.EventAssistantText, Text: strings.Repeat("ridge telemetry ", 12) + "\nsecond line\nthird line"})
	detail := newDetailState(&model.Session{ID: "lunar", Agent: model.AgentCodex, Events: events}, 60, 16, newStyles())
	detail.press(use("expand all"))
	detail.press(row(last))
	rowsBefore := len(detail.rendered)

	detail.press("left")

	maxOffset := max(0, len(detail.rendered)-detail.page)
	if len(detail.rendered) >= rowsBefore || detail.offset > maxOffset {
		t.Fatalf("rows %d -> %d, offset = %d, want shrunk content with offset <= %d", rowsBefore, len(detail.rendered), detail.offset, maxOffset)
	}
}

func TestTimesAreLocal(t *testing.T) {
	time.Local = time.FixedZone("ahead", 9*60*60)
	t.Cleanup(func() { time.Local = time.UTC })
	started := time.Date(2026, 1, 1, 14, 0, 0, 0, time.UTC)
	m := send(NewModel([]*model.Session{{
		ID: "route", Agent: model.AgentClaude, StartedAt: started, UpdatedAt: started.Add(2 * time.Hour),
		Events: []model.Event{{Timestamp: started.Add(2 * time.Hour), Kind: model.EventUser, Text: "Cross the date line"}},
	}}, nil), "enter", use("clock time"))
	for name, shown := range map[string]string{
		"Jan 2 01:00:00   you:":         view(m),
		"absolute time  Jan 2 01:00:00": view(send(m, "enter")),
		"Started     2026-01-01 23:00":  view(send(m, use("Overview"))),
	} {
		if !strings.Contains(shown, name) {
			t.Errorf("missing %q:\n%s", name, shown)
		}
	}
}

func TestTimelineGutterShowsRelativeEventTime(t *testing.T) {
	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	session := &model.Session{ID: "route", Agent: model.AgentClaude, Events: []model.Event{{
		Timestamp: now.Add(-5 * time.Minute), Kind: model.EventUser, Text: "Survey the crater",
	}}}
	detail := newDetailState(session, 80, 12, newStyles())
	detail.now = now
	detail.rebuild()

	if line := detail.line(0).plain; !strings.HasPrefix(line, "  5m   you:") {
		t.Fatalf("relative timeline row = %q, want fixed right-aligned 5m gutter", line)
	}
}

func TestTimelineGutterKeepsAbsoluteAndContinuationWidthsFixed(t *testing.T) {
	started := time.Date(2026, time.July, 19, 23, 55, 0, 0, time.UTC)
	eventTime := time.Date(2026, time.July, 20, 11, 55, 7, 0, time.UTC)
	session := &model.Session{
		ID: "route", Agent: model.AgentClaude, StartedAt: started, UpdatedAt: eventTime,
		Events: []model.Event{
			{Timestamp: eventTime, Kind: model.EventUser, Text: strings.Repeat("charted route ", 12)},
			{Kind: model.EventSystem, Text: "timestamp unavailable"},
		},
	}
	detail := newDetailState(session, 40, 16, newStyles())
	detail.clockTime = true
	detail.defaultExpanded = true
	detail.rebuild()

	gutterWidth := detail.gutterWidth()
	if gutterWidth != detailDatedTimeWidth+detailTimeGapWidth {
		t.Fatalf("dated gutter width = %d, want %d", gutterWidth, detailDatedTimeWidth+detailTimeGapWidth)
	}
	if got := ansi.Cut(detail.line(0).plain, 0, gutterWidth); got != "Jul 20 11:55:07 " {
		t.Fatalf("absolute gutter = %q, want dated seconds clock", got)
	}
	continuations := 0
	for index, row := range detail.rendered {
		text := detail.line(index).plain
		if width := ansi.StringWidth(text); width != contentWidth(detail.width) {
			t.Errorf("rendered row %d width = %d, want %d", index, width, contentWidth(detail.width))
		}
		if !row.first {
			continuations++
		}
		if !row.first && strings.TrimSpace(ansi.Cut(text, 0, gutterWidth)) != "" {
			t.Errorf("continuation row %d gutter is not blank: %q", index, text)
		}
	}
	if continuations == 0 {
		t.Fatal("fixture has no wrapped continuation rows")
	}
	zeroStart := detail.firstRenderedRow(len(detail.lines) - 1)
	if got := strings.TrimSpace(ansi.Cut(detail.line(zeroStart).plain, 0, gutterWidth)); got != "" {
		t.Fatalf("zero-timestamp gutter = %q, want blank", got)
	}
}

func TestClockTimeStaysForSessionsOpenedLater(t *testing.T) {
	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	eventTime := now.Add(-5 * time.Minute)
	session := &model.Session{
		ID: "route", Agent: model.AgentClaude, Project: "starship", Title: "Chart route",
		StartedAt: now.Add(-time.Hour), UpdatedAt: eventTime,
		Events: []model.Event{{Timestamp: eventTime, Kind: model.EventUser, Text: "Survey the crater"}},
	}
	m := newModelWithClock([]*model.Session{session}, nil, func() time.Time { return now })
	m = send(m, "enter")
	if view := ansi.Strip(m.View()); !strings.Contains(view, "  5m ") || strings.Contains(view, "11:55:00") {
		t.Fatalf("relative detail did not start in age mode:\n%s", view)
	}

	m = send(m, use("clock time"))
	if view := ansi.Strip(m.View()); !strings.Contains(view, "11:55:00") || strings.Contains(view, "  5m ") {
		t.Fatalf("clock time shows no clock:\n%s", view)
	}
	m = send(m, "esc")
	if view := ansi.Strip(m.View()); !strings.Contains(view, "  5m ") {
		t.Fatalf("the list must keep the age:\n%s", view)
	}
	if view := ansi.Strip(send(m, "enter").View()); !strings.Contains(view, "11:55:00") {
		t.Fatalf("clock time was forgotten:\n%s", view)
	}
}

func TestSelectedTimelineGutterKeepsMutedForeground(t *testing.T) {
	trueColor(t)
	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	styleSet := newStyles(themes["default"])
	for _, harness := range []bool{false, true} {
		detail := newDetailState(&model.Session{ID: "route", Events: []model.Event{{Timestamp: now.Add(-5 * time.Minute), Kind: model.EventUser, Harness: harness, Text: "Survey"}}}, 40, 12, styleSet)
		detail.now = now
		line := detail.line(0)
		gutter, body := ansi.Cut(line.plain, 0, line.muted), ansi.Cut(line.plain, line.muted, ansi.StringWidth(line.plain))
		want := styleSet.selected.Foreground(styleSet.muted.GetForeground()).Render(gutter) + styleSet.selected.Render(body)
		if shown := detail.frame().render(nil); !strings.Contains(shown, want) {
			t.Fatalf("the focused row must have one background and a muted time: %q", shown)
		}
	}
}

func TestToolExpansionRevealsDiffLinesWithSemanticRoles(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{
		{Kind: model.EventUser, Text: "Update the route"},
		{Kind: model.EventToolCall, ToolName: "Edit", ToolInput: "/workspace/route.go", Detail: &model.ToolDetail{Diff: "-old route\n unchanged\n+new route"}},
		{Kind: model.EventAssistantText, Text: "Route updated"},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))
	for index, item := range detail.lines {
		if item.event.Kind == model.EventToolCall {
			detail.place(detail.firstRenderedRow(index))

			break
		}
	}
	detail.press("left")
	if line := detail.focused(); !line.expandable || !strings.Contains(line.text, "▸ "+glyphTool+" Edit") {
		t.Fatalf("collapsed tool line = %#v, want expandable marker", line)
	}

	detail.press("right")
	if line := detail.focused(); !strings.Contains(line.text, "▾ "+glyphTool+" Edit") {
		t.Fatalf("expanded tool line = %#v, want expanded marker", line)
	}
	wantRoles := map[string]detailRole{
		"-old route": detailDiffRemove,
		" unchanged": detailDiffContext,
		"+new route": detailDiffAdd,
	}
	for _, line := range detail.lines {
		for text, want := range wantRoles {
			if !strings.HasSuffix(line.text, text) {
				continue
			}
			if line.role != want {
				t.Errorf("line %q role = %v, want %v", line.text, line.role, want)
			}
			delete(wantRoles, text)
		}
	}
	if len(wantRoles) != 0 {
		t.Fatalf("expanded diff missing lines: %#v", wantRoles)
	}
}

func TestExpandAllMarksEveryExpandableTimelineRow(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Events: []model.Event{
		{Kind: model.EventUser, Text: "Check the route"},
		{Kind: model.EventThinking, Text: "Inspect the ridge"},
		{Kind: model.EventToolCall, ToolName: "exec_command", ToolInput: "check-route", Detail: &model.ToolDetail{Input: "check-route", Output: "route clear"}},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	var expandableKeys []string
	for _, item := range detail.lines {
		if item.expandable {
			expandableKeys = append(expandableKeys, item.key)
			detail.expanded[item.key] = false
		}
	}
	detail.rebuild()

	detail.press(use("expand all"))

	for _, key := range expandableKeys {
		if !detail.isExpanded(key) {
			t.Errorf("expandable key %q stayed collapsed after expand-all", key)
		}
	}
	lines := make([]string, len(detail.lines))
	for index, line := range detail.lines {
		lines[index] = line.text
	}
	visible := strings.Join(lines, "\n")
	if !strings.Contains(visible, glyphExpanded+" "+glyphTool+" Bash") || !strings.Contains(visible, "route clear") {
		t.Errorf("expand-all did not reveal nested tool body:\n%s", visible)
	}
}

func TestCollapseAllClearsEveryExpandableTimelineRow(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Events: []model.Event{
		{Kind: model.EventUser, Text: "Check the route"},
		{Kind: model.EventThinking, Text: "Inspect the ridge"},
		{Kind: model.EventToolCall, ToolName: "exec_command", ToolInput: "check-route", Detail: &model.ToolDetail{Input: "check-route", Output: "route clear"}},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))
	var expandableKeys []string
	for _, item := range detail.lines {
		if item.expandable {
			expandableKeys = append(expandableKeys, item.key)
		}
	}
	detail.expanded[expandableKeys[0]] = false
	detail.rebuild()

	detail.press(use("expand all"))

	for _, key := range expandableKeys {
		if detail.isExpanded(key) {
			t.Errorf("expandable key %q stayed expanded after collapse-all", key)
		}
	}
	lines := make([]string, len(detail.lines))
	for index, line := range detail.lines {
		lines[index] = line.text
	}
	visible := strings.Join(lines, "\n")
	if !strings.Contains(visible, glyphCollapsed+" "+glyphTool) || strings.Contains(visible, "route clear") {
		t.Errorf("collapse-all left nested tool body visible:\n%s", visible)
	}
}

func TestRowArrivingAfterCollapseAllStaysCollapsed(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Path: "/workspace/lunar.jsonl", Events: []model.Event{
		{Kind: model.EventUser, Text: "Check the route"},
	}}
	m := NewModel([]*model.Session{session}, nil)
	m = send(m, "enter", use("expand all"), use("expand all"))

	grown := cloneSession(session)
	grown.Events = append(grown.Events, model.Event{
		Kind: model.EventToolCall, ToolName: "exec_command", ToolInput: "check-ridge",
		Detail: &model.ToolDetail{Input: "check-ridge", Output: "ridge clear"},
	})
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{grown}})

	detail := detailStateFromScreen(t, m.detail)
	lines := make([]string, len(detail.lines))
	for index, line := range detail.lines {
		lines[index] = line.text
	}
	visible := strings.Join(lines, "\n")
	if !strings.Contains(visible, glyphCollapsed+" "+glyphTool) || strings.Contains(visible, "ridge clear") {
		t.Errorf("row appended after collapse-all arrived expanded:\n%s", visible)
	}
}

func TestCollapseAllKeepsFocusWhereItWas(t *testing.T) {
	session := &model.Session{ID: "lunar", Path: "/workspace/event/session.jsonl", Agent: model.AgentCodex, Events: []model.Event{
		{Kind: model.EventUser, Text: "Check the first route"},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/first.go", Detail: &model.ToolDetail{Output: "first route clear"}},
		{Kind: model.EventUser, Text: "Check the second route"},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/second.go", Detail: &model.ToolDetail{Output: "second route clear"}},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))
	wantKey := ""
	for index, item := range detail.lines {
		if strings.HasSuffix(item.key, "/event/1") {
			detail.place(detail.firstRenderedRow(index))

			wantKey = item.key
			break
		}
	}
	if wantKey == "" {
		t.Fatalf("first tool row not found: %#v", detail.lines)
	}

	detail.press(use("expand all"))

	if got := detail.focused().key; got != wantKey {
		t.Errorf("collapse-all focus = %q, want %q", got, wantKey)
	}
}

func TestToolExpansionShowsReadableOutputUnderSecondaryLabel(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Events: []model.Event{
		{Kind: model.EventUser, Text: "Check the route"},
		{Kind: model.EventToolCall, ToolName: "exec_command", ToolInput: "check-route", Detail: &model.ToolDetail{Input: "check-route", Output: "route clear\ncommand complete"}},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))

	want := map[string]detailRole{"output:": detailSecondary, "route clear": detailRow, "command complete": detailRow}
	found := make(map[string]bool, len(want))
	for _, line := range detail.lines {
		text := strings.TrimSpace(line.text)
		role, ok := want[text]
		if !ok {
			continue
		}
		if line.role != role {
			t.Errorf("output line %q role = %v, want %v", line.text, line.role, role)
		}
		found[text] = true
	}
	for text := range want {
		if !found[text] {
			t.Errorf("expanded tool missing %q", text)
		}
	}
}

func TestExpandedToolHeaderStaysOnOneRowWhileBodyWraps(t *testing.T) {
	input := strings.Repeat("inspect the fictional ridge ", 8)
	output := strings.Repeat("fictional telemetry remains clear ", 8)
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Events: []model.Event{
		{Kind: model.EventUser, Text: "Check the route"},
		{Kind: model.EventToolCall, ToolName: "update_plan", ToolInput: input, Detail: &model.ToolDetail{Input: input, Output: output}},
	}}
	detail := newDetailState(session, 32, 14, newStyles())
	detail.press(use("expand all"))

	headerIndex := -1
	for index, line := range detail.lines {
		if line.role == detailTool {
			headerIndex = index
			break
		}
	}
	if headerIndex < 0 {
		t.Fatal("expanded tool header not found")
	}
	if strings.Contains(detail.lines[headerIndex].text, "inspect the fictional ridge") {
		t.Fatalf("expanded tool header duplicated input before truncation: %q", detail.lines[headerIndex].text)
	}
	headerStart := detail.firstRenderedRow(headerIndex)
	headerEnd := len(detail.rendered)
	if headerIndex+1 < len(detail.lines) {
		headerEnd = detail.firstRenderedRow(headerIndex + 1)
	}
	if rows := detail.rendered[headerStart:headerEnd]; len(rows) != 1 || !rows[0].first || !strings.Contains(rows[0].text, "update_plan") || strings.Contains(rows[0].text, input) || ansi.StringWidth(rows[0].text) != contentWidth(detail.width)-detail.gutterWidth() {
		t.Fatalf("tool header rows = %#v, want one first viewport-width row without duplicated input", rows)
	}

	for _, body := range []string{input, output} {
		foundWrappedBody := false
		for index, line := range detail.lines {
			if !strings.Contains(line.text, body) {
				continue
			}
			start := detail.firstRenderedRow(index)
			end := len(detail.rendered)
			if index+1 < len(detail.lines) {
				end = detail.firstRenderedRow(index + 1)
			}
			foundWrappedBody = end-start > 1
			break
		}
		if !foundWrappedBody {
			t.Fatalf("expanded body %q did not retain full text and wrap normally", body)
		}
	}
}

func TestToolHeaderPreviewReflectsVisibleInputBody(t *testing.T) {
	execEvent := model.Event{
		Kind: model.EventToolCall, ToolName: "exec_command", ToolInput: "check-route", ResultSummary: "exit 0", Duration: 1200 * time.Millisecond,
		Detail: &model.ToolDetail{Input: "check-route", Output: "route clear"},
	}
	detail := &detailState{expanded: make(map[string]bool), defaultExpanded: true}

	expanded := detail.toolEventLines(execEvent, "exec")[0].text
	if strings.Contains(expanded, "(check-route)") || strings.Contains(expanded, "→ exit 0") || !strings.Contains(expanded, glyphTool+" Bash · 1.2s") {
		t.Errorf("expanded exec header = %q, want input preview and result summary omitted when body shown", expanded)
	}

	detail.expanded["exec"] = false
	collapsed := detail.toolEventLines(execEvent, "exec")[0].text
	if !strings.Contains(collapsed, glyphTool+" Bash(check-route) → exit 0 · 1.2s") {
		t.Errorf("collapsed exec header = %q, want input preview", collapsed)
	}

	editEvent := model.Event{
		Kind: model.EventToolCall, ToolName: "Edit", ToolInput: "/workspace/route.go (+1 -1)",
		Detail: &model.ToolDetail{Input: "{\n  \"path\": \"/workspace/route.go\"\n}", Diff: "-old route\n+new route"},
	}
	expandedEdit := detail.toolEventLines(editEvent, "edit")[0].text
	if !strings.Contains(expandedEdit, glyphTool+" Edit(/workspace/route.go (+1 -1))") {
		t.Errorf("expanded Edit header = %q, want non-echo preview preserved", expandedEdit)
	}
}

func TestToolWithoutRenderedBodyIsNotExpandable(t *testing.T) {
	for _, test := range []struct {
		name   string
		event  model.Event
		header string
	}{
		{
			name: "file tool with multiline input",
			event: model.Event{
				Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/route.go",
				Detail: &model.ToolDetail{Input: "{\n  \"path\": \"/workspace/route.go\"\n}"},
			},
			header: glyphTool + " Read(/workspace/route.go)",
		},
		{
			name: "shell tool with single-line input",
			event: model.Event{
				Kind: model.EventToolCall, ToolName: "Bash", ToolInput: "mkdir -p route",
				Detail: &model.ToolDetail{Input: "mkdir -p route"},
			},
			header: glyphTool + " Bash(mkdir -p route)",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			detail := &detailState{expanded: make(map[string]bool), defaultExpanded: true}

			lines := detail.toolEventLines(test.event, "tool")

			if len(lines) != 1 || lines[0].expandable || !strings.Contains(lines[0].text, test.header) {
				t.Errorf("tool without rendered body = %q, want one non-expandable header with %q", timelineLineTexts(lines), test.header)
			}
		})
	}
}

func TestOnlyShellToolsDisplayAsBash(t *testing.T) {
	for _, test := range []struct {
		event model.Event
		want  string
	}{
		{event: model.Event{ToolName: "exec_command", ToolInput: "go test"}, want: glyphTool + " Bash(go test)"},
		{event: model.Event{ToolName: "update_plan"}, want: glyphTool + " update_plan"},
		{event: model.Event{ToolName: "exec", ToolInput: "unresolved wrapper"}, want: glyphTool + " exec(unresolved wrapper)"},
	} {
		if got := toolLine(test.event, false); got != test.want {
			t.Errorf("toolLine(%#v) = %q, want %q", test.event, got, test.want)
		}
	}
}

func TestToolExpansionShowsReadableInputUnderSecondaryLabel(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{
		{Kind: model.EventUser, Text: "Find the route"},
		{Kind: model.EventToolCall, ToolName: "Grep", ToolInput: "ridge", Detail: &model.ToolDetail{Input: "{\n  \"query\": \"ridge\"\n}"}},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))

	want := map[string]detailRole{"input:": detailSecondary, "{": detailRow, `"query": "ridge"`: detailRow, "}": detailRow}
	found := make(map[string]bool, len(want))
	for _, line := range detail.lines {
		text := strings.TrimSpace(line.text)
		role, ok := want[text]
		if !ok {
			continue
		}
		if line.role != role {
			t.Errorf("input line %q role = %v, want %v", line.text, line.role, role)
		}
		found[text] = true
	}
	for text := range want {
		if !found[text] {
			t.Errorf("expanded tool missing %q", text)
		}
	}
}

func TestToolExpansionShowsInputBeforeOutput(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentCodex, Events: []model.Event{
		{Kind: model.EventUser, Text: "Check the route"},
		{Kind: model.EventToolCall, ToolName: "exec", ToolInput: "make build", Detail: &model.ToolDetail{
			Input: "make build\nmake test", Output: "build ready",
		}},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))

	inputIndex, outputIndex := -1, -1
	for index, line := range detail.lines {
		switch strings.TrimSpace(line.text) {
		case "input:":
			inputIndex = index
		case "output:":
			outputIndex = index
		}
	}
	if inputIndex < 0 || outputIndex < 0 || inputIndex >= outputIndex {
		t.Fatalf("section indexes input=%d output=%d, want input before output", inputIndex, outputIndex)
	}
}

func TestToolExpansionOmitsSingleLineFileInput(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{
		{Kind: model.EventUser, Text: "Read the route"},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/route.go", Detail: &model.ToolDetail{Input: "/workspace/route.go", Output: "route ready"}},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))

	var rows []string
	for _, line := range detail.lines {
		rows = append(rows, strings.TrimSpace(line.text))
	}
	if !slices.Contains(rows, "output:") || !slices.Contains(rows, "route ready") {
		t.Fatalf("expanded Read missing output section: %#v", rows)
	}
	if slices.Contains(rows, "input:") {
		t.Fatalf("expanded Read repeated its file target under input: %#v", rows)
	}
}

func TestEnterDoesNotExpandToolInPlace(t *testing.T) {
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{
		{Kind: model.EventUser, Text: "Update the route"},
		{Kind: model.EventToolCall, ToolName: "Edit", ToolInput: "/workspace/route.go", Detail: &model.ToolDetail{Diff: "-old\n+new"}},
	}}
	detail := newDetailState(session, 80, 14, newStyles())
	detail.press(use("expand all"))
	detail.press(row(1), "left")
	toolKey := detail.focused().key

	detail.press("enter")
	if detail.expanded[toolKey] {
		t.Fatal("enter expanded a tool in place")
	}
	if line := detail.focused(); !strings.Contains(line.text, glyphCollapsed+" "+glyphTool) {
		t.Fatalf("tool line after enter = %q, want collapsed marker", line.text)
	}
}

func TestLongTextWrapsAndTheFocusCoversOneRow(t *testing.T) {
	trueColor(t)
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Events: []model.Event{{
		Kind: model.EventAssistantText, Text: strings.Repeat("charted route ", 12),
	}}}
	detail := newDetailState(session, 28, 40, newStyles(Theme{Name: "mono"}))
	detail.press(use("expand all"), row(0))
	rows := 0
	for _, row := range detail.rendered {
		if row.line.key == "" {
			rows++
		}
	}
	highlighted := strings.Count(detail.frame().render(nil), "\x1b[7m")
	if rows < 3 || highlighted != 2 {
		t.Fatalf("%d rows of text, %d highlighted cells groups, want a marker and one row", rows, highlighted)
	}
}

func TestCloneSessionRebindsSubagentEvents(t *testing.T) {
	child := &model.Session{ID: "scout"}
	parent := &model.Session{
		ID: "root", Subagents: []*model.Session{child}, Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
		ModelCostBreakdowns: map[string]model.CostBreakdown{"model-a": {Input: model.CostBuckets{{RatePerToken: 1, Tokens: 2}}}},
	}
	cloned := cloneSession(parent)

	if cloned.Subagents[0] == child || cloned.Events[0].Subagent != cloned.Subagents[0] {
		t.Fatalf("cloned graph retained original link: %#v", cloned)
	}
	breakdown := cloned.ModelCostBreakdowns["model-a"]
	breakdown.Input[0].Tokens = 9
	if parent.ModelCostBreakdowns["model-a"].Input[0].Tokens != 2 {
		t.Fatal("cloned cost buckets retained original backing slice")
	}
}

func TestSessionCostUnattributedUsage(t *testing.T) {
	session := &model.Session{Agent: model.AgentCodex, Cost: model.Cost{
		Estimated:            true,
		EstimatedRates:       []model.EstimatedRate{{Model: "gpt-5.6-sol", PricingModel: "gpt-5.6"}},
		MissingPricingModels: []string{"gpt-5.3"},
	}, Requests: []model.RequestUsage{
		{Offset: 10, Usage: model.Usage{Model: "gpt-5.6-sol", InputTokens: 9000}, USD: 9},
		{Offset: -1, Usage: model.Usage{Model: "gpt-5.6-sol", InputTokens: 100, CacheReadTokens: 40, OutputTokens: 20, InputIncludesCacheRead: true}, USD: 0.10},
		{Offset: -1, Usage: model.Usage{Model: "gpt-5.4", InputTokens: 300, OutputTokens: 50, InputIncludesCacheRead: true}, USD: 0.30},
		{Offset: -1, Usage: model.Usage{Model: "gpt-5.6-sol", InputTokens: 200, CacheReadTokens: 60, OutputTokens: 30, InputIncludesCacheRead: true}, USD: 0.20},
		{Offset: -1, Usage: model.Usage{Model: "gpt-5.3", InputTokens: 500, InputIncludesCacheRead: true}},
	}}
	// The three models cover a substituted rate, an exact rate, and missing pricing.
	want := []string{
		"unattributed: gpt-5.6-sol · ↑100/0/200 ↓50 · ~$0.30",
		"unattributed: gpt-5.4 · ↑0/0/300 ↓50 · $0.30",
		"unattributed: gpt-5.3 · ↑0/0/500 ↓0 · ~$0.00!",
	}
	lines := costSessionLines(session, model.ByActivity)
	var got []string
	var explanation bool
	for _, line := range lines {
		if strings.HasPrefix(line.text, "unattributed:") {
			got = append(got, line.text)
			if line.role != detailRow || !strings.HasPrefix(lines[0].text, "total") || line.styled != "" {
				t.Fatalf("unattributed line inside the table: %#v", lines)
			}
		}
		if strings.Contains(line.text, "did not reconcile") {
			explanation = line.role == detailSecondary && strings.Contains(line.text, "usage rows carry no cost")
		}
	}
	if !reflect.DeepEqual(got, want) || !explanation {
		t.Fatalf("unattributed = %q, want %q; explanation = %v", got, want, explanation)
	}
	session.Requests = session.Requests[:1]
	for _, line := range costSessionLines(session, model.ByActivity) {
		if strings.Contains(line.text, "unattributed") || strings.Contains(line.text, "did not reconcile") {
			t.Fatalf("clean session displays divergence: %q", line.text)
		}
	}
}
func newDetailState(session *model.Session, width, height int, styles styles) *detailState {
	state := newDetailStateBase(session, styles)
	state.resize(width, height)
	return state
}

func TestPathKeepsTheCurrentSession(t *testing.T) {
	m := inputScreen("timeline", 80, 8)
	m.detail.(*detailState).crumbs = []string{"moonbase", "Plan the lunar launch"}
	for width, want := range map[int]string{
		80: "─ moonbase › Plan the lunar launch › flight-000 ─",
		50: "─ …the lunar launch › flight-000  1/30  ? help ─",
		34: "─ … › flight-000  1/30  ? help ─",
		24: "─ flight-000  ? help ─",
		18: "─ fli…  ? help ─",
	} {
		lines := strings.Split(view(send(m, tea.WindowSizeMsg{Width: width, Height: 8})), "\n")
		if border := lines[len(lines)-1]; !strings.Contains(border, want) {
			t.Errorf("%d cells: %s, want %s", width, border, want)
		}
	}
}
