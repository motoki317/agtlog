package model

import (
	"context"
	"iter"
	"math"
	"slices"
	"strings"
	"time"
)

type AgentKind string

const (
	AgentClaude   AgentKind = "claude"
	AgentCodex    AgentKind = "codex"
	AgentAgy      AgentKind = "agy"
	AgentFreeHand AgentKind = "freehand"
)

// Log identifies one independently refreshable input. Revision distinguishes
// versions that share a modification time and size, such as database commits.
type Log struct {
	Path     string
	Modified time.Time
	Size     int64
	Revision string
}

type Usage struct {
	// Aggregate covers several API calls with no single context size.
	Aggregate             bool `json:",omitempty"`
	Model                 string
	InputTokens           int64
	OutputTokens          int64
	CacheCreation5mTokens int64
	CacheCreation1hTokens int64
	CacheReadTokens       int64
	// InputIncludesCacheRead is true when InputTokens already counts
	// CacheReadTokens. Codex reports usage this way. Claude reports cache reads
	// apart from input.
	InputIncludesCacheRead bool
	Speed                  string
	CostUSD                *float64
}

type RequestUsage struct {
	MessageID string
	RequestID string
	// Offset is the byte offset of the source record when the adapter records
	// one. Codex uses a negative offset for an authoritative aggregate, which has
	// no physical record.
	Offset int64
	Usage  Usage
	// Unix is the second at which the agent logged the source record of the billed
	// request, or 0 when it is unknown. An aggregate has no single time.
	Unix int64   `json:",omitempty"`
	USD  float64 `json:"-"`
}

func (u Usage) Add(other Usage) Usage {
	return Usage{
		InputTokens:            saturatingAdd(u.InputTokens, other.InputTokens),
		OutputTokens:           saturatingAdd(u.OutputTokens, other.OutputTokens),
		CacheCreation5mTokens:  saturatingAdd(u.CacheCreation5mTokens, other.CacheCreation5mTokens),
		CacheCreation1hTokens:  saturatingAdd(u.CacheCreation1hTokens, other.CacheCreation1hTokens),
		CacheReadTokens:        saturatingAdd(u.CacheReadTokens, other.CacheReadTokens),
		InputIncludesCacheRead: u.InputIncludesCacheRead || other.InputIncludesCacheRead,
	}
}

func (u Usage) WithUncachedInput() Usage {
	if u.InputIncludesCacheRead {
		u.InputTokens = max(0, u.InputTokens-u.CacheReadTokens)
		u.InputIncludesCacheRead = false
	}
	return u
}

func (u Usage) CacheWriteTokens() int64 {
	return saturatingAdd(u.CacheCreation5mTokens, u.CacheCreation1hTokens)
}

func (u Usage) TotalTokens() int64 {
	total := saturatingAdd(u.InputTokens, u.OutputTokens)
	total = saturatingAdd(total, u.CacheCreation5mTokens)
	total = saturatingAdd(total, u.CacheCreation1hTokens)
	if !u.InputIncludesCacheRead {
		total = saturatingAdd(total, u.CacheReadTokens)
	}
	return total
}

// PromptTokens is the prompt size of one request. The API is stateless, so each
// request re-sends the whole conversation, and the prompt size equals the
// context window in use at that request.
func (u Usage) PromptTokens() int64 {
	if u.Aggregate {
		return 0
	}
	prompt := u.InputTokens
	if !u.InputIncludesCacheRead {
		prompt = saturatingAdd(prompt, u.CacheReadTokens)
	}
	prompt = saturatingAdd(prompt, u.CacheCreation5mTokens)
	prompt = saturatingAdd(prompt, u.CacheCreation1hTokens)
	return prompt
}

// ContextTokens includes the output, unlike the prompt that selects a rate.
func (u Usage) ContextTokens() int64 {
	if u.Aggregate {
		return 0
	}
	return u.TotalTokens()
}

// FlowTokens counts the tokens that one request adds: uncached input, cache
// writes, and output. Cache reads re-send earlier context, so FlowTokens
// excludes them. PromptTokens counts the whole context instead.
func (u Usage) FlowTokens() int64 {
	flow := saturatingAdd(u.WithUncachedInput().InputTokens, u.OutputTokens)
	flow = saturatingAdd(flow, u.CacheCreation5mTokens)
	flow = saturatingAdd(flow, u.CacheCreation1hTokens)
	return flow
}

