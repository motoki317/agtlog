package tui

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/agents"
	"github.com/motoki317/agtlog/internal/model"
)

func TestResolveThemeUsesFlagBeforeEnvironment(t *testing.T) {
	t.Setenv("AGTLOG_THEME", "nord")
	unsetEnv(t, "NO_COLOR")

	theme, err := ResolveTheme("dracula")
	if err != nil {
		t.Fatal(err)
	}
	if theme.Name != "dracula" {
		t.Fatalf("ResolveTheme() = %q, want dracula", theme.Name)
	}
}

func TestResolveThemeUsesEnvironmentBeforeDefault(t *testing.T) {
	t.Setenv("AGTLOG_THEME", "nord")
	unsetEnv(t, "NO_COLOR")

	theme, err := ResolveTheme("")
	if err != nil {
		t.Fatal(err)
	}
	if theme.Name != "nord" {
		t.Fatalf("ResolveTheme() = %q, want nord", theme.Name)
	}
}

func TestResolveThemeFallsBackToDefault(t *testing.T) {
	unsetEnv(t, "AGTLOG_THEME")
	unsetEnv(t, "NO_COLOR")

	theme, err := ResolveTheme("")
	if err != nil {
		t.Fatal(err)
	}
	if theme.Name != "default" {
		t.Fatalf("ResolveTheme() = %q, want default", theme.Name)
	}
}

func TestResolveThemeForcesMonoWhenNoColorIsSet(t *testing.T) {
	t.Setenv("AGTLOG_THEME", "nord")
	t.Setenv("NO_COLOR", "1")

	theme, err := ResolveTheme("dracula")
	if err != nil {
		t.Fatal(err)
	}
	if theme.Name != "mono" {
		t.Fatalf("ResolveTheme() = %q, want mono", theme.Name)
	}
}

func TestResolveThemeIgnoresEmptyNoColor(t *testing.T) {
	unsetEnv(t, "AGTLOG_THEME")
	t.Setenv("NO_COLOR", "")

	theme, err := ResolveTheme("nord")
	if err != nil {
		t.Fatal(err)
	}
	if theme.Name != "nord" {
		t.Fatalf("ResolveTheme() = %q, want nord because an empty NO_COLOR does not disable color", theme.Name)
	}
}

func TestResolveThemeRejectsUnknownName(t *testing.T) {
	unsetEnv(t, "NO_COLOR")

	_, err := ResolveTheme("solarized")
	if err == nil || !strings.Contains(err.Error(), "default, nord, dracula") {
		t.Fatalf("ResolveTheme() error = %v, want valid theme names", err)
	}
}

