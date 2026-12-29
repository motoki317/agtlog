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

func TestListPiSkipsMalformedLinesButWarnsOnUnknownVersion(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", home)
	const session = `{"type":"session","id":"old"}
{"type":"message","message":{"role":"user","content":"Recover"}}`
	for name, data := range map[string]string{
		"recover": "broken\n\n" + session,
		"foreign": "{\"type\":\"trace\"}\n" + session,
		"new":     `{"type":"session","id":"future","version":4}`,
	} {
		if err := os.WriteFile(filepath.Join(home, name+".jsonl"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, diag bytes.Buffer
	if err := executeWithDiagnostics(t.Context(), []string{"list", "--agent", "pi", "--all"}, &out, &diag, defaultRegistry); err != nil {
		t.Fatalf("%v: %s", err, &diag)
	}
	var response machinecli.ListResponse
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Sessions) != 1 || response.Sessions[0].Ref != "pi:old" {
		t.Errorf("sessions = %v, want pi:old", response.Sessions)
	}
	if len(response.Warnings) != 1 || response.Warnings[0].Code != "unreadable_session" || !bytes.Contains(out.Bytes(), []byte("unsupported Pi session version 4")) {
		t.Errorf("warnings = %v, want one version warning", response.Warnings)
	}
}
