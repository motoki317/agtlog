package agents

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/motoki317/agtlog/internal/cost"
)

func TestOpenCodeDatabases(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "data")
	extra := filepath.Join(home, "archive")
	for _, test := range []struct {
		override string
		want     []string
	}{
		{"", []string{filepath.Join(data, "opencode", "opencode.db")}},
		{"channel.db", []string{filepath.Join(data, "opencode", "channel.db")}},
		{filepath.Join(home, "custom.db"), []string{filepath.Join(home, "custom.db")}},
		{":memory:", nil},
	} {
		env := map[string]string{"XDG_DATA_HOME": data, "OPENCODE_DB": test.override}
		cfg := openCodeLocations(home, func(name string) string { return env[name] }, []string{extra, extra})
		want := append(test.want, filepath.Join(extra, "opencode.db"))
		if got := cfg.NewSource(cost.Calculator{}).Roots(); !slices.Equal(got, want) {
			t.Fatalf("override %q: got %v want %v", test.override, got, want)
		}
		if !slices.Contains(cfg.Protected, filepath.Join(data, "opencode")) || !slices.Contains(cfg.Protected, extra) || slices.Contains(cfg.Protected, home) {
			t.Fatal(cfg.Protected)
		}
	}
}
