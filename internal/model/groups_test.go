package model

import (
	"math"
	"math/bits"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

// ledgerSession derives the summary fields from the ledger, as pricing does.
func ledgerSession(s Session, requests ...RequestUsage) *Session {
	s.Requests = requests
	for _, r := range requests {
		s.Usage = append(s.Usage, r.Usage)
		s.Cost.USD += r.USD
	}
	return &s
}

func billed(model, at string, usd float64) RequestUsage {
	r := RequestUsage{USD: usd, Usage: Usage{Model: model, InputTokens: 10, OutputTokens: 3, CacheReadTokens: 4, CacheCreation5mTokens: 2}}
	if at != "" {
		stamp, err := time.Parse(time.RFC3339, at)
		if err != nil {
			panic(err)
		}
		r.Unix = stamp.Unix()
	}
	return r
}

// costTreeRoots nests subagents below a workflow group, replays a request in the
// root and in a subagent, and has unpriced, estimated, logged, and undated requests.
func costTreeRoots() []*Session {
	logged := billed("mystery", "2026-12-02T08:00:00Z", 0.5)
	logged.Usage.CostUSD = &logged.USD
	inclusive := billed("orbit", "", 4)
	inclusive.Usage.InputTokens, inclusive.Usage.InputIncludesCacheRead = 100, true

	leaf := ledgerSession(Session{ID: "leaf"}, billed("atlas", "2026-12-02T09:00:00Z", 3), billed("breeze", "2026-11-30T09:00:00Z", 0.25))
	scout := ledgerSession(Session{ID: "scout", Subagents: []*Session{leaf}, DuplicatedRequests: []bool{true, false}},
		billed("atlas", "2026-12-01T09:00:00Z", 0.75), billed("atlas", "2026-12-01T09:05:00Z", 1.25))
	scout.DuplicatedUSD, scout.DuplicatedUsage = 0.75, scout.Requests[0].Usage
	workflow := &Session{ID: "workflow", Group: true, Subagents: []*Session{scout}}
	survey := ledgerSession(Session{ID: "survey", Agent: AgentClaude, Title: "Survey", Subagents: []*Session{workflow},
		Cost: Cost{MissingPricingModels: []string{"mystery"}}, DuplicatedRequests: []bool{false, true, false, false, true}},
		billed("atlas", "2026-12-01T08:00:00Z", 1), billed("breeze", "2026-12-01T08:01:00Z", 2),
		billed("mystery", "2026-12-01T08:02:00Z", 0), logged, billed("mystery", "2026-11-30T08:00:00Z", 0))
	survey.DuplicatedUSD, survey.DuplicatedUsage = 2, survey.Requests[1].Usage.Add(survey.Requests[4].Usage)

	chart := ledgerSession(Session{ID: "chart", Agent: AgentCodex, Title: "Chart",
		Cost: Cost{Estimated: true, EstimatedRates: []EstimatedRate{{Model: "orbit", PricingModel: "published"}}, MissingPricingModels: []string{"void"}}},
		inclusive, billed("orbit", "2026-12-02T10:00:00Z", 2), billed("void", "2026-12-01T10:00:00Z", 0))
	replay := ledgerSession(Session{ID: "replay", Agent: AgentClaude, Title: "Replay", DuplicatedRequests: []bool{true}}, billed("atlas", "2026-12-01T08:00:00Z", 1))
	replay.DuplicatedUSD, replay.DuplicatedUsage = 1, replay.Requests[0].Usage
	return []*Session{chart, survey, replay, {ID: "idle", Agent: AgentAgy}}
}

func TestCostTreeLevelsAddUpToOwnedTotals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		roots []*Session
		all   Dimensions
	}{
		{"top", costTreeRoots(), ByMonth | ByDay | ByAgent | BySession | ByModel},
		{"detail", costTreeRoots()[1:2], ByMonth | ByDay | ByActivity | ByModel},
	} {
		var want Usage
		var usd float64
		for _, root := range tc.roots {
			want = want.Add(root.OwnedUsage())
			usd += root.OwnedCost().USD
		}
		for by := Dimensions(0); by <= tc.all; by++ {
			if by&^tc.all != 0 {
				continue
			}
			rows := CostTree(tc.roots, by, time.UTC)
			usage := make([]Usage, bits.OnesCount8(uint8(by))+1)
			cost := make([]float64, len(usage))
			keys := map[string]bool{}
			for i, row := range rows {
				usage[row.Level] = usage[row.Level].Add(row.Usage)
				cost[row.Level] += row.Cost.USD
				keys[row.Key] = true
				if i > 0 && row.Level > rows[i-1].Level+1 || row.Level > 0 && by&row.Dimension == 0 {
					t.Errorf("%s %06b row %d = %+v below level %d", tc.name, by, i, row, rows[i-1].Level)
				}
			}
			for level := range usage {
				if math.Abs(cost[level]-usd) > 1e-9 || usage[level] != want {
					t.Errorf("%s %06b level %d = %g %+v, want %g %+v", tc.name, by, level, cost[level], usage[level], usd, want)
				}
			}
			if len(keys) != len(rows) {
				t.Errorf("%s %06b has %d keys for %d rows", tc.name, by, len(keys), len(rows))
			}
			slices.Reverse(tc.roots)
			if again := CostTree(tc.roots, by, time.UTC); !reflect.DeepEqual(outline(again), outline(rows)) {
				t.Errorf("%s %06b depends on the order of the roots:\n%v\n%v", tc.name, by, outline(rows), outline(again))
			}
		}
	}
}