func saturatingAdd(left, right int64) int64 {
	if right > 0 && left > math.MaxInt64-right {
		return math.MaxInt64
	}
	if right < 0 && left < math.MinInt64-right {
		return math.MinInt64
	}
	return left + right
}

type Cost struct {
	USD                  float64
	Estimated            bool
	EstimatedRates       []EstimatedRate
	MissingPricingModels []string
}

// EstimatedRate records a logged Model that agtlog priced at the published rate
// of PricingModel. The name of the stand-in lets a reader review the estimate.
type EstimatedRate struct {
	Model        string
	PricingModel string
}

type CostBucket struct {
	RatePerToken   float64
	Tokens         int64
	AboveThreshold bool
}

func (c CostBucket) Cost() float64 {
	return c.RatePerToken * float64(c.Tokens)
}

type CostBuckets []CostBucket

func (c CostBuckets) Add(other CostBuckets) CostBuckets {
	result := append(CostBuckets(nil), c...)
	for _, addition := range other {
		matched := false
		for index := range result {
			if result[index].RatePerToken == addition.RatePerToken {
				result[index].Tokens = saturatingAdd(result[index].Tokens, addition.Tokens)
				result[index].AboveThreshold = result[index].AboveThreshold && addition.AboveThreshold
				matched = true
				break
			}
		}
		if !matched {
			result = append(result, addition)
		}
	}
	if len(result) == 0 {
		return nil
	}
	base := make(CostBuckets, 0, len(result))
	above := make(CostBuckets, 0, len(result))
	for _, bucket := range result {
		if bucket.AboveThreshold {
			above = append(above, bucket)
		} else {
			base = append(base, bucket)
		}
	}
	return append(base, above...)
}

func (c CostBuckets) Cost() float64 {
	var total float64
	for _, bucket := range c {
		total += bucket.Cost()
	}
	return total
}

func (c CostBuckets) TotalTokens() int64 {
	var total int64
	for _, bucket := range c {
		total = saturatingAdd(total, bucket.Tokens)
	}
	return total
}

type CostBreakdown struct {
	// Summing grouped rate buckets would round differently from the ledger.
	RatedUSD   float64
	LoggedUSD  *float64
	Input      CostBuckets
	Output     CostBuckets
	CacheWrite CostBuckets
	CacheRead  CostBuckets
}

func (c CostBreakdown) Add(other CostBreakdown) CostBreakdown {
	logged := c.LoggedUSD
	if logged == nil {
		logged = other.LoggedUSD
	} else if other.LoggedUSD != nil {
		logged = new(*logged + *other.LoggedUSD)
	}
	return CostBreakdown{
		RatedUSD:   c.RatedUSD + other.RatedUSD,
		LoggedUSD:  logged,
		Input:      c.Input.Add(other.Input),
		Output:     c.Output.Add(other.Output),
		CacheWrite: c.CacheWrite.Add(other.CacheWrite),
		CacheRead:  c.CacheRead.Add(other.CacheRead),
	}
}

func (c CostBreakdown) Clone() CostBreakdown {
	return CostBreakdown{
		RatedUSD:   c.RatedUSD,
		LoggedUSD:  c.LoggedUSD,
		Input:      append(CostBuckets(nil), c.Input...),
		Output:     append(CostBuckets(nil), c.Output...),
		CacheWrite: append(CostBuckets(nil), c.CacheWrite...),
		CacheRead:  append(CostBuckets(nil), c.CacheRead...),
	}
}

func (c CostBreakdown) Total() float64 {
	usd := c.RatedUSD
	if c.LoggedUSD != nil {
		usd += *c.LoggedUSD
	}
	return usd
}

type EventKind string

const (
	EventUser          EventKind = "user"
	EventAssistantText EventKind = "assistant-text"
	EventThinking      EventKind = "thinking"
	EventToolCall      EventKind = "tool-call"
	EventToolResult    EventKind = "tool-result"
	EventSubagent      EventKind = "subagent"
	EventAdvisor       EventKind = "advisor"
	EventSystem        EventKind = "system"
	EventCompact       EventKind = "compact"
	EventUsage         EventKind = "usage"
)

type ToolDetail struct {
	Input  string
	Diff   string // Unified diff for edits, writes, and patches.
	Output string
}

// A row reader belongs to its adapter. It must read the whole allowed row,
// including its logical key, in the same encoding used for the digest.
type RowRef struct {
	Table string
	RowID int64
	Read  func(ctx context.Context, path, table string, rowID int64) ([]byte, error)
}

