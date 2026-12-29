package tui

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
)

var goldenNow = time.Date(2026, 1, 2, 6, 4, 0, 0, time.UTC)

func goldenModel(width, height int, sessions ...*model.Session) Model {
	m := newModelWithClock(sessions, nil, func() time.Time { return goldenNow }).WithWatchingRoots(4)
	return send(m, tea.WindowSizeMsg{Width: width, Height: height})
}

func requireGolden(t *testing.T, m Model) {
	t.Helper()
	golden.RequireEqual(t, []byte(normalizeGolden(m.View().Content)))
}

func TestGoldenTop(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	subagent := ledgerSession(&model.Session{
		ID: "builder", Agent: model.AgentClaude, Models: []string{"claude-opus-4-8"},
	}, nil, model.Usage{CostUSD: new(1.02)})
	sessions := []*model.Session{
		ledgerSession(&model.Session{
			ID: "launch", Agent: model.AgentClaude, Path: "/workspace/starship/launch.jsonl", Project: "starship", Title: "Plan the lunar launch",
			Models: []string{"claude-opus-4-8"}, StartedAt: goldenNow.Add(-50 * time.Hour), UpdatedAt: goldenNow.Add(-10 * time.Minute),
			Subagents: []*model.Session{subagent},
		}, nil, model.Usage{CostUSD: new(4.21)}),
		ledgerSession(&model.Session{
			ID: "harbor", Agent: model.AgentCodex, Path: "/workspace/harbor/route.jsonl", Project: "harbor", Title: "Chart autonomous route",
			Models: []string{"gpt-5.6-sol"}, StartedAt: goldenNow.Add(-3 * time.Hour), UpdatedAt: goldenNow.Add(-2 * time.Hour),
		}, cost.Table{"gpt-5.6-sol": {Input: 0.76}}, model.Usage{Model: "gpt-5.6-sol", InputTokens: 1}),
		ledgerSession(&model.Session{
			ID: "navigation", Agent: model.AgentAgy, Project: "starship", Title: "Inspect the navigation relay",
			Models: []string{"gemini-4-hydrogen-tiered-high"}, StartedAt: goldenNow.Add(-40 * time.Minute), UpdatedAt: goldenNow.Add(-30 * time.Minute),
		}, cost.Table{"gemini-4-hydrogen": {Input: 0.02}}, model.Usage{Model: "gemini-4-hydrogen-tiered-high", InputTokens: 1}),
		ledgerSession(&model.Session{
			ID: "relay", Agent: model.AgentFreeHand, Project: "harbor", Title: "Test the relay",
			Models: []string{"gpt-6.1-sol"}, UpdatedAt: goldenNow.Add(-time.Hour),
		}, nil, model.Usage{CostUSD: new(0.02)}),
		ledgerSession(&model.Session{
			ID: "watch", Agent: model.AgentPi, Project: "harbor", Title: "/skill:check harbor",
			Models: []string{"beam-2"}, StartedAt: goldenNow.Add(-4 * time.Hour), UpdatedAt: goldenNow.Add(-3 * time.Hour),
		}, nil, model.Usage{CostUSD: new(0.04)}),
	}
	route, survey := goldenCostSession(t), goldenCodexSession()
	survey.ID, survey.Project, survey.Title, survey.Path = "map", "lunar", "Survey the crater", "/workspace/lunar/map.jsonl"
	for _, width := range []int{80, 120} {
		for name, m := range map[string]Model{
			"sessions":  goldenModel(width, 12, sessions...),
			"overview":  send(goldenModel(width, 12, sessions...), use("Overview")),
			"filter":    send(goldenModel(width, 12, sessions...), use(filterField), "relay"),
			"cost":      send(goldenModel(width, 12, route, survey), use("Cost")),
			"cost-tree": send(goldenModel(width, 14, route, survey), use("Cost"), use("agent"), use("month"), use("model")),
			"cost-fold": send(goldenModel(width, 14, route, survey), use("Cost"), use("agent"), use("month"), use("model"), row(1), "left"),
			"cost-deep": send(goldenModel(width, 20, route, survey), use("Cost"), use("day"), use("session"), use("model")),
		} {
			t.Run(name+strconv.Itoa(width), func(t *testing.T) { requireGolden(t, m) })
		}
	}
	t.Run("loading", func(t *testing.T) {
		requireGolden(t, goldenModel(80, 8).WithDiscoveryProgress(func() (int, int, bool) { return 37, 128, true }))
	})
	t.Run("help", func(t *testing.T) { requireGolden(t, send(goldenModel(80, 24), "?")) })
}

