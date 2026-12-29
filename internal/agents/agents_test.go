package agents

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/motoki317/agtlog/internal/cost"
)

func TestDefinitionDerivesDirectoryNamesFromKind(t *testing.T) {
	definition := Definition{Kind: "sample"}
	if flag := definition.DirFlag(); flag != "sample-dir" {
		t.Errorf("DirFlag() = %q, want sample-dir", flag)
	}
	if env := definition.DirsEnv(); env != "AGTLOG_SAMPLE_DIRS" {
		t.Errorf("DirsEnv() = %q, want AGTLOG_SAMPLE_DIRS", env)
	}
}

func TestHomes(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind, env, subdir string
		defaults          []string
	}{
		{"claude", "CLAUDE_CONFIG_DIR", "projects", []string{".config/claude", ".claude"}},
		{"codex", "CODEX_HOME", "sessions", []string{".codex"}},
	} {
		defs := All()
		index := slices.IndexFunc(defs, func(d Definition) bool { return string(d.Kind) == tc.kind })
		if index < 0 {
			t.Fatalf("missing %s", tc.kind)
		}
		def := defs[index]
		extra := filepath.Join(home, "archive")
		var want []string
		for _, dir := range append(tc.defaults, "archive") {
			want = append(want, filepath.Join(home, dir, tc.subdir))
		}
		config := def.Roots(home, func(string) string { return "" }, []string{extra})
		if got := config.NewSource(cost.Calculator{}).Roots(); !slices.Equal(got, want) {
			t.Errorf("defaults = %v, want %v", got, want)
		}
		override := filepath.Join(home, "config-a,config-b")
		alias, err := filepath.Rel(cwd, override)
		if err != nil {
			t.Fatal(err)
		}
		config = def.Roots(home, func(key string) string {
			if key == tc.env {
				return override
			}
			return ""
		}, []string{extra, alias})
		want = []string{filepath.Join(override, tc.subdir), filepath.Join(extra, tc.subdir)}
		if got := config.NewSource(cost.Calculator{}).Roots(); !slices.Equal(got, want) {
			t.Errorf("override = %v, want %v", got, want)
		}
	}
}
