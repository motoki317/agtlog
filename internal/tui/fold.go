package tui

import "maps"

// folds holds which rows are unfolded.
type folds struct {
	open    bool // The state of a row that the reader did not touch.
	flipped map[string]bool
}

func newFolds(open bool) folds { return folds{open, make(map[string]bool)} }

func (f folds) expanded(key string) bool { return f.open != f.flipped[key] }

// toggle copies the map, because the clones of a screen share it.
func (f *folds) toggle(key string) {
	f.flipped = maps.Clone(f.flipped)
	f.flipped[key] = !f.flipped[key]
}

func (f folds) mark(key string, expandable bool) foldMark {
	return foldMark{expandable: expandable, expanded: expandable && f.expanded(key)}
}

type foldMark struct {
	expandable, expanded bool
	cell                 int // Where the marker stands in the line. Negative without one.
}

// glyph takes one cell also on a row that cannot fold, so that the texts align.
func (m foldMark) glyph() string {
	switch {
	case !m.expandable:
		return " "
	case m.expanded:
		return glyphExpanded
	default:
		return glyphCollapsed
	}
}
