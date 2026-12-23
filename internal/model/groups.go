package model

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"
)

// Dimensions is a set of ways to split a cost. The constants stand in nesting
// order, outermost first.
type Dimensions uint8

const (
	ByMonth Dimensions = 1 << iota
	ByDay
	ByAgent
	ByActivity // The session's own requests, or those of its subagents.
	BySession
	ByModel
)

// CostGroup is one row of the outline that CostTree returns.
type CostGroup struct {
	Level     int
	Dimension Dimensions // The one dimension whose value Label is, or 0 for the total.
	Key       string     // Names the same row in every outline of the same dimensions.
	Label     string
	Agent     AgentKind // Empty unless an agent or a session is on the path to the row.
	Session   *Session  // The top-level session on the path to the row.
	Sessions  int       // Counts top-level sessions, in the total also those without a request.
	Cost      Cost
	Usage     Usage
}

// CostTree splits the requests that the roots own by each dimension in by. It
// returns an outline in display order: the total, then every dimension one level
// below the previous one. Every row is a sum over the request ledger, so the rows
// of each level add up to the total. A group without an owned request has no row.
func CostTree(roots []*Session, by Dimensions, loc *time.Location) []CostGroup {
	total := &costNode{CostGroup: CostGroup{Key: "total", Label: "total", Sessions: len(roots)}}
	tree := costTree{by: by, total: total, nodes: make(map[costEdge]*costNode)}
	var day localDay
	if by&(ByMonth|ByDay) == 0 {
		day = localDay{from: math.MinInt64, to: math.MaxInt64}
	}
	for _, root := range roots {
		var visit func(*Session, string)
		visit = func(s *Session, activity string) {
			// Neighboring requests mostly share a leaf, so only a change looks one up.
			var leaf *costNode
			var model string
			var unpriced bool
			for i := range s.Requests {
				if !s.ownsRequest(i) {
					continue
				}
				r := &s.Requests[i]
				if r.Unix < day.from || r.Unix >= day.to {
					day, leaf = localDayOf(r.Unix, loc), nil
				}
				if leaf == nil || r.Usage.Model != model {
					model = r.Usage.Model
					leaf = tree.leaf(root, day.date, activity, model)
					for _, rate := range s.Cost.EstimatedRates {
						if rate.Model == model {
							leaf.Cost.Add(Cost{Estimated: true, EstimatedRates: []EstimatedRate{rate}})
						}
					}
					unpriced = slices.Contains(s.Cost.MissingPricingModels, model)
				}
				leaf.Cost.USD += r.USD
				leaf.Usage = leaf.Usage.Add(r.Usage.WithUncachedInput())
				if unpriced && r.Usage.CostUSD == nil {
					leaf.Cost.Add(Cost{Estimated: s.Agent == AgentCodex, MissingPricingModels: []string{model}})
					unpriced = false
				}
			}
			for _, child := range s.Subagents {
				visit(child, "subagents")
			}
		}
		visit(root, "own")
	}
	total.rollUp()
	return total.appendRows(make([]CostGroup, 0, len(tree.nodes)+1))
}

type costNode struct {
	CostGroup
	counted  *Session // The root that Sessions counted last.
	children []*costNode
}

type costEdge struct {
	parent *costNode
	value  string
}

type costTree struct {
	by    Dimensions
	total *costNode
	nodes map[costEdge]*costNode
}

func (t *costTree) leaf(root *Session, date, activity, model string) *costNode {
	node := t.total
	for by := ByMonth; by <= ByModel; by <<= 1 {
		if t.by&by == 0 {
			continue
		}
		row := CostGroup{Level: node.Level + 1, Dimension: by, Agent: node.Agent, Session: node.Session}
		switch by {
		case ByMonth:
			row.Label = date[:min(len(date), len("2006-01"))]
		case ByDay:
			row.Label = date
		case ByAgent:
			row.Label, row.Agent = string(root.Agent), root.Agent
		case ByActivity:
			row.Label = activity
		case BySession:
			row.Label, row.Agent, row.Session = root.Title, root.Agent, root
		case ByModel:
			row.Label = model
		}
		value := row.Label
		if by == BySession {
			value = root.Identity()
		}
		edge := costEdge{node, value}
		child := t.nodes[edge]
		if child == nil {
			if value == "" && by <= ByDay {
				row.Label = "no date"
			}
			row.Key = node.Key + "\x00" + value
			child = &costNode{CostGroup: row}
			t.nodes[edge] = child
			node.children = append(node.children, child)
		}
		child.count(root)
		node = child
	}
	return node
}

func (n *costNode) count(root *Session) {
	if n.counted != root {
		n.counted = root
		n.Sessions++
	}
}

func (n *costNode) rollUp() {
	for _, child := range n.children {
		child.rollUp()
	}
	slices.SortFunc(n.children, compareSiblings)
	for _, child := range n.children {
		n.Cost.Add(child.Cost)
		n.Usage = n.Usage.Add(child.Usage)
	}
}

func compareSiblings(a, b *costNode) int {
	switch a.Dimension {
	case ByMonth, ByDay:
		return strings.Compare(b.Key, a.Key)
	case ByActivity:
		return strings.Compare(a.Key, b.Key)
	}
	return cmp.Or(cmp.Compare(b.Cost.USD, a.Cost.USD), strings.Compare(a.Label, b.Label), strings.Compare(a.Key, b.Key))
}

func (n *costNode) appendRows(rows []CostGroup) []CostGroup {
	rows = append(rows, n.CostGroup)
	for _, child := range n.children {
		rows = child.appendRows(rows)
	}
	return rows
}

// localDay is a date and the Unix seconds in [from, to) that fall on it. The date
// is empty for the unknown time 0.
type localDay struct {
	from, to int64
	date     string
}

func localDayOf(unix int64, loc *time.Location) localDay {
	if unix == 0 {
		return localDay{to: 1}
	}
	at := time.Unix(unix, 0).In(loc)
	hour, minute, second := at.Clock()
	midnight := unix - int64(hour*3600+minute*60+second)
	day := localDay{midnight, midnight + 24*3600, at.Format(time.DateOnly)}
	// A zone change moves midnight, so the range holds only within one zone.
	start, end := at.ZoneBounds()
	day.from = max(day.from, start.Unix())
	if !end.IsZero() {
		day.to = min(day.to, end.Unix())
	}
	return day
}

type Replay struct {
	USD   float64
	Usage Usage
}

// ModelRates explains the cost of one model in a session tree. Breakdown is
// gross, so it includes the replayed requests.
type ModelRates struct {
	Breakdown CostBreakdown
	Logged    bool
	Replayed  *Replay
}

func (s *Session) ModelRates() map[string]ModelRates {
	models := make(map[string]ModelRates)
	var visit func(*Session)
	visit = func(s *Session) {
		for name, breakdown := range s.ModelCostBreakdowns {
			m := models[name]
			m.Breakdown = m.Breakdown.Add(breakdown)
			models[name] = m
		}
		for i, r := range s.Requests {
			m := models[r.Usage.Model]
			m.Logged = m.Logged || r.Usage.CostUSD != nil
			if !s.ownsRequest(i) {
				if m.Replayed == nil {
					m.Replayed = &Replay{}
				}
				m.Replayed.USD += r.USD
				m.Replayed.Usage = m.Replayed.Usage.Add(r.Usage.WithUncachedInput())
			}
			models[r.Usage.Model] = m
		}
		for _, child := range s.Subagents {
			visit(child)
		}
	}
	visit(s)
	return models
}
