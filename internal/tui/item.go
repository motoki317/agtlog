package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

type itemView struct {
	viewState
	event          model.Event
	agent          model.AgentKind
	path           []string
	focusKey       string
	width          int
	height         int
	styles         styles
	now            time.Time
	ctx            context.Context
	generation     uint64
	rawLines       []detailLine
	rawLoading     bool
	rawUnavailable string
	rendered       []renderedRow
}

func newItemView(event model.Event, agent model.AgentKind, path []string, width, height int, styles styles, now time.Time) *itemView {
	item := &itemView{
		viewState: viewState{scroll: scroll{passive: true}},
		event:     event, agent: agent, path: path, styles: styles, now: now, ctx: context.Background(),
	}
	item.resize(width, height)
	return item
}

func (i itemView) clone() detailScreen { return &i }

func (i *itemView) resize(width, height int) {
	i.width, i.height = max(1, width), max(1, height)
	i.rebuild()
}

func (i *itemView) setNow(now time.Time) {
	i.now = now
	i.rebuild()
}

func (i *itemView) update(msg tea.Msg) tea.Cmd {
	if loaded, ok := msg.(rawRecordLoadedMsg); ok && loaded.generation == i.generation {
		i.rawLoading = false
		i.rawLines = rawDetailLines(loaded.safeLines, i.agent)
		i.rawUnavailable = rawUnavailableMessage(loaded.err)
		i.rebuild()
	}
	return nil
}

func (i *itemView) requestRaw() tea.Cmd {
	if !validRecordRef(i.event.RecordRef) || i.rawLoading {
		return nil
	}
	i.rawLoading = true
	i.rebuild()
	return loadRawRecord(i.ctx, i.event.RecordRef, i.generation)
}

func (i *itemView) rebuild() {
	i.rendered = layoutLines(i.lines(), contentWidth(i.width))
	i.bound(len(i.rendered), i.height-2)
}

func (i *itemView) frame() frame {
	st := i.styles
	return frame{
		width: i.width, height: i.height, styles: st, view: &i.viewState, back: true,
		tabs: controlRow{st.heading(model.TerminalLine(itemLabel(i.event, i.agent), 96))}, path: i.path,
		line: func(index int) panelLine { return st.line(i.rendered[index], contentWidth(i.width)) },
	}.fit()
}

func (i *itemView) lines() []detailLine {
	content := itemEventLines(i.event, i.agent)
	lines := appendItemLinesSection(nil, "Event", itemMetadataLines(i.event, i.now), i.agent)
	lines = appendItemLinesSection(lines, "Request", itemRequestLines(i.event, i.agent), i.agent)
	if i.event.Kind == model.EventToolCall {
		if len(content) > 0 && len(lines) > 0 {
			lines = append(lines, detailLine{agent: i.agent})
		}
		lines = append(lines, content...)
	} else {
		lines = appendItemLinesSection(lines, itemContentTitle(i.event), content, i.agent)
	}
	if !validRecordRef(i.event.RecordRef) {
		return lines
	}
	raw := i.rawLines
	switch {
	case i.rawUnavailable != "":
		raw = itemTextLines(i.rawUnavailable, detailRow, i.agent)
	case i.rawLoading && raw == nil:
		raw = itemTextLines("loading raw…", detailRow, i.agent)
	case len(raw) == 0:
		raw = []detailLine{{agent: i.agent}}
	}
	return appendItemLinesSection(lines, "Raw", raw, i.agent)
}

func itemMetadataLines(event model.Event, now time.Time) []detailLine {
	fields := []field{
		{label: "kind", value: string(event.Kind)},
		{label: "model", value: event.Model},
		{label: "tool", value: event.ToolName},
		{label: "call-id", value: event.CallID},
		{label: "agent-id", value: event.AgentID},
	}
	if event.Duration > 0 {
		fields = append(fields, field{label: "duration", value: formatDuration(event.Duration)})
	}
	if !event.Timestamp.IsZero() {
		fields = append(fields,
			field{label: "absolute time", value: formatDetailTime(event.Timestamp, true)},
			field{label: "relative time", value: formatAge(now, event.Timestamp)},
		)
	}
	fields = append(fields,
		field{label: "trigger", value: event.CompactTrigger},
		field{label: "context", value: contextChange(event)},
	)
	return fieldLines(fields)
}