// outline renders the labels, indented by level, with the markers of formatCost.
func outline(rows []CostGroup) []string {
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = strings.Repeat(" ", row.Level) + row.Label
		if row.Cost.Estimated {
			lines[i] += "~"
		}
		if len(row.Cost.MissingPricingModels) > 0 {
			lines[i] += "!"
		}
	}
	return lines
}

func TestCostTreeOrdersAndMarksRows(t *testing.T) {
	roots := costTreeRoots()
	for _, tc := range []struct {
		name  string
		roots []*Session
		by    Dimensions
		want  []string
	}{
		{"nothing", roots, 0, []string{"total~!"}},
		{"no requests", nil, ByAgent, []string{"total"}},
		{"newest month first", roots, ByMonth | ByAgent, []string{"total~!", " 2026-12~!", "  claude!", "  codex~!", " 2026-11", "  claude", " no date~", "  codex~"}},
		{"newest day first", roots, ByDay, []string{"total~!", " 2026-12-02~", " 2026-12-01~!", " 2026-11-30", " no date~"}},
		{"costliest first, then by label", roots, ByAgent | BySession, []string{"total~!", " claude!", "  Survey!", " codex~!", "  Chart~!"}},
		{"model", roots, ByModel, []string{"total~!", " orbit~", " atlas", " mystery!", " breeze", " void~!"}},
		{"own before subagents", roots[1:2], ByActivity | ByModel, []string{"total!", " own!", "  atlas", "  mystery!", " subagents", "  atlas", "  breeze"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := outline(CostTree(tc.roots, tc.by, time.UTC)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestCostTreeRowsKnowTheirSessions(t *testing.T) {
	roots := costTreeRoots()
	for _, tc := range []struct {
		by       Dimensions
		row      int
		agent    AgentKind
		session  *Session
		sessions int
	}{
		{ByAgent, 0, "", nil, len(roots)},
		{ByDay, 2, "", nil, 2},
		{ByAgent | ByModel, 2, AgentClaude, nil, 1},
		{BySession | ByModel, 1, AgentCodex, roots[0], 1},
		{BySession | ByModel, 2, AgentCodex, roots[0], 1},
	} {
		row := CostTree(roots, tc.by, time.UTC)[tc.row]
		if row.Agent != tc.agent || row.Session != tc.session || row.Sessions != tc.sessions {
			t.Errorf("%06b row %d = %+v", tc.by, tc.row, row)
		}
	}
}

func TestCostTreeKeepsEqualSessionsApart(t *testing.T) {
	a := ledgerSession(Session{ID: "a", Path: "/work/a", Agent: AgentClaude, Title: "Same"}, billed("atlas", "", 1))
	b := ledgerSession(Session{ID: "b", Path: "/work/b", Agent: AgentClaude, Title: "Same"}, billed("atlas", "", 1))
	for _, roots := range [][]*Session{{a, b}, {b, a}} {
		if rows := CostTree(roots, BySession, time.UTC); len(rows) != 3 || rows[1].Session != a || rows[2].Session != b {
			t.Fatalf("rows = %+v", rows)
		}
	}
}

func TestCostTreeSplitsDaysInTheGivenZone(t *testing.T) {
	tokyo := time.FixedZone("", 9*60*60)
	// Clocks in New York skip an hour on March 14, so that day has 23 hours.
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		at   []string
		loc  *time.Location
		want []string
	}{
		{"two local days", []string{"2026-12-31T23:30:00+09:00", "2027-01-01T00:30:00+09:00"}, tokyo,
			[]string{"total", " 2027-01", "  2027-01-01", " 2026-12", "  2026-12-31"}},
		{"one day elsewhere", []string{"2026-12-31T23:30:00+09:00", "2027-01-01T00:30:00+09:00"}, time.UTC,
			[]string{"total", " 2026-12", "  2026-12-31"}},
		{"short day", []string{"2027-03-14T00:30:00-05:00", "2027-03-15T00:30:00-04:00", "2027-03-14T23:30:00-04:00", "2027-03-13T23:30:00-05:00"}, newYork,
			[]string{"total", " 2027-03", "  2027-03-15", "  2027-03-14", "  2027-03-13"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []RequestUsage
			for _, at := range tc.at {
				requests = append(requests, billed("atlas", at, 1))
			}
			if got := outline(CostTree([]*Session{ledgerSession(Session{}, requests...)}, ByMonth|ByDay, tc.loc)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestModelRatesExplainGrossCost(t *testing.T) {
	root := costTreeRoots()[1]
	root.ModelCostBreakdowns = map[string]CostBreakdown{"atlas": {Input: CostBuckets{{Tokens: 10, RatePerToken: 0.1}}}}
	root.Subagents[0].Subagents[0].ModelCostBreakdowns = map[string]CostBreakdown{"atlas": {Input: CostBuckets{{Tokens: 20, RatePerToken: 0.1}}}}

	rates := root.ModelRates()
	atlas, breeze, mystery := rates["atlas"], rates["breeze"], rates["mystery"]
	if atlas.Breakdown.Input.TotalTokens() != 30 || atlas.Logged || atlas.Replayed == nil || atlas.Replayed.USD != 0.75 || atlas.Replayed.Usage.OutputTokens != 3 {
		t.Errorf("atlas = %+v", atlas)
	}
	if breeze.Replayed == nil || breeze.Replayed.USD != 2 || !mystery.Logged || mystery.Replayed == nil || mystery.Replayed.USD != 0 {
		t.Errorf("breeze = %+v, mystery = %+v", breeze, mystery)
	}
}
