package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/agy"
	"github.com/motoki317/agtlog/internal/source/claude"
	"github.com/motoki317/agtlog/internal/source/codex"
	"github.com/motoki317/agtlog/internal/source/freehand"
	"github.com/motoki317/agtlog/internal/source/opencode"
	"github.com/motoki317/agtlog/internal/source/pi"
	"github.com/ncruces/go-sqlite3"
)

func TestCommandGoldenOutput(t *testing.T) {
	originalNow := textNow
	textNow = func() time.Time { return time.Date(2026, 8, 5, 11, 12, 4, 0, time.FixedZone("fictional", 9*60*60)) }
	t.Cleanup(func() { textNow = originalNow })
	tests := []struct {
		name string
		args []string
	}{
		{name: "list-json", args: []string{"list", "--all"}},
		{name: "list-text", args: []string{"list", "--all", "--format", "text"}},
		{name: "show-json", args: []string{"show", "claude:session-claude", "--all"}},
		{name: "show-text", args: []string{"show", "claude:session-claude", "--all", "--format", "text"}},
		{name: "show-agy-json", args: []string{"show", "agy:relay-navigation", "--all"}},
		{name: "show-agy-child-json", args: []string{"show", "agy:relay-navigation#relay-wiring", "--all"}},
		{name: "show-agy-grandchild-json", args: []string{"show", "agy:relay-navigation#relay-wiring/relay-gauge", "--all", "--no-events"}},
		{name: "show-freehand-json", args: []string{"show", "freehand:relay-origin", "--all"}},
		{name: "show-pi-json", args: []string{"show", "pi:watch", "--all"}},
		{name: "show-opencode-json", args: []string{"show", "opencode:ses-dock", "--all"}},
		{name: "show-opencode-raw-json", args: []string{"show", "opencode:ses-dock#ses-lamp", "--raw", "0"}},
		{name: "search-json", args: []string{"search", "relay", "--all"}},
		{name: "search-text", args: []string{"search", "relay", "--all", "--format", "text"}},
	}
	db := goldenOpenCode(t)
	registry := goldenRegistry(db)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := Execute(context.Background(), test.args, &output, io.Discard, func(context.Context, Options) (Registry, error) { return registry, nil }); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", test.name+".golden")
			got := bytes.ReplaceAll(output.Bytes(), []byte(db), []byte("testdata/corpus/opencode.db"))
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("output differs from %s\n--- want ---\n%s\n--- got ---\n%s", path, want, got)
			}
		})
	}
}

func TestTextTablesAlignByDisplayCells(t *testing.T) {
	titles := []string{"火星の探査計画", "Cafe\u0301 relay", "Mars plan"}
	list, search := ListResponse{}, SearchResponse{}
	for _, title := range titles {
		list.Sessions = append(list.Sessions, Session{Ref: "claude:orbit", Project: title, Title: title})
		search.Hits = append(search.Hits, SearchHit{Session: HitSession{Ref: "claude:" + title}, Field: "text", Snippet: "relay"})
	}
	for _, test := range []struct {
		name, header, cell string
		response           any
	}{
		{name: "list", header: "TOKENS", cell: "0  ", response: list},
		{name: "search", header: "SNIPPET", cell: "relay", response: search},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := writeText(&output, test.response); err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(output.String(), "\n")
			want := strings.Index(lines[0], test.header)
			for _, line := range lines[1 : 1+len(titles)] {
				if got := ansi.StringWidth(line[:strings.LastIndex(line, test.cell)]); got != want {
					t.Errorf("%s starts at cell %d, want %d:\n%s", test.header, got, want, output.String())
				}
			}
		})
	}
}

func TestFormatsContainNoRawTerminalEscapes(t *testing.T) {
	session := &model.Session{ID: "unsafe-session", Agent: model.AgentClaude, Events: []model.Event{{Kind: model.EventUser, Text: "before\x1b[31mred\x1b[0m\nafter"}}}
	registry := &fakeRegistry{sessions: []*model.Session{session}}
	for _, format := range []string{"json", "text"} {
		t.Run(format, func(t *testing.T) {
			var output bytes.Buffer
			if err := Execute(context.Background(), []string{"show", "unsafe-session", "--format", format}, &output, io.Discard, func(context.Context, Options) (Registry, error) { return registry, nil }); err != nil {
				t.Fatal(err)
			}
			if bytes.ContainsRune(output.Bytes(), '\x1b') {
				t.Fatalf("%s output contains a raw escape: %q", format, output.Bytes())
			}
		})
	}
}

func TestHumanTokensMovesToTheNextUnitWhenRoundingReachesOneThousand(t *testing.T) {
	for value, want := range map[int64]string{
		999:         "999",
		999_499:     "999k",
		999_500:     "1.0M",
		999_949_999: "999.9M",
		999_950_000: "1.0B",
	} {
		if got := humanTokens(value); got != want {
			t.Fatalf("humanTokens(%d) = %q, want %q", value, got, want)
		}
	}
}

func goldenRegistry(db string) *source.Registry {
	cacheRead := 0.0005
	calculator := cost.NewCalculator(cost.Table{
		"claude-opus-4-8":          {Input: 0.001, Output: 0.002, CacheRead: &cacheRead},
		"gpt-5.6":                  {Input: 0.002, Output: 0.003, CacheRead: &cacheRead},
		"gpt-6.1-sol":              {Input: 0.002, Output: 0.003, CacheRead: &cacheRead},
		"gemini/gemini-4-hydrogen": {Input: 0.0015, Output: 0.0075, CacheRead: &cacheRead},
	})
	corpus := filepath.Join("testdata", "corpus")
	return source.NewRegistry([]source.Source{
		claude.NewSource(claude.NewParser(calculator), []string{filepath.Join(corpus, "claude")}),
		codex.NewSource(calculator, "gpt-5.6", []string{filepath.Join(corpus, "codex")}),
		agy.NewSource(calculator, []string{filepath.Join(corpus, "agy", "brain")}),
		freehand.NewSource(calculator, []string{filepath.Join(corpus, "freehand", "sessions")}),
		pi.NewSource(calculator, []string{filepath.Join(corpus, "pi", "sessions")}, ""),
		opencode.NewSource(calculator, []string{db}),
	}, source.Options{Workers: 1})
}

func goldenOpenCode(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile(filepath.Join("testdata", "corpus", "opencode.sql"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sqlite3.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(string(script)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}