func itemRequestLines(event model.Event, agent model.AgentKind) []detailLine {
	if event.Usage == nil {
		return nil
	}
	tokenLine := "tokens  " + formatTokenFlow(*event.Usage)
	if event.Usage.TotalTokens() > 0 {
		tokenLine += " · ctx " + humanTokens(event.Usage.TotalTokens())
	}
	lines := []detailLine{{text: model.TerminalText(tokenLine), role: detailRow, agent: agent}}
	if event.PricingModel != "" {
		lines = append(lines, detailLine{
			text: model.TerminalText(fmt.Sprintf("rate  priced as %s — no published rate for %s",
				displayModelName(event.PricingModel), displayModelName(event.Model))),
			role: detailRow, agent: agent,
		})
	}
	if !event.Priced || !validCostBreakdown(event.Cost) {
		return append(lines, detailLine{
			text: model.TerminalText("price unavailable for " + displayModelName(event.Model)),
			role: detailRow, agent: agent,
		})
	}
	groups, termsWidth := formatCostRateGroups(costRateGroups(event.Cost))
	for _, group := range groups {
		if group.terms == "" {
			continue
		}
		lines = append(lines, detailLine{
			text: model.TerminalText(fmt.Sprintf("  %-12s %-*s = %s",
				group.label, termsWidth, group.terms, formatPreciseCost(group.buckets.Cost(), event.CostEstimated))),
			role: detailRow, agent: agent,
		})
	}
	lines = append(lines, detailLine{
		text: model.TerminalText(fmt.Sprintf("  %-12s %-*s = %s",
			"total", termsWidth, "", formatPreciseCost(event.Cost.Total(), event.CostEstimated))),
		role: detailRow, agent: agent,
	})
	return lines
}

func formatPreciseCost(usd float64, estimated bool) string {
	prefix := "$"
	if estimated {
		prefix = "~$"
	}
	if math.IsInf(usd, 1) {
		return prefix + "∞"
	}
	usd = normalizedUSD(usd)
	text := strconv.FormatFloat(usd, 'f', 9, 64)
	text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	if usd > 0 && text == "0" {
		text = strconv.FormatFloat(usd, 'f', -1, 64)
	}
	if dot := strings.IndexByte(text, '.'); dot < 0 {
		text += ".00"
	} else if decimals := len(text) - dot - 1; decimals < 2 {
		text += strings.Repeat("0", 2-decimals)
	}
	return prefix + text
}

type rawRecordLoadedMsg struct {
	generation uint64
	safeLines  []string
	err        error
}

func loadRawRecord(ctx context.Context, ref model.RecordRef, generation uint64) tea.Cmd {
	return func() tea.Msg {
		record, err := source.ReadRecord(ctx, ref)
		var safeLines []string
		if err == nil {
			safeLines = terminalSafePrettyRawRecordLines(record)
		}
		return rawRecordLoadedMsg{generation: generation, safeLines: safeLines, err: err}
	}
}

func validRecordRef(ref model.RecordRef) bool {
	return ref.Path != "" && ref.Offset >= 0 && ref.Length > 0
}

func rawUnavailableMessage(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, source.ErrRecordChanged) {
		return "raw unavailable: source changed"
	}
	return "raw unavailable: read failed"
}

// terminalSafeRawRecord doubles a backslash that would read as one of its own
// escapes. Valid JSON needs none of this, because it holds a backslash only in an
// escape, and the doubled one would be a different value.
func terminalSafeRawRecord(raw []byte, validJSON bool) string {
	var safe strings.Builder
	safe.Grow(len(raw))
	for len(raw) > 0 {
		if raw[0] < utf8.RuneSelf {
			if raw[0] == '\\' && !validJSON {
				run := 1
				for run < len(raw) && raw[run] == '\\' {
					run++
				}
				if rawRecordEscapeSuffix(raw[run:]) || rawRecordNeedsEscape(raw[run:]) {
					for range run {
						safe.WriteString(`\\`)
					}
				} else {
					safe.Write(raw[:run])
				}
				raw = raw[run:]
				continue
			}
			char := raw[0]
			raw = raw[1:]
			switch char {
			case '\n':
				safe.WriteString(`\n`)
			case '\r':
				safe.WriteString(`\r`)
			case '\t':
				safe.WriteString(`\t`)
			default:
				if char < ' ' || char == 0x7f {
					fmt.Fprintf(&safe, `\x%02x`, char)
				} else {
					safe.WriteByte(char)
				}
			}
			continue
		}
		char, size := utf8.DecodeRune(raw)
		if char == utf8.RuneError && size == 1 {
			fmt.Fprintf(&safe, `\x%02x`, raw[0])
			raw = raw[1:]
			continue
		}
		raw = raw[size:]
		if unicode.IsControl(char) || unicode.In(char, unicode.Cf) {
			if char <= '\uffff' {
				fmt.Fprintf(&safe, `\u%04x`, char)
			} else {
				fmt.Fprintf(&safe, `\U%08x`, char)
			}
			continue
		}
		safe.WriteRune(char)
	}
	return safe.String()
}

func terminalSafePrettyRawRecordLines(raw []byte) []string {
	var indented bytes.Buffer
	if err := json.Indent(&indented, raw, "", "  "); err != nil {
		return []string{terminalSafeRawRecord(raw, false)}
	}
	lines := bytes.Split(indented.Bytes(), []byte{'\n'})
	safe := make([]string, len(lines))
	for index, line := range lines {
		safe[index] = terminalSafeRawRecord(line, true)
	}
	return safe
}

func rawDetailLines(lines []string, agent model.AgentKind) []detailLine {
	result := make([]detailLine, len(lines))
	for index, line := range lines {
		result[index] = detailLine{text: line, role: detailRow, agent: agent}
	}
	return result
}

