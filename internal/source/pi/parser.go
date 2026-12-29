package pi

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

type parser struct {
	*model.Session
	calculator  cost.Calculator
	detail      bool
	billed      int
	previous    string
	seen        map[string]bool
	selected    string
	firstPrompt string
	pending     map[string]int

	ref   model.RecordRef
	stamp time.Time
	key   string
}

func (p *parser) header(line []byte) error {
	var h struct {
		Type      string          `json:"type"`
		Version   json.RawMessage `json:"version"`
		ID        string          `json:"id"`
		CWD       string          `json:"cwd"`
		Timestamp string          `json:"timestamp"`
	}
	if json.Unmarshal(line, &h) != nil || h.Type != "session" || h.ID == "" {
		return nil
	}
	var version int
	if len(h.Version) == 0 {
		version = 1
	} else if json.Unmarshal(h.Version, &version) != nil || version < 1 || version > 3 {
		return fmt.Errorf("unsupported Pi session version %.64s", h.Version)
	}
	p.ID, p.CWD = h.ID, h.CWD
	if h.CWD != "" {
		p.Project = filepath.Base(h.CWD)
	}
	stamp, _ := time.Parse(time.RFC3339Nano, h.Timestamp)
	p.ObserveTimestamp(stamp)
	if p.detail && version >= 2 {
		p.seen = make(map[string]bool)
	}
	return nil
}

type entry struct {
	Type        string          `json:"type"`
	ID          string          `json:"id"`
	ParentID    *string         `json:"parentId"`
	Timestamp   string          `json:"timestamp"`
	Name        string          `json:"name"`
	ModelID     string          `json:"modelId"`
	Message     message         `json:"message"`
	Content     json.RawMessage `json:"content"`
	TargetID    string          `json:"targetId"`
	Replacement *struct {
		Content json.RawMessage `json:"content"`
	} `json:"replacement"`
	Summary      string          `json:"summary"`
	FromHook     bool            `json:"fromHook"`
	TokensBefore int64           `json:"tokensBefore"`
	Usage        json.RawMessage `json:"usage"`
	Model        string          `json:"model"`
	Kind         string          `json:"kind"`
	Note         string          `json:"note"`
}

func (p *parser) entry(line []byte, offset int64) {
	var e entry
	if p.seen != nil {
		// Only an explicit null restarts at the root. A missing link is not a rewind.
		e.ParentID = new(p.previous)
	}
	if jsonl.Unmarshal(line, &e) != nil || e.Type == "" {
		return
	}
	p.stamp, _ = time.Parse(time.RFC3339Nano, e.Timestamp)
	if p.stamp.IsZero() {
		p.stamp = e.Message.time()
	}
	p.ObserveTimestamp(p.stamp)
	p.ref.Offset = offset
	if p.detail {
		p.ref = jsonl.RecordRef(p.Path, offset, line)
		p.branch(e.ID, e.ParentID)
	}
	// A fork keeps the ID and timestamp but can reconnect parents and move labels.
	p.key = ""
	if e.ID != "" && e.Timestamp != "" {
		p.key = e.ID + "\x00" + e.Timestamp
	}
	switch e.Type {
	case "session_info":
		p.Title = cmp.Or(model.CleanTitle(model.ElideEncrypted(e.Name)), p.firstPrompt)
	case "model_change":
		p.selected = e.ModelID
	case "message":
		p.message(e.Message, offset)
	case "custom_message":
		if p.detail {
			p.harness(text(e.Content))
		}
	case "context_edit":
		if p.detail {
			change := "removed " + e.TargetID
			if e.Replacement != nil {
				change = "replaced " + e.TargetID + "\n" + text(e.Replacement.Content)
			}
			p.emit(model.Event{Kind: model.EventSystem, Text: model.ElideEncrypted("Context edit: " + change)})
		}
	case "usage":
		label := strings.TrimSpace(cmp.Or(e.Kind, "Usage") + " " + e.Note)
		p.bill(e.Usage, e.Model, "", e.Kind != "cache_warm", len(p.Events), label)
	case "compaction", "branch_summary":
		name := e.Model
		if !e.FromHook {
			name = cmp.Or(name, p.selected)
		}
		if e.Type == "compaction" {
			p.emit(model.Event{Kind: model.EventCompact, Text: model.ElideEncrypted(e.Summary), ContextBefore: e.TokensBefore})
			p.bill(e.Usage, name, "", true, len(p.Events), "Compaction usage")
		} else {
			index := len(p.Events)
			p.emit(model.Event{Kind: model.EventSystem, Text: "Branch summary\n" + model.ElideEncrypted(e.Summary)})
			p.bill(e.Usage, name, "", false, index, "Branch summary")
		}
	}
}

