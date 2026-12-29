package pi

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

type message struct {
	Role          string          `json:"role"`
	Timestamp     int64           `json:"timestamp"`
	Content       json.RawMessage `json:"content"`
	Sections      json.RawMessage `json:"sections"`
	Model         string          `json:"model"`
	ResponseModel string          `json:"responseModel"`
	ResponseID    string          `json:"responseId"`
	Usage         json.RawMessage `json:"usage"`
	StopReason    string          `json:"stopReason"`
	ErrorMessage  string          `json:"errorMessage"`

	ToolName    string          `json:"toolName"`
	ToolCallID  string          `json:"toolCallId"`
	Details     json.RawMessage `json:"details"`
	NestedCalls json.RawMessage `json:"nestedCalls"`
	IsError     bool            `json:"isError"`
	DurationMS  *int64          `json:"durationMs"`

	Command   string `json:"command"`
	Output    string `json:"output"`
	ExitCode  *int   `json:"exitCode"`
	Cancelled bool   `json:"cancelled"`
	Excluded  bool   `json:"excludeFromContext"`
}

func (m message) time() time.Time {
	stamp := time.UnixMilli(m.Timestamp).UTC()
	if m.Timestamp <= 0 || stamp.Year() > 9999 {
		return time.Time{}
	}
	return stamp
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func blocks(raw json.RawMessage) []block {
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var value string
		if jsonl.Unmarshal(raw, &value) == nil {
			return []block{{Type: "text", Text: value}}
		}
		return nil
	}
	var result []block
	if jsonl.Unmarshal(raw, &result) != nil {
		return nil
	}
	return result
}

func text(raw json.RawMessage) string {
	var lines []string
	for _, b := range blocks(raw) {
		if b.Type == "text" && b.Text != "" {
			lines = append(lines, b.Text)
		}
	}
	return strings.Join(lines, "\n")
}

var skillBlock = regexp.MustCompile(`(?s)^<skill name="([^"]+)" location="[^"]+">\n.*?\n</skill>(?:\n\n(.+))?$`)

func userText(raw json.RawMessage) string {
	s := text(raw)
	if m := skillBlock.FindStringSubmatch(s); m != nil {
		s = strings.TrimSpace("/skill:" + m[1] + " " + m[2])
	}
	return model.CleanMessageText(s)
}

