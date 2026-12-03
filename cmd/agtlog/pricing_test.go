package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	machinecli "github.com/motoki317/agtlog/internal/cli"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/tui"
)

func TestUserPricingFileUsesXDGThenHome(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	log := writeClaudeReplay(t, filepath.Join(home, "claude-base"), "observatory", "session-pricing", "2026-01-02T03:04:05Z")
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	const modelKey = "orchard-model"
	if err := os.WriteFile(log, bytes.ReplaceAll(data, []byte("claude-opus-4-8"), []byte(modelKey)), 0o600); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(home, "config")
	writeUserPricingFile(t, filepath.Join(home, ".config", "agtlog", "fallback-pricing.json"), `{"`+modelKey+`":{"input_cost_per_token":0.125,"output_cost_per_token":0}}`)
	writeUserPricingFile(t, filepath.Join(configDir, "agtlog", "fallback-pricing.json"), `{"`+modelKey+`":{"input_cost_per_token":0.25,"output_cost_per_token":0}}`)
	for _, test := range []struct {
		name string
		xdg  string
		cost float64
	}{
		{"absolute XDG", configDir, 2.5},
		{"relative XDG", "relative-config", 1.25},
		{"unset XDG", "", 1.25},
		{"missing file", filepath.Join(home, "missing-config"), 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", test.xdg)
			var output, diagnostics bytes.Buffer
			if err := executeWithDiagnostics(t.Context(), []string{"list", "--agent", "claude"}, &output, &diagnostics, defaultRegistry); err != nil || diagnostics.Len() != 0 {
				t.Fatalf("list error = %v, diagnostics = %s", err, &diagnostics)
			}
			var response machinecli.ListResponse
			if err := json.Unmarshal(output.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if len(response.Sessions) != 1 || math.Abs(response.Sessions[0].Cost.USD-test.cost) > 1e-12 || response.Sessions[0].Cost.Complete != (test.cost > 0) {
				t.Fatalf("sessions = %+v, want one session that costs %v", response.Sessions, test.cost)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(home, "missing-config")); !os.IsNotExist(err) {
		t.Fatalf("missing config directory stat error = %v, want not exist", err)
	}
}

func TestInvalidUserPricingStopsStartupAndSubcommands(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	config := filepath.Join(home, "config")
	t.Setenv("XDG_CONFIG_HOME", config)
	path := filepath.Join(config, "agtlog", "fallback-pricing.json")
	writeUserPricingFile(t, path, `{"model":{"input_cost_per_token":-1,"output_cost_per_token":0}}`)

	for _, args := range [][]string{
		{"--offline"}, {"--refresh-prices"}, {"list"}, {"list", "--refresh-prices"}, {"show", "session-alpha"}, {"search", "lunar"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var output, diagnostics bytes.Buffer
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err := executeApplication(ctx, args, strings.NewReader(""), &output, &diagnostics, defaultRegistry,
				func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error {
					t.Fatal("TUI runner started with invalid pricing")
					return nil
				})
			if output.Len() != 0 || err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("stdout = %q, error = %v, want pricing error naming %s", &output, err, path)
			}
			if !machinecli.IsCommand(args[0]) {
				if _, ok := machinecli.ExitStatus(err); ok {
					t.Fatal("TUI startup error would bypass the plain stderr diagnostic")
				}
			} else {
				var response machinecli.ErrorResponse
				status, _ := machinecli.ExitStatus(err)
				if err := json.Unmarshal(diagnostics.Bytes(), &response); err != nil || status != 2 || response.Error.Code != "usage" || !strings.Contains(response.Error.Message, path) {
					t.Fatalf("exit status = %d, diagnostics = %q, want usage JSON error naming %s", status, &diagnostics, path)
				}
			}
		})
	}
}

type pricingResponse string

func (body pricingResponse) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

func TestPricingRefreshPreservesUserFileWithSharedXDGHome(t *testing.T) {
	home := t.TempDir()
	setRegistryEnvironment(t, home)
	shared := filepath.Join(home, "cache")
	t.Setenv("XDG_CACHE_HOME", shared)
	t.Setenv("XDG_CONFIG_HOME", shared)
	appDir := filepath.Join(shared, "agtlog")
	userPath := filepath.Join(appDir, "fallback-pricing.json")
	const userData = `{"orchard-model":{"input_cost_per_token":0.125,"output_cost_per_token":0}}`
	const upstreamData = `{"orchard-model":{"input_cost_per_token":0.25,"output_cost_per_token":0}}`
	writeUserPricingFile(t, userPath, userData)

	transport := http.DefaultTransport
	http.DefaultTransport = pricingResponse(upstreamData)
	t.Cleanup(func() { http.DefaultTransport = transport })
	var output, diagnostics bytes.Buffer
	if err := executeWithDiagnostics(t.Context(), []string{"list", "--refresh-prices"}, &output, &diagnostics, defaultRegistry); err != nil || diagnostics.Len() != 0 {
		t.Fatalf("list --refresh-prices error = %v, diagnostics = %s", err, &diagnostics)
	}
	if got, err := os.ReadFile(userPath); err != nil || string(got) != userData {
		t.Fatalf("user pricing = %q, error = %v, want %q", got, err, userData)
	}
	if got, err := os.ReadFile(filepath.Join(appDir, "pricing.json")); err != nil || string(got) != upstreamData {
		t.Fatalf("cached pricing = %q, error = %v, want %q", got, err, upstreamData)
	}
}

func writeUserPricingFile(t *testing.T, path, payload string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
}
