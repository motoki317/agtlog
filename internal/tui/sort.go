package tui

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
)

type sortState struct {
	kind   listColumnKind
	desc   bool
	active bool
}

func (s sortState) press(kind listColumnKind) sortState {
	if !s.active || s.kind != kind {
		return sortState{kind: kind, desc: preferDescending(kind), active: true}
	}
	if s.desc == preferDescending(kind) {
		s.desc = !s.desc
		return s
	}
	return sortState{}
}

func preferDescending(kind listColumnKind) bool {
	switch kind {
	case columnSteps, columnSubagents, columnCost:
		return true
	default:
		return false
	}
}

func compareSessionColumnValue(kind listColumnKind, left, right *model.Session) int {
	result := 0
	switch kind {
	case columnAgent:
		result = cmp.Compare(left.Agent, right.Agent)
	case columnProject:
		result = strings.Compare(left.Project, right.Project)
	case columnTitle:
		result = strings.Compare(strings.ToLower(firstLine(left.Title)), strings.ToLower(firstLine(right.Title)))
	case columnModel:
		result = strings.Compare(shortModelsWithCost(left, left.OwnedCost()), shortModelsWithCost(right, right.OwnedCost()))
	case columnAge:
		result = left.UpdatedAt.Compare(right.UpdatedAt)
	case columnSteps:
		result = cmp.Compare(left.TotalSteps(), right.TotalSteps())
	case columnSubagents:
		result = cmp.Compare(subagentCount(left), subagentCount(right))
	case columnCost:
		result = cmp.Compare(normalizedUSD(left.OwnedCost().USD), normalizedUSD(right.OwnedCost().USD))
	}
	return result
}

func normalizedUSD(usd float64) float64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd < 0 {
		return 0
	}
	return usd
}

func sortColumnLabel(kind listColumnKind) string {
	switch kind {
	case columnAgent:
		return "agent"
	case columnProject:
		return "project"
	case columnTitle:
		return "title"
	case columnModel:
		return "model"
	case columnAge:
		return "age"
	case columnSteps:
		return "steps"
	case columnSubagents:
		return "subs"
	case columnCost:
		return "cost"
	default:
		return ""
	}
}

func sortArrow(state sortState) string {
	if state.desc {
		return "↓"
	}
	return "↑"
}

func sortSessions(sessions []*model.Session, state sortState) {
	if !state.active {
		return
	}
	slices.SortStableFunc(sessions, func(left, right *model.Session) int {
		if state.kind == columnAge && left.UpdatedAt.IsZero() != right.UpdatedAt.IsZero() {
			if left.UpdatedAt.IsZero() {
				return 1
			}
			return -1
		}
		result := compareSessionColumnValue(state.kind, left, right)
		if state.desc {
			result = -result
		}
		if result != 0 {
			return result
		}
		return strings.Compare(sessionIdentity(left), sessionIdentity(right))
	})
}