func TestGoldenDetail(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	child := &model.Session{
		ID: "scout", Agent: model.AgentClaude, Title: "Scout terrain", Models: []string{"claude-opus-4-8"},
		Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 42_000, OutputTokens: 3_000}}}, Cost: model.Cost{USD: 0.32},
		Events: []model.Event{
			{Kind: model.EventUser, Text: "Inspect the ridge"},
			{Kind: model.EventAssistantText, Text: "The ridge is clear"},
		},
	}
	unattributedUsage := model.Usage{InputTokens: 120_000, OutputTokens: 8_000, InputIncludesCacheRead: true}
	parent := &model.Session{
		ID: "route", Agent: model.AgentCodex, Path: "/workspace/starship/route.jsonl", CWD: "/workspace/starship", Project: "starship", Title: "Plan route",
		Models: []string{"gpt-5.6-sol"}, GitBranch: "orbit/alpha", StartedAt: goldenNow.Add(-20 * time.Minute), UpdatedAt: goldenNow,
		Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 120_000, OutputTokens: 8_000}}}, Cost: model.Cost{USD: 0.84}, Subagents: []*model.Session{child},
		Events: []model.Event{
			{Timestamp: goldenNow.Add(-14 * time.Minute), Kind: model.EventUser, Text: "Delegate the survey"},
			{Timestamp: goldenNow.Add(-13 * time.Minute), Kind: model.EventThinking, Text: "Select a safe path"},
			{Timestamp: goldenNow.Add(-12 * time.Minute), Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/starship/map.go", ResultSummary: "map ready", Duration: 400 * time.Millisecond, Detail: &model.ToolDetail{Input: "/workspace/starship/map.go", Output: "map ready"}},
			{Timestamp: goldenNow.Add(-11 * time.Minute), Kind: model.EventUsage, Model: "gpt-5.6-sol", Text: "unattributed usage", Usage: &unattributedUsage, Cost: model.CostBreakdown{RatedUSD: 0.84, Input: model.CostBuckets{{RatePerToken: 0.000007, Tokens: 120_000}}}, Priced: true},
			{Timestamp: goldenNow.Add(-11 * time.Minute), Kind: model.EventAssistantText, Text: "Survey delegated"},
			{Timestamp: goldenNow.Add(-10 * time.Minute), Kind: model.EventSubagent, ToolName: "Agent", Subagent: child},
		},
	}
	costs, unattributed := goldenCostSession(t), goldenCodexSession()
	for _, width := range []int{80, 120} {
		for name, m := range map[string]Model{
			"timeline":     send(goldenModel(width, 18, parent), "enter", use("expand all"), row(0)),
			"overview":     send(goldenModel(width, 18, costs), "enter", use("Overview")),
			"subagents":    send(goldenModel(width, 10, costs), "enter", use("Subagents (2)")),
			"cost":         send(goldenModel(width, 14, costs), "enter", use("Cost")),
			"cost-tree":    send(goldenModel(width, 14, costs), "enter", use("Cost"), use("day")),
			"unattributed": send(goldenModel(width, 14, unattributed), "enter", use("Cost")),
		} {
			t.Run(name+strconv.Itoa(width), func(t *testing.T) { requireGolden(t, m) })
		}
	}
}

