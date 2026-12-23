package tui

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/model"
)

type sortState struct {
	kind listColumnKind
	desc bool
}

var defaultSort = sortState{kind: columnStarted, desc: true}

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
	switch kind {
	case columnStarted, columnUpdated, columnSubagents, columnCost:
		return true
	default:
		return false
	}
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
	}
	return columnTime(kind, left).Compare(columnTime(kind, right))
}

func columnTime(kind listColumnKind, session *model.Session) time.Time {
	switch kind {
	case columnStarted:
		return session.StartedAt
	case columnUpdated:
		return session.UpdatedAt
	}
	return time.Time{}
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

func sortSessions(sessions []*model.Session, state sortState) {
	slices.SortFunc(sessions, func(left, right *model.Session) int {
		if unknown := columnTime(state.kind, left).IsZero(); unknown != columnTime(state.kind, right).IsZero() {
			if unknown {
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
		return model.NewestFirst(left, right)
	})
}