func (p *parser) branch(id string, parentID *string) {
	if p.seen == nil {
		return
	}
	var parent string
	if parentID != nil {
		parent = *parentID
	}
	if p.previous != "" && parent != p.previous && (parent == "" || p.seen[parent]) {
		p.emit(model.Event{Kind: model.EventSystem, Text: "Branch switch to " + model.ElideEncrypted(cmp.Or(parent, "root"))})
		clear(p.pending)
	}
	p.seen[id] = true
	p.previous = id
}

func (p *parser) emit(event model.Event) {
	if !p.detail {
		return
	}
	event.Timestamp, event.RecordRef = p.stamp, p.ref
	p.Events = append(p.Events, event)
}

func normalizeUsage(raw json.RawMessage, name string, aggregate bool) (model.Usage, bool) {
	var u struct {
		Input        int64 `json:"input"`
		Output       int64 `json:"output"`
		CacheRead    int64 `json:"cacheRead"`
		CacheWrite   int64 `json:"cacheWrite"`
		CacheWrite1h int64 `json:"cacheWrite1h"`
		Cost         struct {
			Total        *float64 `json:"total"`
			FromProvider bool     `json:"totalFromProvider"`
		} `json:"cost"`
	}
	if len(raw) == 0 || jsonl.Unmarshal(raw, &u) != nil || u.CacheWrite1h < 0 || u.CacheWrite1h > u.CacheWrite {
		return model.Usage{}, false
	}
	usage := model.Usage{
		Model: name, Aggregate: aggregate, CostUSD: u.Cost.Total,
		InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: u.CacheRead,
		CacheCreation5mTokens: u.CacheWrite - u.CacheWrite1h, CacheCreation1hTokens: u.CacheWrite1h,
	}
	if usage.CostUSD != nil && *usage.CostUSD == 0 && !u.Cost.FromProvider {
		usage.CostUSD = nil
	}
	return usage, usage.Valid() && (usage.TotalTokens() > 0 || usage.CostUSD != nil)
}

func (p *parser) bill(raw json.RawMessage, name, responseID string, aggregate bool, index int, label string) {
	usage, ok := normalizeUsage(raw, name, aggregate)
	if !ok {
		return
	}
	p.billed++
	if !p.detail {
		r := model.RequestUsage{MessageID: p.key, RequestID: responseID, Offset: p.ref.Offset, Usage: usage}
		if !p.stamp.IsZero() {
			r.Unix = p.stamp.Unix()
		}
		p.AppendRequest(r)
		return
	}
	if index == len(p.Events) {
		p.emit(model.Event{Kind: model.EventUsage, Text: model.ElideEncrypted(label)})
	}
	e := &p.Events[index]
	e.Model, e.Usage = name, &usage
	_, e.Cost, e.Priced = p.calculator.PriceRequest(usage)
}

func (p *parser) children(m message, position int64) {
	var details struct {
		Results []struct {
			Agent    string    `json:"agent"`
			Task     string    `json:"task"`
			Messages []message `json:"messages"`
		} `json:"results"`
	}
	// Nested results have no separate line limit. Bound recursive decoding work on untrusted logs.
	const maxInlineDepth = 32
	if strings.Count(p.InlineName(), "/") >= maxInlineDepth-1 || jsonl.Unmarshal(m.Details, &details) != nil {
		return
	}
	key := p.key
	if key == "" {
		key = fmt.Sprintf("%s\x00%d", p.ID, p.ref.Offset)
	}
	// A large enclosing ID must not be copied into every child request.
	parent := sha256.Sum256([]byte(key))
	for i, result := range details.Results {
		if len(result.Messages) == 0 {
			continue
		}
		id := fmt.Sprintf("%d.%d", position, i)
		path := id
		if prefix := p.InlineName(); prefix != "" {
			path = prefix + "/" + id
		}
		child := &model.Session{
			Agent: p.Agent, ID: id, CWD: p.CWD, Project: p.Project,
			ParentID: p.ID, SpawnCallID: m.ToolCallID,
			Title: model.CleanTitle(model.ElideEncrypted(strings.Trim(result.Agent+": "+result.Task, ": "))),
		}
		child.SetSourcePath(p.PhysicalPath(), path)
		c := parser{Session: child, calculator: p.calculator, detail: p.detail, ref: p.ref}
		for j, msg := range result.Messages {
			c.key = fmt.Sprintf("%x/%d/%d", parent, i, j)
			c.stamp = msg.time()
			c.ObserveTimestamp(c.stamp)
			c.message(msg, int64(j))
		}
		p.billed += c.billed
		p.Subagents = append(p.Subagents, child)
		p.emit(model.Event{Kind: model.EventSubagent, AgentID: id, Subagent: child, ToolName: m.ToolName, CallID: m.ToolCallID, ToolInput: child.Title})
	}
}