func TestBuiltInThemesDefineSemanticPalettes(t *testing.T) {
	unsetEnv(t, "NO_COLOR")
	tests := []struct {
		name, claude, codex, warning, muted, estimated, diffAdd, diffRemove, selectedFg, selectedBg, background, userBg, systemBg string
	}{
		{name: "default", claude: "#D19A66", codex: "#61AFEF", warning: "#E06C75", muted: "#8A94A6", estimated: "#8A94A6", diffAdd: "#98C379", diffRemove: "#E06C75", selectedFg: "#FFFFFF", selectedBg: "#3E4451", background: "#1E222A", userBg: "#262B33", systemBg: "#2B2A26"},
		{name: "nord", claude: "#88C0D0", codex: "#81A1C1", warning: "#BF616A", muted: "#8590A8", estimated: "#8590A8", diffAdd: "#A3BE8C", diffRemove: "#BF616A", selectedFg: "#ECEFF4", selectedBg: "#4C566A", background: "#2E3440", userBg: "#353C4A", systemBg: "#3B4252"},
		{name: "dracula", claude: "#BD93F9", codex: "#8BE9FD", warning: "#FF5555", muted: "#7A85B8", estimated: "#7A85B8", diffAdd: "#7FB894", diffRemove: "#E86A6A", selectedFg: "#F8F8F2", selectedBg: "#44475A", background: "#282A36", userBg: "#2E3040", systemBg: "#343646"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			theme, err := ResolveTheme(test.name)
			if err != nil {
				t.Fatal(err)
			}
			if theme.AgentColors[model.AgentClaude] != test.claude || theme.AgentColors[model.AgentCodex] != test.codex || theme.Warning != test.warning || theme.Background != test.background {
				t.Fatalf("ResolveTheme(%q) = %#v", test.name, theme)
			}
			definitions := agents.All()
			if len(theme.AgentColors) != len(definitions) {
				t.Fatalf("%s agent colors differ from table: %v", test.name, theme.AgentColors)
			}
			seen := make(map[string]bool)
			for _, definition := range definitions {
				color := theme.AgentColors[definition.Kind]
				if color == "" || seen[color] {
					t.Fatalf("%s lacks a distinct color for %s", test.name, definition.Kind)
				}
				seen[color] = true
			}
			if theme.DiffAdd != test.diffAdd || theme.DiffRemove != test.diffRemove {
				t.Fatalf("ResolveTheme(%q) diff colors = %q/%q, want %q/%q", test.name, theme.DiffAdd, theme.DiffRemove, test.diffAdd, test.diffRemove)
			}
			if theme.Muted != test.muted || theme.Estimated != test.estimated {
				t.Fatalf("ResolveTheme(%q) dim colors = %q/%q, want %q/%q", test.name, theme.Muted, theme.Estimated, test.muted, test.estimated)
			}
			if theme.SelectedFg != test.selectedFg || theme.SelectedBg != test.selectedBg {
				t.Fatalf("ResolveTheme(%q) selection colors = %q/%q, want %q/%q", test.name, theme.SelectedFg, theme.SelectedBg, test.selectedFg, test.selectedBg)
			}
			if theme.UserBg != test.userBg || theme.SystemBg != test.systemBg {
				t.Fatalf("ResolveTheme(%q) prompt backgrounds = %q/%q, want %q/%q", test.name, theme.UserBg, theme.SystemBg, test.userBg, test.systemBg)
			}
			if theme.UserBg == theme.SystemBg || theme.UserBg == theme.Background || theme.SystemBg == theme.Background || theme.UserBg == theme.SelectedBg || theme.SystemBg == theme.SelectedBg {
				t.Fatalf("ResolveTheme(%q) prompt backgrounds are not distinct: %#v", test.name, theme)
			}
			for role, color := range map[string]string{
				"border": theme.Border, "title": theme.Title, "header": theme.Header,
				"row": theme.Row, "selected foreground": theme.SelectedFg, "selected background": theme.SelectedBg,
				"muted": theme.Muted, "estimated": theme.Estimated, "accent": theme.Accent, "key hint": theme.KeyHint,
			} {
				if color == "" {
					t.Errorf("%s theme has empty %s role", test.name, role)
				}
			}
		})
	}
}

func TestUIGlyphsHaveStableDisplayWidths(t *testing.T) {
	glyphs := map[string]int{
		glyphSubagent: 1, glyphCollapsed: 1, glyphExpanded: 1,
		glyphTool: 1, glyphSecondary: 1,
		"›": 1, "‹": 1, "×": 1, "↻": 1, "←": 1, "→": 1, "↑": 1, "↓": 1, "·": 1, "≈": 1, "−": 1,
		"—": 1, "…": 1, "∞": 1, "█": 1, "▏": 1, "─": 1, "│": 1, "├": 1, "└": 1,
	}
	border := widthSafeBorder(lipgloss.RoundedBorder())
	for _, glyph := range []string{border.Top, border.Bottom, border.Left, border.Right, border.TopLeft, border.TopRight, border.BottomLeft, border.BottomRight} {
		glyphs[glyph] = 1
	}
	for glyph, want := range glyphs {
		if got := ansi.StringWidth(glyph); got != want {
			t.Errorf("ansi.StringWidth(%q) = %d, want %d", glyph, got, want)
		}
	}
}

func TestSortedHeaderKeepsItsArrow(t *testing.T) {
	for _, tc := range []struct {
		column listColumn
		want   string
	}{
		{listColumn{kind: columnAgent, title: "AGENT", width: 1}, "↑"},
		{listColumn{kind: columnTitle, title: "TITLE", width: 12}, "TITLE↑      "},
	} {
		if got := tc.column.sortTitle(sortState{kind: tc.column.kind}); got != tc.want {
			t.Errorf("sorted header = %q, want %q", got, tc.want)
		}
	}
}

func TestColorThemeStylesUsePaletteBackground(t *testing.T) {
	styleSet := newStyles(themes["nord"])
	if got := styleSet.row.GetBackground(); got != lipgloss.Color("#2E3440") {
		t.Fatalf("Nord row background = %v, want #2E3440", got)
	}
}