func rawRecordEscapeSuffix(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	switch raw[0] {
	case 'n', 'r', 't':
		return true
	case 'x':
		return hasLowerHexPrefix(raw[1:], 2)
	case 'u':
		return hasLowerHexPrefix(raw[1:], 4)
	case 'U':
		return hasLowerHexPrefix(raw[1:], 8)
	default:
		return false
	}
}

func rawRecordNeedsEscape(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	if raw[0] < utf8.RuneSelf {
		return raw[0] < ' ' || raw[0] == 0x7f
	}
	char, size := utf8.DecodeRune(raw)
	return char == utf8.RuneError && size == 1 || unicode.IsControl(char) || unicode.In(char, unicode.Cf)
}

func hasLowerHexPrefix(text []byte, size int) bool {
	if len(text) < size {
		return false
	}
	for _, char := range text[:size] {
		isDigit := '0' <= char && char <= '9'
		isLowerHex := 'a' <= char && char <= 'f'
		if !isDigit && !isLowerHex {
			return false
		}
	}
	return true
}

func itemEventLines(event model.Event, agent model.AgentKind) []detailLine {
	if event.Kind != model.EventToolCall {
		role := detailSecondary
		switch event.Kind {
		case model.EventUser:
			role = detailUserPrompt
			if event.Harness {
				role = detailSystemPrompt
			}
		case model.EventAssistantText:
			role = detailRow
		case model.EventSystem, model.EventCompact, model.EventUsage:
			role = detailSystemPrompt
		}
		return itemTextLines(event.Text, role, agent)
	}

	input, diff, output := event.ToolInput, "", event.ResultSummary
	if event.Detail != nil {
		if event.Detail.Input != "" {
			input = event.Detail.Input
		}
		diff = event.Detail.Diff
		if event.Detail.Output != "" {
			output = event.Detail.Output
		}
	}
	var lines []detailLine
	lines = appendItemSection(lines, "Input", input, detailRow, agent)
	if diff != "" {
		if len(lines) > 0 {
			lines = append(lines, detailLine{text: "", role: detailRow, agent: agent})
		}
		lines = append(lines, detailLine{text: "Diff", role: detailHeader, agent: agent})
		for _, text := range strings.Split(diff, "\n") {
			plain := model.TerminalText(text)
			role := detailDiffContext
			if strings.HasPrefix(plain, "+") {
				role = detailDiffAdd
			} else if strings.HasPrefix(plain, "-") {
				role = detailDiffRemove
			}
			lines = append(lines, detailLine{text: plain, role: role, agent: agent})
		}
	}
	lines = appendItemSection(lines, "Output", output, detailRow, agent)
	if event.ResultSummary != "" && event.Detail != nil && event.Detail.Output != "" {
		lines = appendItemSection(lines, "Result summary", event.ResultSummary, detailRow, agent)
	}
	return lines
}

func appendItemSection(lines []detailLine, title, text string, role detailRole, agent model.AgentKind) []detailLine {
	if text == "" {
		return lines
	}
	return appendItemLinesSection(lines, title, itemTextLines(text, role, agent), agent)
}

func appendItemLinesSection(lines []detailLine, title string, content []detailLine, agent model.AgentKind) []detailLine {
	if title == "" || len(content) == 0 {
		return lines
	}
	if len(lines) > 0 {
		lines = append(lines, detailLine{text: "", role: detailRow, agent: agent})
	}
	lines = append(lines, detailLine{text: title, role: detailHeader, agent: agent})
	return append(lines, content...)
}

func itemContentTitle(event model.Event) string {
	switch event.Kind {
	case model.EventUser:
		if event.Harness {
			return "Harness"
		}
		return "Prompt"
	case model.EventAssistantText:
		return "Message"
	case model.EventThinking:
		return "Thinking"
	case model.EventAdvisor:
		return "Advisor"
	case model.EventSystem:
		return "System"
	case model.EventCompact:
		return "Compact"
	case model.EventUsage:
		return "Usage"
	default:
		return ""
	}
}

func itemTextLines(text string, role detailRole, agent model.AgentKind) []detailLine {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	result := make([]detailLine, len(lines))
	for index, line := range lines {
		result[index] = detailLine{text: model.TerminalText(line), role: role, agent: agent}
	}
	return result
}

func itemLabel(event model.Event, agent model.AgentKind) string {
	switch event.Kind {
	case model.EventToolCall:
		return toolDisplayName(event.ToolName)
	case model.EventUser:
		if event.Harness {
			return "Harness"
		}
		return "User"
	case model.EventAssistantText:
		if agent != "" {
			return model.TerminalLine(string(agent), 32) + " message"
		}
		return "Assistant"
	case model.EventThinking:
		return "Thinking"
	case model.EventAdvisor:
		return "Advisor"
	case model.EventCompact:
		return "Compact"
	case model.EventSystem:
		return "System"
	case model.EventUsage:
		return "Usage"
	default:
		return "Item"
	}
}
