package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	machinecli "github.com/motoki317/agtlog/internal/cli"
	"github.com/motoki317/agtlog/internal/model"
)

func TestListFreeHandHomes(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	for id, dir := range map[string]string{
		"default":    filepath.Join(home, ".freehand"),
		"override":   filepath.Join(home, "freehand-home"),
		"extra-env":  filepath.Join(home, "freehand-env"),
		"extra-flag": filepath.Join(home, "freehand-flag"),
	} {
		dir = filepath.Join(dir, "sessions", id, "log")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "journal.jsonl"), []byte(
			`{"kind":"user","text":"Check the relay","ts":1}`+"\n"+
				fmt.Sprintf(`{"kind":"model_call","model":"gpt-6.1-sol","input_tokens":%d,"output_tokens":100,"ts":2,"cost_usd":999}`+"\n", 1000+len(id)),
		), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, override, extra string
		flags, want           []string
	}{
		{name: "default", want: []string{"freehand:default"}},
		{name: "environment", override: "freehand-home", extra: "freehand-env", want: []string{"freehand:extra-env", "freehand:override"}},
		{name: "flag overrides extra environment", override: "freehand-home", extra: "freehand-env",
			flags: []string{"--freehand-dir", filepath.Join(home, "freehand-flag")}, want: []string{"freehand:extra-flag", "freehand:override"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.override != "" {
				t.Setenv("FREEHAND_HOME", filepath.Join(home, test.override))
			}
			if test.extra != "" {
				t.Setenv("AGTLOG_FREEHAND_DIRS", filepath.Join(home, test.extra))
			}
			var output, diagnostics bytes.Buffer
			args := append([]string{"list", "--agent", "freehand", "--all"}, test.flags...)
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
				if session.Agent != string(model.AgentFreeHand) || !session.Cost.Complete || session.Cost.Estimated ||
					session.Cost.USD <= 0 || session.Cost.USD == 999 {
					t.Fatalf("unexpected FreeHand summary: %+v", session)
				}
			}
			slices.Sort(refs)
			if response.SchemaVersion != 2 || !slices.Equal(refs, test.want) {
				t.Fatalf("schema %d, refs %v, want schema 2 and %v", response.SchemaVersion, refs, test.want)
			}
		})
	}
}