type RecordRef struct {
	Row    *RowRef
	Path   string
	Offset int64
	Length int64
	Digest [32]byte
}

type Event struct {
	Timestamp     time.Time
	Kind          EventKind
	Text          string
	RecordRef     RecordRef `json:"-"`
	Model         string
	CallID        string
	ToolName      string
	ToolInput     string
	ResultSummary string
	Detail        *ToolDetail
	Duration      time.Duration
	AgentID       string
	Subagent      *Session
	// At most one event per billed request carries Usage; events without a request leave it nil.
	// A turn sums FlowTokens and takes PromptTokens from its last request.
	Usage *Usage
	// Cost is empty when Priced is false. PricingModel names the published
	// stand-in, and it is empty when Model has its own rate.
	Cost          CostBreakdown
	Priced        bool
	CostEstimated bool
	PricingModel  string `json:"-"`
	// Harness distinguishes injected user-role records (skills, notifications, compaction summaries,
	// and command output) from typed prompts so the timeline can label them.
	Harness bool
	// CompactTrigger is "manual" or "auto" for an EventCompact. The log has no usage
	// for the summarization request, so a compaction carries no Usage.
	CompactTrigger string
	// ContextBefore and ContextAfter are the context tokens around a compaction or
	// a context edit. A size that the log does not tell is 0.
	ContextBefore, ContextAfter int64
}

type DuplicateOwner struct {
	SessionID string
	Title     string
	USD       float64
	Count     int
}

type Session struct {
	ID               string
	Agent            AgentKind
	Path             string
	SourceInlineName string `json:",omitempty"`
	// SourceSize is the byte length that summary parsing read. Detail loading
	// reads no further. Zero means that the bound is unknown.
	SourceSize int64
	// SourceVersion is the fingerprint observed inside the parsed snapshot.
	SourceVersion string `json:",omitempty"`
	// Non-file logs supply a content digest independent of the store and row IDs.
	SourceDigest [32]byte `json:",omitzero"`
	CWD          string
	Project      string
	Title        string
	Models       []string
	StartedAt    time.Time
	UpdatedAt    time.Time
	GitBranch    string
	AgentPath    string
	ParentID     string
	// SpawnCallID is the ID of the parent's tool call that started this
	// subagent. Empty means that it is unknown.
	SpawnCallID string
	HasError    bool
	Messages    int
	ToolCalls   int
	// Requests is the billed-request ledger that the summary cache stores. Codex
	// stores one entry per request for a clean partition. Otherwise it stores one
	// authoritative aggregate per model.
	Requests            []RequestUsage
	ModelCosts          map[string]float64       `json:"-"`
	ModelCostBreakdowns map[string]CostBreakdown `json:"-"`
	Cost                Cost                     `json:"-"`
	DuplicatedUSD       float64                  `json:"-"`
	DuplicatedUsage     Usage                    `json:"-"`
	DuplicatedCount     int                      `json:"-"`
	// DuplicatedRequests marks the entries of Requests that another session owns.
	// It is nil if there are none. It is not a field of RequestUsage, because
	// copies of a session share the array behind Requests with other goroutines.
	DuplicatedRequests []bool           `json:"-"`
	DuplicatedOwners   []DuplicateOwner `json:"-"`
	Events             []Event
	Group              bool
	Subagents          []*Session
}

// SetSourcePath keeps the display path compatible with summaries already on disk.
func (s *Session) SetSourcePath(file, inlineName string) {
	s.Path, s.SourceInlineName = file, inlineName
	if inlineName != "" {
		s.Path += "#" + inlineName
	}
}

// Identity includes the path, because copies of one session in two agent homes
// share an ID.
func (s *Session) Identity() string {
	return string(s.Agent) + "\x00" + s.Path + "\x00" + s.ID
}

func (s *Session) ownsRequest(index int) bool {
	return index >= len(s.DuplicatedRequests) || !s.DuplicatedRequests[index]
}

func (s *Session) InlineName() string {
	if s.Group {
		return s.ID
	}
	return s.SourceInlineName
}

func (s *Session) PhysicalPath() string {
	if name := s.InlineName(); name != "" {
		return strings.TrimSuffix(s.Path, "#"+name)
	}
	return s.Path
}

func (s *Session) ObserveTimestamp(stamp time.Time) {
	if s.StartedAt.IsZero() {
		s.StartedAt = stamp
	}
	if s.UpdatedAt.IsZero() || stamp.After(s.UpdatedAt) {
		s.UpdatedAt = stamp
	}
}

