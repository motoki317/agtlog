package claude_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motoki317/agtlog/internal/cli"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/claude"
)

func TestQueuedCommandsAreSearchable(t *testing.T) {
	t.Setenv("AGTLOG_CLAUDE_DIRS", "")
	dir := t.TempDir()
	content := strings.Join(claude.QueuedCommandFixtureLines(), "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "session-grove.jsonl"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	parser := claude.NewParser(cost.NewCalculator(nil))
	adapter := claude.NewSource(parser, []string{dir})
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{})
	for _, test := range []struct {
		pattern string
		index   int
	}{
		{"Mark the amber trail", 2},
		{"The grove scout finished\nCheck the eastern gate", 3},
	} {
		var output bytes.Buffer
		err := cli.Execute(t.Context(), []string{"search", test.pattern, "--agent", "claude"}, &output, io.Discard,
			func(context.Context, cli.Options) (cli.Registry, error) { return registry, nil })
		if err != nil {
			t.Fatalf("search %q error = %v", test.pattern, err)
		}
		var response cli.SearchResponse
		if err := json.Unmarshal(output.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if len(response.Warnings) != 0 || len(response.Hits) != 1 || response.Hits[0].Event.Kind != "user" || response.Hits[0].Event.Index != test.index {
			t.Errorf("search %q = %#v, want one user hit at index %d", test.pattern, response, test.index)
		}
	}
}
