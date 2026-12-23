package model

import (
	"cmp"
	"slices"
)

type Replay struct {
	USD   float64
	Usage Usage
}

type CostGroup struct {
	Label           string
	Cost            Cost
	Usage           Usage
	Sessions, Steps int
	Session         *Session
	Breakdown       CostBreakdown
	Logged          bool
	Replayed        *Replay
}

type ListCostGroups struct {
	ByAgent, BySession, ByModel []CostGroup
	Total                       Cost
}
type TreeCostGroups struct{ ByModel, Activity []CostGroup }

func ListCosts(sessions []*Session) ListCostGroups {
	var total Cost
	agents := map[AgentKind]*CostGroup{}
	rows := make([]CostGroup, 0, len(sessions))
	for _, s := range sessions {
		cost, usage := s.OwnedCost(), s.OwnedUsage()
		label := TerminalLine(string(s.Agent), 32) + " " + TerminalLine(s.Project, 96) + " " + TerminalLine(s.Title, 160)
		rows = append(rows, CostGroup{Label: label, Session: s, Cost: cost, Usage: usage, Steps: s.TotalSteps()})
		g := agents[s.Agent]
		if g == nil {
			g = &CostGroup{Label: string(s.Agent)}
			agents[s.Agent] = g
		}
		g.Sessions++
		g.Usage = g.Usage.Add(usage)
		g.Cost.Add(cost)
		total.Add(cost)
	}
	return ListCostGroups{ByAgent: sortedGroups(agents), BySession: sortedCosts(rows), ByModel: modelGroups(sessions, false), Total: total}
}

func (s *Session) TreeCosts() TreeCostGroups {
	rows := []CostGroup{{Label: "own", Cost: s.OwnedSelfCost(), Usage: s.OwnedSelfUsage(), Steps: s.Steps()}}
	if len(s.Subagents) > 0 {
		rows = append(rows, CostGroup{Label: "subagents", Cost: s.OwnedDescendantCost(), Usage: s.OwnedDescendantUsage(), Steps: s.TotalSteps() - s.Steps()})
	}
	return TreeCostGroups{modelGroups([]*Session{s}, true), sortedCosts(rows)}
}

func sortedGroups[K comparable](groups map[K]*CostGroup) []CostGroup {
	rows := make([]CostGroup, 0, len(groups))
	for _, g := range groups {
		rows = append(rows, *g)
	}
	return sortedCosts(rows)
}

func sortedCosts(rows []CostGroup) []CostGroup {
	slices.SortStableFunc(rows, func(a, b CostGroup) int {
		return cmp.Or(cmp.Compare(b.Cost.USD, a.Cost.USD), cmp.Compare(a.Label, b.Label))
	})
	return rows
}

func modelGroups(roots []*Session, rates bool) []CostGroup {
	groups := map[string]*CostGroup{}
	seen := map[string]int{}
	for index, root := range roots {
		group := func(name string) *CostGroup {
			g := groups[name]
			if g == nil {
				g = &CostGroup{Label: name}
				groups[name] = g
			}
			if seen[name] != index+1 {
				g.Sessions++
				seen[name] = index + 1
			}
			return g
		}
		var visit func(*Session)
		visit = func(s *Session) {
			for _, child := range s.Subagents {
				visit(child)
			}
			if s.Group {
				return
			}
			for _, u := range s.Usage {
				g := group(u.Model)
				g.Usage = g.Usage.Add(u.WithUncachedInput())
				g.Logged = g.Logged || u.CostUSD != nil
			}
			for name, usd := range s.ModelCosts {
				group(name).Cost.USD += usd
			}
			if rates {
				for name, b := range s.ModelCostBreakdowns {
					g := group(name)
					g.Breakdown = g.Breakdown.Add(b)
				}
			}
			for _, rate := range s.Cost.EstimatedRates {
				group(rate.Model).Cost.Add(Cost{Estimated: true, EstimatedRates: []EstimatedRate{rate}})
			}
			for _, name := range s.Cost.MissingPricingModels {
				group(name).Cost.Add(Cost{Estimated: s.Agent == AgentCodex && s.Cost.Estimated, MissingPricingModels: []string{name}})
			}
			for index, duplicated := range s.DuplicatedRequests {
				if !duplicated {
					continue
				}
				r := s.Requests[index]
				g := group(r.Usage.Model)
				if g.Replayed == nil {
					g.Replayed = &Replay{}
				}
				g.Replayed.USD += r.USD
				g.Replayed.Usage = g.Replayed.Usage.Add(r.Usage.WithUncachedInput())
			}
		}
		visit(root)
	}
	for _, g := range groups {
		if r := g.Replayed; r != nil {
			g.Cost.USD -= r.USD
			g.Usage = g.Usage.minus(r.Usage)
		}
	}
	return sortedGroups(groups)
}
