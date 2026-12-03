package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	machinecli "github.com/motoki317/agtlog/internal/cli"
	"github.com/motoki317/agtlog/internal/model"
)

func TestListAgyHomes(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	defaultHome := filepath.Join(home, ".gemini", "antigravity-cli")
	extraEnv := filepath.Join(home, "agy-env")
	extraFlag := filepath.Join(home, "agy-flag")
	writeAgyConversation(t, defaultHome, "default")
	writeAgyConversation(t, extraEnv, "extra-env")
	writeAgyConversation(t, extraFlag, "extra-flag")
	t.Setenv("AGTLOG_AGY_DIRS", extraEnv)

	for _, test := range []struct {
		name       string
		args, want []string
	}{
		{name: "environment", want: []string{"agy:default", "agy:extra-env"}},
		{name: "flag", args: []string{"--agy-dir", extraFlag}, want: []string{"agy:default", "agy:extra-flag"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output, diagnostics bytes.Buffer
			args := append([]string{"list", "--agent", "agy", "--offline", "--all"}, test.args...)
			if err := executeWithDiagnostics(t.Context(), args, &output, &diagnostics, defaultRegistry); err != nil || diagnostics.Len() != 0 {
				t.Fatalf("list error = %v, diagnostics = %s", err, &diagnostics)
			}
			var response machinecli.ListResponse
			if err := json.Unmarshal(output.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			var refs []string
			for _, session := range response.Sessions {
				refs = append(refs, session.Ref)
				if session.Agent != string(model.AgentAgy) || !session.Cost.Complete || session.Cost.Estimated ||
					session.Cost.USD <= 0 {
					t.Fatalf("unexpected agy session: %+v", session)
				}
			}
			slices.Sort(refs)
			if response.SchemaVersion != 2 || !slices.Equal(refs, test.want) {
				t.Fatalf("schema = %d, refs = %v, want schema 2 and %v", response.SchemaVersion, refs, test.want)
			}
		})
	}
}

func TestAgyHomeIsProtectedFromCacheWrites(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	extra := filepath.Join(home, "agy-extra")
	writeAgyConversation(t, extra, "relay")
	cache := filepath.Join(extra, "cache")
	t.Setenv("XDG_CACHE_HOME", cache)
	before := snapshotTree(t, extra)

	var output, diagnostics bytes.Buffer
	args := []string{"list", "--agent", "agy", "--agy-dir", extra, "--offline", "--all"}
	if err := executeWithDiagnostics(t.Context(), args, &output, &diagnostics, defaultRegistry); err != nil || diagnostics.Len() != 0 {
		t.Fatalf("list error = %v, diagnostics = %s", err, &diagnostics)
	}
	if after := snapshotTree(t, extra); !slices.Equal(before, after) {
		t.Fatalf("agy home changed from %v to %v", before, after)
	}
}

func writeAgyConversation(t *testing.T, home, id string) {
	t.Helper()
	dir := filepath.Join(home, "brain", id, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	text := `{"step_index":0,"type":"USER_INPUT","created_at":"2026-08-05T01:24:00Z","content":"Check the relay."}
{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-08-05T01:24:01Z","model":"gemini-4-hydrogen-high","input_tokens":100,"cache_read_tokens":200,"output_tokens":50}
`
	if err := os.WriteFile(filepath.Join(dir, "transcript_full.jsonl"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
