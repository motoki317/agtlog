package opencode

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

var defaultTitle = regexp.MustCompile(`^(New|Child) session - \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z( \(fork #\d+\))?$`)

type message struct {
	id                   string
	ref                  model.RecordRef
	recovered            *message
	counted              bool
	Role, ParentID, Text string
	Time                 struct{ Created, Completed int64 }
	ModelID, ProviderID  string
	Model                struct{ ID, ProviderID string }
	Cost                 float64
	Tokens               *struct {
		Input, Output, Reasoning, Total int64
		Cache                           struct{ Read, Write int64 }
	}
	Summary, Error                  json.RawMessage
	Reason, Status, Outcome, Finish string
	Content                         []json.RawMessage
	Skill, Name, Command            string
	Exit                            *int
	Output                          struct{ Output string }
	Files                           []attachment
	Agent                           string
}

type attachment struct{ Type, Text, Name, Mime, URI string }

func (f attachment) label() string { return cmp.Or(f.Name, f.URI, f.Mime, "Attachment") }

func (m *message) isSummary() bool { return m.Role == "assistant" && string(m.Summary) == "true" }

func (m *message) request() (model.RequestUsage, bool) {
	aggregate := m.Role == "compaction" || m.isSummary()
	if m.recovered != nil {
		m = m.recovered
	}
	tokens := m.Tokens
	if tokens == nil || tokens.Output < 0 || tokens.Reasoning < 0 {
		return model.RequestUsage{}, false
	}
	u := model.Usage{
		Model: m.ModelID, Aggregate: aggregate,
		InputTokens: tokens.Input, OutputTokens: tokens.Output,
		CacheReadTokens: tokens.Cache.Read, CacheCreation5mTokens: tokens.Cache.Write,
	}
	// Before 1.3.16 output already included reasoning.
	if tokens.Total == 0 || tokens.Total != u.TotalTokens() {
		u.OutputTokens += tokens.Reasoning
	}
	if m.Cost != 0 {
		u.CostUSD = new(m.Cost)
	}
	if !u.Valid() || u.TotalTokens() == 0 && u.CostUSD == nil {
		return model.RequestUsage{}, false
	}
	// Forks change IDs and migration changes completion times. Both keep the
	// creation millisecond, the selected provider/model and all five counters.
	id := sha256.Sum256(fmt.Appendf(nil, "%d %q %q %d %d %d %d %d",
		m.Time.Created, m.ProviderID, m.ModelID,
		tokens.Input, tokens.Output, tokens.Reasoning, tokens.Cache.Read, tokens.Cache.Write))
	r := model.RequestUsage{MessageID: hex.EncodeToString(id[:]), Usage: u}
	if at := timestamp(cmp.Or(m.Time.Completed, m.Time.Created)); !aggregate && !at.IsZero() {
		r.Unix = at.Unix()
	}
	return r, true
}

type content struct {
	Type, Text, ID, CallID, Tool, Name, Filename, Mime string
	Synthetic, Ignored, Auto                           bool
	Time                                               struct{ Start, Created, Ran, Completed int64 }
	State                                              struct{ Metadata struct{ SessionID string } }
}

func (t *transcript) emit(e model.Event) {
	if t.detail {
		t.session.Events = append(t.session.Events, e)
	}
}

func (t *transcript) text(e model.Event, fallback string) {
	e.Text = model.CleanMessageText(e.Text)
	if t.session.Title == "" && e.Kind == model.EventUser && !e.Harness {
		t.session.Title = model.CleanTitle(e.Text)
	}
	if e.Text == "" {
		e.Text = model.CleanMessageText(fallback)
	}
	if e.Text == "" {
		return
	}
	if !e.Harness {
		t.session.Messages++
	}
	t.emit(e)
}

func (t *transcript) begin(m *message) {
	e := model.Event{Timestamp: timestamp(m.Time.Created), RecordRef: m.ref}
	t.session.ObserveTimestamp(e.Timestamp)
	t.session.ObserveTimestamp(timestamp(m.Time.Completed))
	switch m.Role {
	case "user", "synthetic", "skill", "system":
		if name := cmp.Or(m.Name, m.Skill); m.Role == "skill" && name != "" {
			typed := e
			typed.Kind, typed.Text = model.EventUser, "/"+name
			t.text(typed, "")
		}
		e.Kind, e.Harness, e.Text = model.EventUser, m.Role != "user", m.Text
		var file string
		if len(m.Files) > 0 {
			file = m.Files[0].label()
		}
		t.text(e, file)
	case "shell":
		// The person ran this command, not the model.
		t.session.Messages++
		status := m.Status
		if m.Exit != nil {
			status = fmt.Sprintf("Exit %d", *m.Exit)
		}
		e.Kind, e.Harness, e.Text = model.EventUser, true, "!"+m.Command+"\n"+m.Output.Output+"\n"+status
		t.text(e, "")
	case "compaction":
		e.Kind, e.CompactTrigger = model.EventCompact, m.Reason
		var summary string
		if jsonl.Unmarshal(m.Summary, &summary) == nil {
			e.Text = model.ElideEncrypted(summary)
		}
		t.emit(e)
	case "idle":
		if m.Outcome == "interrupted" {
			e.Kind, e.Text = model.EventSystem, "Interrupted"
			t.emit(e)
		}
	case "model-switched", "agent-switched", "location-switched":
		label := strings.TrimSuffix(m.Role, "-switched")
		e.Kind, e.Text = model.EventSystem, model.ElideEncrypted(strings.TrimSpace("Switched "+label+" "+cmp.Or(m.ModelID, m.Agent)))
		t.emit(e)
	}
}

