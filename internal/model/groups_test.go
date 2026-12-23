package model

import (
	"math"
	"reflect"
	"testing"
)

func TestCostDimensionsReconcileToOwnedTotals(t *testing.T) {
	leaf := &Session{Messages: 2,
		Usage:               []Usage{{Model: "shared", InputTokens: 30, CacheCreation1hTokens: 12}},
		Cost:                Cost{USD: 3},
		ModelCosts:          map[string]float64{"shared": 3},
		ModelCostBreakdowns: map[string]CostBreakdown{"shared": {Input: CostBuckets{{Tokens: 30, RatePerToken: 0.1}}}}}
	workflow := &Session{Group: true,
		ModelCosts: map[string]float64{"shared": 3},
		Subagents:  []*Session{leaf}}
	replay := Usage{InputTokens: 10, CacheReadTokens: 2, OutputTokens: 1}
	root := &Session{Agent: AgentClaude, Title: "Survey", Messages: 1, ToolCalls: 3,
		Usage:           []Usage{{Model: "shared", InputTokens: 20, CacheReadTokens: 5, OutputTokens: 4, CacheCreation5mTokens: 7}, {Model: "unknown", InputTokens: 4}},
		Cost:            Cost{USD: 2, MissingPricingModels: []string{"unknown"}},
		ModelCosts:      map[string]float64{"shared": 2, "unknown": 0},
		DuplicatedUsage: replay, DuplicatedCount: 1, DuplicatedUSD: 1,
		Requests:           []RequestUsage{{Usage: Usage{Model: "shared", InputTokens: 10, CacheReadTokens: 2, OutputTokens: 1}, USD: 1}},
		DuplicatedRequests: []bool{true},
		Subagents:          []*Session{workflow}}
	other := &Session{Agent: AgentCodex, Title: "Map",
		Usage:      []Usage{{Model: "shared", InputTokens: 100, CacheReadTokens: 80, InputIncludesCacheRead: true}},
		Cost:       Cost{USD: 4, Estimated: true, EstimatedRates: []EstimatedRate{{Model: "shared", PricingModel: "published"}}},
		ModelCosts: map[string]float64{"shared": 4}}
	sessions := []*Session{other, root, {Agent: AgentClaude, Title: "Idle"}}
	list := ListCosts(sessions)
	wantTotal := Cost{USD: 8, Estimated: true, EstimatedRates: other.Cost.EstimatedRates, MissingPricingModels: root.Cost.MissingPricingModels}
	if !reflect.DeepEqual(list.Total, wantTotal) {
		t.Fatalf("list cost = %+v, want %+v", list.Total, wantTotal)
	}
	if got := list.ByAgent[1].Cost; !reflect.DeepEqual(got, other.Cost) {
		t.Fatalf("agent cost = %+v, want %+v", got, other.Cost)
	}
	detail := root.TreeCosts()
	for _, tc := range []struct {
		name   string
		groups []CostGroup
		roots  []*Session
		count  int
	}{
		{"agent", list.ByAgent, sessions, 2}, {"session", list.BySession, sessions, 3}, {"model", list.ByModel, sessions, 2},
		{"tree model", detail.ByModel, sessions[1:2], 2}, {"activity", detail.Activity, sessions[1:2], 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want, got Usage
			var usd, sum float64
			for _, s := range tc.roots {
				want = want.Add(s.OwnedUsage().WithUncachedInput())
				usd += s.OwnedCost().USD
			}
			if len(tc.groups) != tc.count {
				t.Fatalf("groups: %+v", tc.groups)
			}
			for _, g := range tc.groups {
				sum += g.Cost.USD
				got = got.Add(g.Usage)
			}
			if math.Abs(sum-usd) > 1e-9 || got != want {
				t.Fatalf("got %g %+v, want %g %+v", sum, got, usd, want)
			}
		})
	}
	if list.ByAgent[0].Label != "claude" || list.ByAgent[0].Sessions != 2 || list.BySession[0].Session != root || list.BySession[0].Steps != 6 {
		t.Fatalf("session order or counts: %+v", list)
	}
	if g := list.ByModel[0]; g.Label != "shared" || g.Sessions != 2 || !g.Cost.Estimated || len(g.Cost.MissingPricingModels) != 0 || g.Usage.InputTokens != 60 || len(list.ByModel[1].Cost.MissingPricingModels) != 1 {
		t.Fatalf("models: %+v", list.ByModel)
	}
	if g := detail.ByModel[0]; g.Breakdown.Input.TotalTokens() != 30 || g.Replayed == nil || g.Replayed.Usage != replay {
		t.Fatalf("detail: %+v", g)
	}
	if detail.Activity[0].Label != "subagents" || detail.Activity[0].Steps != 2 || detail.Activity[1].Steps != 4 || len(leaf.TreeCosts().Activity) != 1 {
		t.Fatalf("activity: %+v", detail.Activity)
	}
}