func TestGoldenItem(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	raw := []byte(`{"type":"assistant","message":{"model":"claude-opus-4-8","content":[{"type":"tool_use","id":"call-route","name":"Edit"}]}}`)
	toolUsage := model.Usage{Model: "claude-opus-4-8", InputTokens: 32_000, OutputTokens: 4_000, CacheReadTokens: 32_000}
	path := filepath.Join(t.TempDir(), "route.jsonl")
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &model.Session{
		ID: "route", Agent: model.AgentClaude, Path: path, CWD: "/workspace/starship", Project: "starship", Title: "Plot route",
		Models: []string{"claude-opus-4-8"}, GitBranch: "orbit/alpha", StartedAt: goldenNow.Add(-12 * time.Minute), UpdatedAt: goldenNow,
		Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 64_000, OutputTokens: 4_000}}}, Cost: model.Cost{USD: 0.48},
		Events: []model.Event{
			{Kind: model.EventUser, Text: "Adjust the lunar route"},
			{Timestamp: goldenNow.Add(-5 * time.Minute), Kind: model.EventToolCall, Model: "claude-opus-4-8", ToolName: "Edit", ToolInput: "/workspace/starship/route.go", CallID: "call-route", AgentID: "agent-builder", ResultSummary: "route updated", Duration: 750 * time.Millisecond,
				Usage: &toolUsage, Priced: true, Cost: model.CostBreakdown{RatedUSD: 0.276,
					Input: model.CostBuckets{{RatePerToken: 0.000005, Tokens: 32_000}}, CacheRead: model.CostBuckets{{RatePerToken: 0.0000005, Tokens: 32_000}},
					Output: model.CostBuckets{{RatePerToken: 0.000025, Tokens: 4_000}},
				},
				RecordRef: model.RecordRef{Path: path, Length: int64(len(raw)), Digest: sha256.Sum256(raw)}, Detail: &model.ToolDetail{
					Input:  "/workspace/starship/route.go",
					Diff:   "-burn = 3\n burn = estimate\n+burn = 4",
					Output: "route updated\nchecks ready",
				}},
			{Kind: model.EventAssistantText, Text: "The lunar route is ready"},
		},
	}
	m, load := step(send(goldenModel(80, 48, session), "enter", "up"), "enter")
	requireGolden(t, send(m, load()))
}

func goldenCostSession(t *testing.T) *model.Session {
	t.Helper()
	pricing, err := cost.EmbeddedTable(nil)
	if err != nil {
		t.Fatal(err)
	}
	mapper := ledgerSession(&model.Session{
		ID: "mapper", Agent: model.AgentCodex, Title: "Map the cavern", Models: []string{"gpt-5.6-sol"},
		StartedAt: goldenNow.Add(-12 * time.Minute), UpdatedAt: goldenNow.Add(-9 * time.Minute),
	}, cost.Table{"gpt-5.6-sol": {Input: 0.00001, Output: 0.00002}}, model.Usage{Model: "gpt-5.6-sol", InputTokens: 8_000, OutputTokens: 2_000})
	scout := ledgerSession(&model.Session{
		ID: "scout", Agent: model.AgentClaude, Title: "Scout the ridge", Models: []string{"claude-opus-4-8"},
		StartedAt: goldenNow.Add(-15 * time.Minute), UpdatedAt: goldenNow,
		Subagents: []*model.Session{mapper},
	}, cost.Table{"claude-opus-4-8": {Input: 0.000005, Output: 0.000024}}, model.Usage{Model: "claude-opus-4-8", InputTokens: 40_000, OutputTokens: 5_000})
	mapper.Requests[0].Unix, scout.Requests[0].Unix = goldenNow.Unix(), goldenNow.Unix()
	route := ledgerSession(&model.Session{
		ID: "route", Messages: 5, ToolCalls: 7, Agent: model.AgentClaude, Path: "/workspace/starship/route.jsonl", CWD: "/workspace/starship", Project: "starship", Title: "Plan route",
		Models: []string{"claude-opus-4-8"}, GitBranch: "orbit/alpha", StartedAt: goldenNow.Add(-20 * time.Minute), UpdatedAt: goldenNow,
		Subagents: []*model.Session{scout},
	}, pricing, model.Usage{
		Model: "claude-opus-4-8", InputTokens: 120_000, OutputTokens: 8_000,
		CacheCreation5mTokens: 4_000, CacheReadTokens: 30_000,
	})
	route.Requests[0].Unix = goldenNow.AddDate(0, 0, -3).Unix()
	return route
}

func normalizeGolden(view string) string {
	lines := strings.Split(ansi.Strip(view), "\n")
	for index := range lines {
		lines[index] = strings.TrimRight(lines[index], " ")
	}
	return strings.Join(lines, "\n") + "\n"
}

func goldenCodexSession() *model.Session {
	session := ledgerSession(&model.Session{
		ID: "route", Agent: model.AgentCodex, Path: "/workspace/starship/route.jsonl", CWD: "/workspace/starship", Project: "starship", Title: "Plan route",
		Models: []string{"gpt-5.6"}, StartedAt: goldenNow.Add(-20 * time.Minute), UpdatedAt: goldenNow,
	}, cost.Table{"gpt-5": {Input: 0.00001, Output: 0.00003, CacheRead: new(0.0000025)}},
		model.Usage{Model: "gpt-5.6", InputTokens: 120_000, CacheReadTokens: 80_000, OutputTokens: 8_000, InputIncludesCacheRead: true})
	session.Requests[0].Offset = -1
	return session
}
