package agents

import (
	"os"
	"slices"
	"strings"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/agy"
	"github.com/motoki317/agtlog/internal/source/claude"
	"github.com/motoki317/agtlog/internal/source/codex"
	"github.com/motoki317/agtlog/internal/source/freehand"
)

type Definition struct {
	Kind        model.AgentKind
	Label       string
	DefaultHome string
	NewSource   func(cost.Calculator, []string) source.Source
	homeEnv     string
	roots       func(home, override string, extra []string) []string
}

var table = [...]Definition{
	{
		Kind: model.AgentClaude, Label: "Claude",
		DefaultHome: claude.DefaultHome, homeEnv: "CLAUDE_CONFIG_DIR", roots: claude.Roots,
		NewSource: func(calculator cost.Calculator, roots []string) source.Source {
			return claude.NewSource(claude.NewParser(calculator), roots)
		},
	},
	{
		Kind: model.AgentCodex, Label: "Codex",
		DefaultHome: codex.DefaultHome, homeEnv: "CODEX_HOME", roots: codex.Roots,
		NewSource: func(calculator cost.Calculator, roots []string) source.Source {
			return codex.NewSource(codex.NewParser(calculator, "gpt-5"), roots)
		},
	},
	{
		Kind: model.AgentAgy, Label: "Antigravity CLI",
		DefaultHome: agy.DefaultHome, roots: agy.Roots,
		NewSource: func(calculator cost.Calculator, roots []string) source.Source {
			return agy.NewSource(calculator, roots)
		},
	},
	{
		Kind: model.AgentFreeHand, Label: "FreeHand",
		DefaultHome: freehand.DefaultHome, homeEnv: "FREEHAND_HOME", roots: freehand.Roots,
		NewSource: func(calculator cost.Calculator, roots []string) source.Source {
			return freehand.NewSource(calculator, roots)
		},
	},
}

func All() []Definition {
	return slices.Clone(table[:])
}

func (definition Definition) DirFlag() string { return string(definition.Kind) + "-dir" }

func (definition Definition) DirsEnv() string {
	return "AGTLOG_" + strings.ToUpper(string(definition.Kind)) + "_DIRS"
}

func (definition Definition) Roots(home string, extra []string) []string {
	return definition.roots(home, os.Getenv(definition.homeEnv), extra)
}

func Contains(kind model.AgentKind) bool {
	return index(kind) >= 0
}

func Kinds(separator string) string {
	kinds := make([]string, 0, len(table))
	for _, definition := range table {
		kinds = append(kinds, string(definition.Kind))
	}
	return strings.Join(kinds, separator)
}

func Next(kind model.AgentKind) model.AgentKind {
	next := index(kind) + 1
	if next == len(table) {
		return ""
	}
	return table[next].Kind
}

func index(kind model.AgentKind) int {
	return slices.IndexFunc(table[:], func(definition Definition) bool {
		return definition.Kind == kind
	})
}
