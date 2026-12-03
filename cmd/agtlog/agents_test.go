package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/motoki317/agtlog/internal/agents"
	"github.com/motoki317/agtlog/internal/source"
)

func TestHelpAndAgentValidationFollowTable(t *testing.T) {
	definitions := agents.All()
	kinds := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		kinds = append(kinds, string(definition.Kind))
		t.Setenv(definition.DirsEnv(), "")
	}
	for _, prefix := range [][]string{nil, {"list"}, {"show", "session-alpha"}, {"search", "lunar"}} {
		name := "top level"
		if len(prefix) != 0 {
			name = prefix[0]
		}
		t.Run(name, func(t *testing.T) {
			var output, diagnostics bytes.Buffer
			unexpectedFactory := func(context.Context, cliOptions) (*source.Registry, error) {
				t.Fatal("factory called for help or invalid agent")
				return nil, nil
			}
			if err := executeWithDiagnostics(t.Context(), append(prefix, "--help"), &output, &diagnostics, unexpectedFactory); err != nil || diagnostics.Len() != 0 {
				t.Fatalf("help error = %v, diagnostics = %q", err, &diagnostics)
			}
			help := output.String()
			if want := "limit sessions to " + strings.Join(kinds, " or ") + "\n"; !strings.Contains(help, want) {
				t.Fatalf("help = %q, missing %q", help, want)
			}
			if len(prefix) == 0 {
				var usage []string
				for _, definition := range definitions {
					usage = append(usage, "[--"+definition.DirFlag()+" PATH]")
				}
				want := "[--agent " + strings.Join(kinds, "|") + "] " + strings.Join(usage, " ") + " [--theme"
				if !strings.Contains(help, want) {
					t.Fatalf("help = %q, missing %q", help, want)
				}
			}
			for _, definition := range definitions {
				if !strings.Contains(help, "-"+definition.DirFlag()) || !strings.Contains(help, "additional "+definition.Label+" home (repeatable, overrides "+definition.DirsEnv()) {
					t.Fatalf("help = %q, missing home flag or description for %s", help, definition.Kind)
				}
			}
			if strings.Count(help, "repeatable, overrides AGTLOG_") != len(definitions) {
				t.Fatalf("help home flags differ from the table: %q", help)
			}
			err := executeWithDiagnostics(t.Context(), append(prefix, "--agent", "unknown"), io.Discard, io.Discard, unexpectedFactory)
			if want := fmt.Sprintf("invalid agent %q: use %s", "unknown", strings.Join(kinds, " or ")); err == nil || err.Error() != want {
				t.Fatalf("invalid agent error = %v, want %q", err, want)
			}
			home := t.TempDir()
			for _, definition := range definitions {
				var got cliOptions
				factory := func(_ context.Context, options cliOptions) (*source.Registry, error) {
					got = options
					return nil, errors.New("stop after parsing")
				}
				args := append(prefix, "--agent", string(definition.Kind), "--"+definition.DirFlag(), home)
				err := executeWithDiagnostics(t.Context(), args, io.Discard, io.Discard, factory)
				if got.agent != string(definition.Kind) || !slices.Equal(got.agentDirs[definition.Kind], []string{home}) {
					t.Fatalf("%v reached factory with options %+v, error = %v", args, got, err)
				}
			}
		})
	}
}