func TestSecondaryStylesUseColorWithoutFaint(t *testing.T) {
	styleSet := newStyles(themes["default"])
	for name, style := range map[string]lipgloss.Style{
		"muted": styleSet.muted, "estimated": styleSet.estimated, "key hint": styleSet.keyHint,
	} {
		if style.GetFaint() {
			t.Errorf("%s style is faint, want color-only hierarchy", name)
		}
	}
}

func TestDiffStylesUseSemanticPalette(t *testing.T) {
	styleSet := newStyles(themes["default"])
	if got := styleSet.diffAdd.GetForeground(); got != lipgloss.Color("#98C379") {
		t.Fatalf("diff add foreground = %v, want #98C379", got)
	}
	if got := styleSet.diffRemove.GetForeground(); got != lipgloss.Color("#E06C75") {
		t.Fatalf("diff remove foreground = %v, want #E06C75", got)
	}
	if styleSet.diffRemove.GetFaint() {
		t.Fatal("diff remove is faint, want solid red")
	}
}

func TestDiffAddStyleAvoidsBold(t *testing.T) {
	if styleSet := newStyles(themes["default"]); styleSet.diffAdd.GetBold() {
		t.Fatal("diff add style is bold, want color-only emphasis")
	}
}

func TestMonoDiffStylesAvoidColor(t *testing.T) {
	styleSet := newStyles(Theme{Name: "mono"})
	if _, ok := styleSet.diffAdd.GetForeground().(lipgloss.NoColor); !ok {
		t.Fatalf("mono diff add foreground = %#v, want no color", styleSet.diffAdd.GetForeground())
	}
	if _, ok := styleSet.diffRemove.GetForeground().(lipgloss.NoColor); !ok {
		t.Fatalf("mono diff remove foreground = %#v, want no color", styleSet.diffRemove.GetForeground())
	}
	if styleSet.diffAdd.GetBold() || styleSet.diffRemove.GetFaint() {
		t.Fatal("mono diff styles must avoid terminal intensity attributes")
	}
}

func TestMonoProseAndPromptStylesAvoidColor(t *testing.T) {
	styleSet := newStyles(Theme{Name: "mono"})
	for name, style := range map[string]lipgloss.Style{
		"row": styleSet.row, "user prompt": styleSet.userPrompt, "system prompt": styleSet.systemPrompt,
	} {
		if _, ok := style.GetForeground().(lipgloss.NoColor); !ok {
			t.Errorf("mono %s foreground = %#v, want no color", name, style.GetForeground())
		}
		if _, ok := style.GetBackground().(lipgloss.NoColor); !ok {
			t.Errorf("mono %s background = %#v, want no color", name, style.GetBackground())
		}
	}
}

func TestAsciiProfileKeepsSelectedRowsDistinct(t *testing.T) {
	styleSet := stylesFor(themes["default"], colorprofile.Ascii)
	if !styleSet.selected.GetReverse() {
		t.Fatal("ASCII profile selection does not use reverse video")
	}
}

func TestPromptBackgroundsStayDistinctAcrossColorProfiles(t *testing.T) {
	for name := range themes {
		for _, candidate := range []colorprofile.Profile{colorprofile.ANSI, colorprofile.ANSI256, colorprofile.TrueColor} {
			styleSet := stylesFor(themes[name], candidate)
			backgrounds := []string{
				fmt.Sprint(candidate.Convert(styleSet.row.GetBackground())),
				fmt.Sprint(candidate.Convert(styleSet.userPrompt.GetBackground())),
				fmt.Sprint(candidate.Convert(styleSet.systemPrompt.GetBackground())),
				fmt.Sprint(candidate.Convert(styleSet.selected.GetBackground())),
			}
			for left := range backgrounds {
				for right := left + 1; right < len(backgrounds); right++ {
					if backgrounds[left] == backgrounds[right] {
						t.Errorf("%s profile %v backgrounds %d and %d collapse to %q", name, candidate, left, right, backgrounds[left])
					}
				}
			}
		}
	}
}

func TestUnsafeRoundedBorderFallsBackToASCII(t *testing.T) {
	unsafe := lipgloss.RoundedBorder()
	unsafe.Top = "界"
	border := widthSafeBorder(unsafe)
	if border.Top != "-" || border.Left != "|" || border.TopLeft != "+" {
		t.Fatalf("unsafe border fallback = %#v, want ASCII", border)
	}
}