func (t *transcript) part(m *message, p content, data []byte, ref model.RecordRef) {
	e := model.Event{Timestamp: timestamp(cmp.Or(p.Time.Created, p.Time.Start, m.Time.Created)), RecordRef: ref}
	switch m.Role {
	case "user":
		// OpenCode 1.x splits one typed message into text and file parts.
		before := t.session.Messages
		defer func() {
			if m.counted {
				t.session.Messages = before
			}
			m.counted = m.counted || t.session.Messages > before
		}()
		e.Kind, e.Harness = model.EventUser, p.Synthetic
		switch p.Type {
		case "text":
			if !p.Ignored {
				e.Text = p.Text
				t.text(e, "")
			}
		case "file":
			t.text(e, cmp.Or(p.Filename, p.Mime, "Attachment"))
		case "compaction":
			e.Kind, e.CompactTrigger = model.EventCompact, "manual"
			if p.Auto {
				e.CompactTrigger = "auto"
			}
			t.emit(e)
		}
	case "assistant":
		e.Model = m.ModelID
		switch p.Type {
		case "reasoning":
			if p.Text != "" {
				e.Kind, e.Text = model.EventThinking, model.ElideEncrypted(p.Text)
				t.emit(e)
			}
		case "text":
			if m.isSummary() {
				t.summarize(e, p.Text)
				return
			}
			e.Kind, e.Text = model.EventAssistantText, p.Text
			t.text(e, "")
		case "tool":
			t.session.ToolCalls++
			e.CallID, e.ToolName = cmp.Or(p.CallID, p.ID), cmp.Or(p.Tool, p.Name)
			if child := t.children[p.State.Metadata.SessionID]; child != nil && (e.ToolName == "task" || e.ToolName == "subagent") {
				e.Kind, e.Subagent, e.AgentID = model.EventSubagent, child, child.ID
				if !t.detail {
					child.SpawnCallID = e.CallID
				}
				delete(t.children, child.ID)
			}
			if t.detail {
				t.toolPart(e, p, data)
			}
		}
	}
}

// OpenCode 1.x logs a compaction as a user marker and an assistant answer.
func (t *transcript) summarize(e model.Event, text string) {
	text = model.ElideEncrypted(text)
	if i := len(t.session.Events) - 1; i >= 0 {
		for ; i > 0 && t.session.Events[i].Kind == model.EventThinking; i-- {
		}
		if marker := &t.session.Events[i]; marker.Kind == model.EventCompact {
			marker.Text = strings.TrimSpace(marker.Text + "\n" + text)
			return
		}
	}
	e.Kind, e.Text = model.EventCompact, text
	t.emit(e)
}

func (t *transcript) finish(m *message, start int) {
	if m.Role != "assistant" && m.Role != "compaction" {
		return
	}
	if request, ok := m.request(); ok {
		t.session.AppendRequest(request)
		if t.detail {
			t.attribute(m, start, request.Usage)
		}
	}
	kind, text := errorText(m.Error)
	if text != "" || m.Finish == "error" || m.Status == "failed" {
		if kind != "aborted" && kind != "MessageAbortedError" {
			t.session.HasError = true
		}
		t.emit(model.Event{
			Kind: model.EventSystem, Timestamp: timestamp(cmp.Or(m.Time.Completed, m.Time.Created)),
			Text: model.ElideEncrypted(cmp.Or(text, "Model error")), RecordRef: m.ref,
		})
	}
}

func (t *transcript) attribute(m *message, start int, usage model.Usage) {
	text := "Compaction call"
	if !usage.Aggregate {
		text = "Model call"
		for i := start; i < len(t.session.Events); i++ {
			e := &t.session.Events[i]
			switch e.Kind {
			case model.EventAssistantText, model.EventThinking, model.EventToolCall:
				e.Usage = &usage
				return
			}
		}
	}
	if m.recovered != nil {
		m = m.recovered
	}
	t.emit(model.Event{
		Kind: model.EventUsage, Timestamp: timestamp(m.Time.Created), RecordRef: m.ref,
		Model: usage.Model, Usage: &usage, Text: text,
	})
}

func errorText(data json.RawMessage) (string, string) {
	if len(data) == 0 {
		return "", ""
	}
	var err struct {
		Type, Name, Message string
		Data                struct{ Message string }
	}
	if data[0] == '"' {
		_ = jsonl.Unmarshal(data, &err.Message)
	} else {
		_ = jsonl.Unmarshal(data, &err)
	}
	kind, text := cmp.Or(err.Type, err.Name), cmp.Or(err.Message, err.Data.Message)
	if kind != "" && text != "" {
		text = kind + ": " + text
	}
	return kind, cmp.Or(text, kind)
}
