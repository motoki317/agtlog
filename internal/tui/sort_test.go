package tui

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/model"
)

func TestSortPresses(t *testing.T) {
	for _, test := range []struct {
		presses []listColumnKind
		want    sortState
	}{
		{nil, sortState{columnStarted, true}},
		{[]listColumnKind{columnStarted}, sortState{columnStarted, false}},
		{[]listColumnKind{columnStarted, columnStarted}, sortState{columnStarted, true}},
		{[]listColumnKind{columnTitle}, sortState{columnTitle, false}},
		{[]listColumnKind{columnTitle, columnTitle}, sortState{columnTitle, true}},
		{[]listColumnKind{columnTitle, columnTitle, columnTitle}, sortState{columnStarted, true}},
		{[]listColumnKind{columnTitle, columnUpdated}, sortState{columnUpdated, true}},
		{[]listColumnKind{columnCost}, sortState{columnCost, true}},
		{[]listColumnKind{columnSubagents}, sortState{columnSubagents, true}},
		{[]listColumnKind{columnAgent}, sortState{columnAgent, false}},
	} {
		state := defaultSort
		for _, kind := range test.presses {
			state = state.press(kind)
		}
		if state != test.want {
			t.Errorf("presses %v sort by %v, want %v", test.presses, state, test.want)
		}
	}
}

// Every live update changes UpdatedAt, of a nested subagent also in its parents.
func TestALiveUpdateMovesNoRow(t *testing.T) {
	at := func(minute int) time.Time { return goldenNow.Add(time.Duration(minute) * time.Minute) }
	nested := &model.Session{ID: "nested", StartedAt: at(1)}
	old := &model.Session{ID: "old", StartedAt: at(0), Subagents: []*model.Session{nested, {ID: "nested later", StartedAt: at(2)}}}
	sessions := []*model.Session{{ID: "unknown"}, old, {ID: "twin b", StartedAt: at(5)}, {ID: "newest", StartedAt: at(9)}, {ID: "twin a", StartedAt: at(5)}}
	listed := func() (ids []string) {
		sortSessions(sessions, defaultSort)
		for _, s := range sessions {
			ids = append(ids, s.ID)
		}
		for _, row := range flattenSubagents(&model.Session{Subagents: sessions}, defaultSort) {
			ids = append(ids, row.s.ID)
		}
		return ids
	}
	want := []string{"newest", "twin a", "twin b", "old", "unknown",
		"newest", "twin a", "twin b", "old", "nested later", "nested", "unknown"}
	for _, updated := range [][]*model.Session{nil, {old}, {nested, old}, {sessions[2]}, {sessions[0]}} {
		for _, s := range updated {
			s.UpdatedAt = at(20)
		}
		slices.Reverse(sessions)
		if got := listed(); !slices.Equal(got, want) {
			t.Fatalf("after an update the rows are %q, want %q", got, want)
		}
	}
}

func TestSortSessionsUsesDisplayedColumnValues(t *testing.T) {
	earlier := time.Date(2026, time.July, 22, 8, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Hour)
	for _, test := range []struct {
		name        string
		kind        listColumnKind
		left, right *model.Session
	}{
		{name: "agent", kind: columnAgent, left: &model.Session{Agent: model.AgentClaude}, right: &model.Session{Agent: model.AgentCodex}},
		{name: "project", kind: columnProject, left: &model.Session{Project: "asteroid"}, right: &model.Session{Project: "nebula"}},
		{name: "title", kind: columnTitle, left: &model.Session{Title: "alpha\nignored"}, right: &model.Session{Title: "Beta"}},
		{name: "model", kind: columnModel, left: &model.Session{Models: []string{"claude-alpha"}}, right: &model.Session{Models: []string{"claude-beta"}}},
		{name: "started", kind: columnStarted, left: &model.Session{StartedAt: earlier}, right: &model.Session{StartedAt: later}},
		{name: "updated", kind: columnUpdated, left: &model.Session{UpdatedAt: earlier}, right: &model.Session{UpdatedAt: later}},
		{name: "subagents", kind: columnSubagents, left: &model.Session{Subagents: []*model.Session{{}}}, right: &model.Session{Subagents: []*model.Session{{Subagents: []*model.Session{{}}}}}},
		{name: "cost", kind: columnCost, left: &model.Session{Cost: model.Cost{USD: 1}}, right: &model.Session{Subagents: []*model.Session{{Cost: model.Cost{USD: 2}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.left.ID = "z"
			test.right.ID = "a"
			sessions := []*model.Session{test.right, test.left}
			sortSessions(sessions, sortState{kind: test.kind})
			if sessions[0] != test.left {
				t.Fatalf("sortSessions(%v) first = %q, want left value first", test.kind, sessions[0].ID)
			}
		})
	}
}

func TestSortSessionsUsesOwnedCost(t *testing.T) {
	ownedLower := &model.Session{ID: "owned-lower", Cost: model.Cost{USD: 10}, DuplicatedUSD: 9}
	ownedHigher := &model.Session{ID: "owned-higher", Cost: model.Cost{USD: 5}}
	sessions := []*model.Session{ownedHigher, ownedLower}
	sortSessions(sessions, sortState{kind: columnCost})
	if sessions[0] != ownedLower {
		t.Fatalf("owned cost sort first = %q, want lower displayed value", sessions[0].ID)
	}
}

func TestAnUnknownTimeIsLastInBothDirections(t *testing.T) {
	at := goldenNow
	early, late := &model.Session{ID: "early", StartedAt: at, UpdatedAt: at}, &model.Session{ID: "late", StartedAt: at.Add(1), UpdatedAt: at.Add(1)}
	unknown := &model.Session{ID: "unknown"}
	for _, kind := range []listColumnKind{columnStarted, columnUpdated} {
		for desc, want := range map[bool][]*model.Session{false: {early, late, unknown}, true: {late, early, unknown}} {
			sessions := []*model.Session{unknown, late, early}
			if sortSessions(sessions, sortState{kind, desc}); !slices.Equal(sessions, want) {
				t.Errorf("column %v, desc %t: %q first and %q last", kind, desc, sessions[0].ID, sessions[2].ID)
			}
		}
	}
}

func TestSortSessionsNormalizesNonFiniteAndNegativeCosts(t *testing.T) {
	for _, usd := range []float64{math.NaN(), math.Inf(-1), math.Inf(1), -1} {
		invalid := &model.Session{ID: "alpha", Cost: model.Cost{USD: usd}}
		zero := &model.Session{ID: "beta", Cost: model.Cost{USD: 0}}
		for _, desc := range []bool{false, true} {
			sessions := []*model.Session{zero, invalid}
			sortSessions(sessions, sortState{kind: columnCost, desc: desc})
			if sessions[0] != invalid {
				t.Errorf("desc=%t invalid cost %v sorted after zero; want identity tiebreak", desc, usd)
			}
		}
	}
}

func TestEqualValuesKeepTheDefaultOrder(t *testing.T) {
	older, newer := &model.Session{ID: "a", StartedAt: goldenNow}, &model.Session{ID: "b", StartedAt: goldenNow.Add(time.Hour)}
	for _, desc := range []bool{false, true} {
		sessions := []*model.Session{older, newer}
		if sortSessions(sessions, sortState{columnTitle, desc}); sessions[0] != newer {
			t.Errorf("desc %t: the older of two equal titles is first", desc)
		}
	}
}