func TestEveryThemeRendersListAndDetailAtNarrowAndWideSizes(t *testing.T) {
	session := &model.Session{
		ID: "lunar", Agent: model.AgentClaude, Project: "observatory", CWD: "/workspace/observatory", Title: "Map lunar craters", Models: []string{"claude-opus-4-8"},
		Events: []model.Event{{Kind: model.EventUser, Text: "Inspect the ridge"}},
	}
	for name := range themes {
		for _, size := range []struct{ width, height int }{{width: 40, height: 12}, {width: 160, height: 40}} {
			t.Run(fmt.Sprintf("%s-%d", name, size.width), func(t *testing.T) {
				m := newModelWithClockAndTheme([]*model.Session{session}, nil, time.Now, themes[name])
				m = send(m, tea.WindowSizeMsg{Width: size.width, Height: size.height})
				for _, view := range []string{m.View().Content, send(m, "enter").View().Content} {
					lines := strings.Split(ansi.Strip(view), "\n")
					if len(lines) != size.height {
						t.Fatalf("rendered height = %d, want %d", len(lines), size.height)
					}
					for lineNumber, line := range lines {
						if got := ansi.StringWidth(line); got > size.width {
							t.Fatalf("line %d width = %d, want <= %d", lineNumber+1, got, size.width)
						}
					}
				}
			})
		}
	}
}

func TestRowsFitTheWidthThatTheRendererUses(t *testing.T) {
	t.Cleanup(func() { cells = ansi.WcWidth })
	session := &model.Session{ID: "lunar", Agent: model.AgentClaude, Title: "👍🏽 👨‍💻 ⚠️ Map the craters", Events: []model.Event{{Kind: model.EventUser, Text: "👨‍💻 ⚠️ Inspect the ridge"}}}
	m := send(NewModel([]*model.Session{session}, nil), tea.WindowSizeMsg{Width: 60, Height: 10})
	for _, method := range []ansi.Method{ansi.WcWidth, ansi.GraphemeWidth} {
		if method == ansi.GraphemeWidth {
			m = send(m, tea.ModeReportMsg{Mode: ansi.ModeUnicodeCore, Value: ansi.ModeReset})
		}
		for _, screen := range []string{view(m), view(send(m, "enter"))} {
			for _, line := range strings.Split(screen, "\n") {
				if got := method.StringWidth(line); got != 60 {
					t.Errorf("method %v: width %d, want 60: %q", method, got, line)
				}
			}
		}
	}
}

func TestTruncate(t *testing.T) {
	t.Cleanup(func() { cells = ansi.WcWidth })
	for _, method := range []ansi.Method{ansi.WcWidth, ansi.GraphemeWidth} {
		cells = method
		for text, want := range map[string]string{
			"route":                           "route",
			"route map":                       "rout…",
			"cafe\u0301 cafe\u0301":           "cafe\u0301…",
			"月面の図":                            "月面…",
			"\x1b[1mroute map\x1b[m":          "\x1b[1mrout…\x1b[m",
			"\x1b[1mcafe\u0301 e\u0301\x1b[m": "\x1b[1mcafe\u0301…\x1b[m",
		} {
			if got := truncate(text, 5, "…"); got != want {
				t.Errorf("method %v: truncate(%q) = %q, want %q", method, text, got, want)
			}
		}
		for _, text := range []string{"1️⃣2️⃣3️⃣4️⃣", "abc👍🏽def", "⚠️⚠️⚠️⚠️⚠️⚠️"} {
			if got := truncate(text, 5, "…"); cells.StringWidth(got) > 5 {
				t.Errorf("method %v: truncate(%q) = %q, wider than 5", method, text, got)
			}
		}
	}
}

func unsetEnv(t *testing.T, name string) {
	t.Helper()
	value, present := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if present {
			_ = os.Setenv(name, value)
		} else {
			_ = os.Unsetenv(name)
		}
	})
}

func TestMonoTerminalKeepsTheFocusVisible(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	m := send(inputModel(20), row(last))
	if view := m.StaticView(); ansi.Strip(view) != view {
		t.Fatal("static output contains terminal attributes")
	}
	m.theme = themes["default"]
	m = send(m, tea.ColorProfileMsg{Profile: colorprofile.Ascii})
	view := m.View().Content
	if !strings.Contains(view, "\x1b[1m") || !strings.Contains(view, "\x1b[7m›") {
		t.Fatalf("missing attributes: %q", view)
	}
	if color := regexp.MustCompile("\x1b\\[[0-9;]*[34][0-9]").FindString(view); color != "" {
		t.Fatalf("unexpected color %q", color)
	}
}
