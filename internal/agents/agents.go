package agents

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/agy"
	"github.com/motoki317/agtlog/internal/source/claude"
	"github.com/motoki317/agtlog/internal/source/codex"
	"github.com/motoki317/agtlog/internal/source/freehand"
	"github.com/motoki317/agtlog/internal/source/opencode"
	"github.com/motoki317/agtlog/internal/source/pi"
)

type RootResolver func(home string, getenv func(string) string, extra []string) Locations

type Definition struct {
	Kind        model.AgentKind
	Label       string
	DefaultHome string
	Roots       RootResolver
}

// Locations binds an adapter's native layout before the cache and pricing table
// open. A custom log directory need not sit inside the agent's configuration.
type Locations struct {
	Protected []string
	NewSource func(cost.Calculator) source.Source
}

var table = [...]Definition{
	{
		Kind: model.AgentClaude, Label: "Claude", DefaultHome: claude.DefaultHome,
		Roots: homeLogs("CLAUDE_CONFIG_DIR", "projects", func(c cost.Calculator, logs []string) source.Source {
			return claude.NewSource(claude.NewParser(c), logs)
		}, ".config/claude", claude.DefaultHome),
	},
	{
		Kind: model.AgentCodex, Label: "Codex", DefaultHome: codex.DefaultHome,
		Roots: homeLogs("CODEX_HOME", "sessions", func(c cost.Calculator, logs []string) source.Source {
			return codex.NewSource(c, "gpt-5", logs)
		}, codex.DefaultHome),
	},
	{
		Kind: model.AgentAgy, Label: "Antigravity CLI", DefaultHome: agy.DefaultHome,
		Roots: homeLogs("", "brain", agy.NewSource, agy.DefaultHome),
	},
	{
		Kind: model.AgentFreeHand, Label: "FreeHand", DefaultHome: freehand.DefaultHome,
		Roots: homeLogs("FREEHAND_HOME", "sessions", freehand.NewSource, freehand.DefaultHome),
	},
	{
		Kind: model.AgentPi, Label: "Pi", DefaultHome: pi.DefaultHome, Roots: piLogs,
	},
	{
		Kind: model.AgentOpenCode, Label: "OpenCode", DefaultHome: opencode.DefaultHome,
		Roots: openCodeLocations,
	},
}

func homeLogs[S source.Source](env, subdir string, build func(cost.Calculator, []string) S, defaults ...string) RootResolver {
	return func(home string, getenv func(string) string, extra []string) Locations {
		var homes, logs []string
		if override := getenv(env); env != "" && override != "" {
			homes = []string{override}
		} else {
			for _, dir := range defaults {
				homes = append(homes, filepath.Join(home, dir))
			}
		}
		homes = append(homes, extra...)
		for _, dir := range homes {
			logs = append(logs, filepath.Join(dir, subdir))
		}
		return Locations{
			Protected: append(homes, logs...),
			NewSource: func(c cost.Calculator) source.Source { return build(c, logs) },
		}
	}
}

func piLogs(home string, getenv func(string) string, extra []string) Locations {
	resolve := func(key string) string {
		path := getenv(key)
		if path == "~" || strings.HasPrefix(path, "~/") {
			return filepath.Join(home, path[1:])
		}
		return path
	}
	dir := resolve("PI_CODING_AGENT_DIR")
	if dir == "" {
		dir = filepath.Join(home, pi.DefaultHome)
	}
	flat := resolve("PI_CODING_AGENT_SESSION_DIR")
	protected := []string{dir}
	var logs []string
	if flat == "" {
		logs = append(logs, filepath.Join(dir, "sessions"))
	} else {
		protected = append(protected, flat)
	}
	for _, home := range extra {
		logs = append(logs, filepath.Join(home, "sessions"))
	}
	return Locations{
		Protected: slices.Concat(protected, extra, logs),
		NewSource: func(c cost.Calculator) source.Source { return pi.NewSource(c, logs, flat) },
	}
}

func All() []Definition {
	return slices.Clone(table[:])
}

func (definition Definition) DirFlag() string { return string(definition.Kind) + "-dir" }

func (definition Definition) DirsEnv() string {
	return "AGTLOG_" + strings.ToUpper(string(definition.Kind)) + "_DIRS"
}

func Contains(kind model.AgentKind) bool {
	return slices.ContainsFunc(table[:], func(definition Definition) bool {
		return definition.Kind == kind
	})
}

func Kinds(separator string) string {
	kinds := make([]string, 0, len(table))
	for _, definition := range table {
		kinds = append(kinds, string(definition.Kind))
	}
	return strings.Join(kinds, separator)
}

func openCodeLocations(home string, getenv func(string) string, extra []string) Locations {
	data := filepath.Join(home, opencode.DefaultHome)
	if xdg := getenv("XDG_DATA_HOME"); xdg != "" {
		data = filepath.Join(xdg, "opencode")
	}
	const filename = "opencode.db"
	var databases []string
	if db := getenv("OPENCODE_DB"); db != ":memory:" {
		if db == "" {
			db = filename
		}
		if !filepath.IsAbs(db) {
			db = filepath.Join(data, db)
		}
		databases = append(databases, db)
	}
	for _, dir := range extra {
		databases = append(databases, filepath.Join(dir, filename))
	}
	return Locations{
		Protected: slices.Concat([]string{data}, extra, databases),
		NewSource: func(c cost.Calculator) source.Source { return opencode.NewSource(c, databases) },
	}
}
