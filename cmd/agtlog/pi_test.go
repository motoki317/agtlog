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
)

func TestListPiHomes(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	for id, dir := range map[string]string{
		"base":   ".pi/agent/sessions/--deck--",
		"other":  "profile/sessions",
		"extra":  "archive/sessions/--deck--",
		"child":  "archive/sessions/--deck--/extra/run",
		"flat":   "elsewhere",
		"nested": "elsewhere/--deck--",
	} {
		dir = filepath.Join(home, dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		log := fmt.Sprintf(`{"type":"session","id":%q}
{"type":"message","message":{"role":"user","content":"Watch"}}`, id)
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(home, "archive")
	for _, tc := range []struct {
		agent, flat, extra string
		flags, want        []string
	}{
		{want: []string{"pi:base"}},
		{agent: "~/profile", extra: archive, want: []string{"pi:extra", "pi:other"}},
		{agent: "~/profile", flat: "~/elsewhere", extra: home, flags: []string{"--pi-dir", archive}, want: []string{"pi:extra", "pi:flat"}},
	} {
		t.Setenv("PI_CODING_AGENT_DIR", tc.agent)
		t.Setenv("PI_CODING_AGENT_SESSION_DIR", tc.flat)
		t.Setenv("AGTLOG_PI_DIRS", tc.extra)
		var out, diag bytes.Buffer
		args := append([]string{"list", "--agent", "pi", "--all"}, tc.flags...)
		if err := executeWithDiagnostics(t.Context(), args, &out, &diag, defaultRegistry); err != nil || diag.Len() != 0 {
			t.Fatalf("list: %v, %s", err, &diag)
		}
		var response machinecli.ListResponse
		if err := json.Unmarshal(out.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, session := range response.Sessions {
			refs = append(refs, session.Ref)
		}
		slices.Sort(refs)
		if !slices.Equal(refs, tc.want) {
			t.Fatalf("refs = %v, want %v", refs, tc.want)
		}
	}
}
