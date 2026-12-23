package tui

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
)

type sortState struct {
	kind listColumnKind
	desc bool
}

var defaultSort = sortState{kind: columnStarted}

func (s sortState) newestLast() bool {
	return !s.desc && (s.kind == columnStarted || s.kind == columnUpdated)
}

func (s sortState) press(kind listColumnKind) sortState {
	if s.kind != kind {
		return sortState{kind: kind, desc: preferDescending(kind)}
	}
	if s.desc == preferDescending(kind) {
		s.desc = !s.desc
		return s
	}
	return defaultSort
}

func preferDescending(kind listColumnKind) bool {
	return kind == columnSubagents || kind == columnCost
}

func compareSessionColumnValue(kind listColumnKind, left, right *model.Session) int {
	switch kind {
	case columnAgent:
		return cmp.Compare(left.Agent, right.Agent)
	case columnProject:
		return strings.Compare(left.Project, right.Project)
	case columnTitle:
		return strings.Compare(strings.ToLower(firstLine(left.Title)), strings.ToLower(firstLine(right.Title)))
	case columnModel:
		return strings.Compare(shortModelsWithCost(left, left.OwnedCost()), shortModelsWithCost(right, right.OwnedCost()))
	case columnSubagents:
		return cmp.Compare(subagentCount(left), subagentCount(right))
	case columnCost:
		return cmp.Compare(normalizedUSD(left.OwnedCost().USD), normalizedUSD(right.OwnedCost().USD))
	case columnStarted:
		return left.StartedAt.Compare(right.StartedAt)
	case columnUpdated:
		return left.UpdatedAt.Compare(right.UpdatedAt)
	default:
		return 0
	}
}

func normalizedUSD(usd float64) float64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd < 0 {
		return 0
	}
	return usd
}

func sortArrow(state sortState) string {
	if state.desc {
		return "↓"
	}
	return "↑"
}

// sortSessions breaks ties by the start and the identity. Neither changes while a
// session runs, so a live update moves no row of the default order.
func sortSessions(sessions []*model.Session, state sortState) {
	slices.SortFunc(sessions, func(left, right *model.Session) int {
		result := compareSessionColumnValue(state.kind, left, right)
		if state.desc {
			result = -result
		}
		if result = cmp.Or(result, left.StartedAt.Compare(right.StartedAt)); result != 0 {
			return result
		}
		return strings.Compare(left.Identity(), right.Identity())
	})
}