func (m message) systemText() string {
	lines := []string{text(m.Content)}
	// Pi often leaves content empty and puts the prompt in ordered sections.
	d := json.NewDecoder(bytes.NewReader(m.Sections))
	if token, _ := d.Token(); token == json.Delim('{') {
		for d.More() {
			if _, err := d.Token(); err != nil {
				break
			}
			var section string
			if d.Decode(&section) == nil && section != "" {
				lines = append(lines, section)
			}
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n\n"))
}

func (p *parser) harness(value string) {
	if clean := model.CleanMessageText(value); clean != "" {
		p.emit(model.Event{Kind: model.EventUser, Harness: true, Text: clean})
	}
}

func (p *parser) message(m message, position int64) {
	switch m.Role {
	case "user":
		p.Messages++
		if !p.detail && p.firstPrompt != "" {
			return
		}
		value := userText(m.Content)
		if p.firstPrompt == "" {
			p.firstPrompt = model.CleanTitle(value)
			if p.Title == "" {
				p.Title = p.firstPrompt
			}
		}
		p.emit(model.Event{Kind: model.EventUser, Text: value})
	case "system":
		if p.detail {
			p.harness(m.systemText())
		}
	case "custom", "hookMessage":
		if p.detail {
			p.harness(text(m.Content))
		}
	case "bashExecution":
		p.Messages++
		if !p.detail {
			return
		}
		prefix, status := "!", ""
		if m.Excluded {
			prefix = "!!"
		}
		if m.Cancelled {
			status = "\nCancelled"
		} else if m.ExitCode != nil {
			status = fmt.Sprintf("\nExit %d", *m.ExitCode)
		}
		p.harness(prefix + m.Command + "\n" + m.Output + status)
	case "assistant":
		p.assistant(m)
	case "toolResult":
		if p.detail {
			p.result(m)
		}
		if m.ToolName == "subagent" {
			before := p.billed
			p.children(m, position)
			if p.billed > before {
				return
			}
		}
		p.bill(m.Usage, m.Model, "", true, len(p.Events), m.ToolName+" usage")

	}
}

func (p *parser) assistant(m message) {
	name := cmp.Or(m.ResponseModel, m.Model)
	p.selected = cmp.Or(m.Model, name, p.selected)
	first := len(p.Events)
	for _, b := range blocks(m.Content) {
		switch b.Type {
		case "thinking":
			if p.detail && b.Thinking != "" {
				p.emit(model.Event{Kind: model.EventThinking, Model: name, Text: model.ElideEncrypted(b.Thinking)})
			}
		case "text":
			if b.Text != "" {
				p.Messages++
				if p.detail {
					p.emit(model.Event{Kind: model.EventAssistantText, Model: name, Text: model.CleanMessageText(b.Text)})
				}
			}
		case "toolCall":
			p.ToolCalls++
			if !p.detail {
				continue
			}
			if b.ID != "" {
				if p.pending == nil {
					p.pending = make(map[string]int)
				}
				p.pending[b.ID] = len(p.Events)
			}
			input, detail := b.tool()
			p.emit(model.Event{Kind: model.EventToolCall, Model: name, CallID: b.ID, ToolName: b.Name, ToolInput: input, Detail: detail})
		}
	}
	p.bill(m.Usage, name, m.ResponseID, false, first, "Model call")
	if m.StopReason == "error" || m.StopReason == "aborted" {
		reason := "Aborted"
		if m.StopReason == "error" {
			p.HasError = true
			reason = "API error"
		}
		if m.ErrorMessage != "" {
			reason += ": " + model.ElideEncrypted(m.ErrorMessage)
		}
		p.emit(model.Event{Kind: model.EventSystem, Model: name, Text: reason})
	}
}

func (b block) tool() (string, *model.ToolDetail) {
	var args struct {
		Command string `json:"command"`
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if jsonl.Unmarshal(b.Arguments, &args) == nil {
		if b.Name == "bash" && args.Command != "" {
			cmd := model.ElideEncrypted(args.Command)
			return cmd, &model.ToolDetail{Input: cmd}
		}
		if b.Name == "write" && args.Path != "" {
			path := model.ElideEncrypted(args.Path)
			return path, &model.ToolDetail{Input: path, Diff: sourceinternal.ReplacementDiff("", args.Content)}
		}
	}
	input := model.ElideEncrypted(string(b.Arguments))
	header := input
	if (b.Name == "read" || b.Name == "edit") && args.Path != "" {
		header = model.ElideEncrypted(args.Path)
	}
	return header, &model.ToolDetail{Input: sourceinternal.PrettyToolInput(input)}
}

var bashExit = regexp.MustCompile(`(?:^|\n\n)Command exited with code ([0-9]+)$`)

func (m message) resultSummary(output string) string {
	if !m.IsError {
		return "Completed"
	}
	if m.ToolName == "bash" {
		if match := bashExit.FindStringSubmatch(output); match != nil {
			return "Exit " + match[1]
		}
		if output == "Command aborted" || strings.HasSuffix(output, "\n\nCommand aborted") {
			return "Aborted"
		}
	}
	return "Tool error"
}

func (p *parser) result(m message) {
	output := model.ElideEncrypted(text(m.Content))
	e := model.Event{Kind: model.EventToolResult, ToolName: m.ToolName, CallID: m.ToolCallID, Text: m.resultSummary(output)}
	output = m.withNestedCalls(output)
	if i, ok := p.pending[m.ToolCallID]; ok && p.Events[i].ToolName == m.ToolName {
		delete(p.pending, m.ToolCallID)
		call := &p.Events[i]
		e.Duration = model.ToolDuration(call.Timestamp, p.stamp)
		if ms := m.DurationMS; ms != nil && *ms >= 0 && *ms <= math.MaxInt64/int64(time.Millisecond) {
			e.Duration = time.Duration(*ms) * time.Millisecond
		}
		call.ResultSummary, call.Duration = e.Text, e.Duration
		call.Detail.Output = output
		if m.ToolName == "edit" {
			var details struct {
				Patch string `json:"patch"`
			}
			if jsonl.Unmarshal(m.Details, &details) == nil {
				call.Detail.Diff = model.ElideEncrypted(details.Patch)
			}
		}
	} else {
		e.Detail = &model.ToolDetail{Output: output}
	}
	p.emit(e)
}

func (m message) withNestedCalls(output string) string {
	var nested struct {
		Calls []struct {
			Name           string          `json:"name"`
			Arguments      json.RawMessage `json:"arguments"`
			ArgumentsBytes int64           `json:"argumentsBytes"`
			Status         string          `json:"status"`
			Error          string          `json:"error"`
		} `json:"calls"`
	}
	if len(m.NestedCalls) == 0 || jsonl.Unmarshal(m.NestedCalls, &nested) != nil {
		return output
	}
	var calls strings.Builder
	for _, c := range nested.Calls {
		if output != "" || calls.Len() > 0 {
			calls.WriteString("\n\n")
		}
		fmt.Fprintf(&calls, "%s (%s)", c.Name, c.Status)
		if len(c.Arguments) > 0 {
			calls.WriteString("\n" + sourceinternal.PrettyToolInput(string(c.Arguments)))
		} else if c.ArgumentsBytes > 0 {
			fmt.Fprintf(&calls, "\nArguments omitted (%d bytes)", c.ArgumentsBytes)
		}
		if c.Error != "" {
			calls.WriteString("\n" + c.Error)
		}
	}
	return output + model.ElideEncrypted(calls.String())
}