func (s Session) Steps() int {
	return s.Messages + s.ToolCalls
}

func (s *Session) Tree() iter.Seq[*Session] {
	return func(yield func(*Session) bool) {
		var visit func(*Session) bool
		visit = func(node *Session) bool {
			if node == nil {
				return true
			}
			if !yield(node) {
				return false
			}
			for _, child := range node.Subagents {
				if !visit(child) {
					return false
				}
			}
			return true
		}
		visit(s)
	}
}

func (s Session) TotalSteps() int {
	total := s.Steps()
	for _, subagent := range s.Subagents {
		total += subagent.TotalSteps()
	}
	return total
}

func (s Session) TotalUsage() Usage {
	var total Usage
	for _, request := range s.Requests {
		total = total.Add(request.Usage)
	}
	for _, subagent := range s.Subagents {
		total = total.Add(subagent.TotalUsage())
	}
	return total
}

func (s Session) DescendantAgentCount() int {
	total := 0
	for _, subagent := range s.Subagents {
		total += subagent.DescendantAgentCount()
		if !subagent.Group {
			total++
		}
	}
	return total
}

func (s Session) OwnedUsage() Usage {
	total := s.OwnedSelfUsage()
	return total.Add(s.OwnedDescendantUsage())
}

func (s Session) OwnedSelfUsage() Usage {
	var total Usage
	for _, request := range s.Requests {
		total = total.Add(request.Usage.WithUncachedInput())
	}
	return total.minus(s.DuplicatedUsage.WithUncachedInput())
}

func (total Usage) minus(other Usage) Usage {
	total.InputTokens -= other.InputTokens
	total.OutputTokens -= other.OutputTokens
	total.CacheCreation5mTokens -= other.CacheCreation5mTokens
	total.CacheCreation1hTokens -= other.CacheCreation1hTokens
	total.CacheReadTokens -= other.CacheReadTokens
	return total
}

func (s Session) OwnedDescendantUsage() Usage {
	var total Usage
	for _, subagent := range s.Subagents {
		total = total.Add(subagent.OwnedUsage())
	}
	return total
}

func (s Session) TotalCost() Cost {
	return addSubagentCosts(s.Cost, s.Subagents, (*Session).TotalCost)
}

func (s Session) OwnedCost() Cost {
	return addSubagentCosts(s.OwnedSelfCost(), s.Subagents, (*Session).OwnedCost)
}

func (s Session) OwnedSelfCost() Cost {
	total := s.Cost.clone()
	total.USD -= s.DuplicatedUSD
	return total
}

func (s Session) OwnedDescendantCost() Cost {
	return addSubagentCosts(Cost{}, s.Subagents, (*Session).OwnedCost)
}

// addSubagentCosts appends to a copy of the flag slices in base, so the result
// never shares a backing array with a session.
func addSubagentCosts(base Cost, subagents []*Session, subtotalOf func(*Session) Cost) Cost {
	total := base.clone()
	for _, subagent := range subagents {
		total.Add(subtotalOf(subagent))
	}
	return total
}

func (c *Cost) Add(other Cost) {
	c.USD += other.USD
	c.Estimated = c.Estimated || other.Estimated
	c.EstimatedRates = appendUnique(c.EstimatedRates, other.EstimatedRates)
	c.MissingPricingModels = appendUnique(c.MissingPricingModels, other.MissingPricingModels)
}

func appendUnique[T comparable](dst, src []T) []T {
	for _, value := range src {
		if !slices.Contains(dst, value) {
			dst = append(dst, value)
		}
	}
	return dst
}

func (c Cost) clone() Cost {
	c.EstimatedRates = append([]EstimatedRate(nil), c.EstimatedRates...)
	c.MissingPricingModels = append([]string(nil), c.MissingPricingModels...)
	return c
}

func (u Usage) Valid() bool {
	return u.InputTokens >= 0 && u.OutputTokens >= 0 && u.CacheCreation5mTokens >= 0 &&
		u.CacheCreation1hTokens >= 0 && u.CacheReadTokens >= 0 &&
		(u.CostUSD == nil || (*u.CostUSD >= 0 && !math.IsInf(*u.CostUSD, 1)))
}

func (s *Session) AppendRequest(request RequestUsage) {
	s.Requests = append(s.Requests, request)
	if name := request.Usage.Model; name != "" && !slices.Contains(s.Models, name) {
		s.Models = append(s.Models, name)
	}
}

func ToolDuration(start, end time.Time) time.Duration {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return 0
	}
	return end.Sub(start)
}
