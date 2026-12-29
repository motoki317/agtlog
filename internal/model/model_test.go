package model

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSessionSteps(t *testing.T) {
	cases := []struct {
		name       string
		session    Session
		own, total int
	}{
		{name: "empty"},
		{name: "own", session: Session{Messages: 3, ToolCalls: 4}, own: 7, total: 7},
		{name: "nested group", session: Session{Messages: 2, ToolCalls: 1, Subagents: []*Session{
			{Messages: 4, ToolCalls: 5, Subagents: []*Session{{Messages: 1, ToolCalls: 2}}},
			{Group: true, Subagents: []*Session{{Messages: 6, ToolCalls: 7}}},
		}}, own: 3, total: 28},
		{name: "group", session: Session{Group: true, Subagents: []*Session{{Messages: 2, ToolCalls: 3}}}, total: 5},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := test.session.Steps(); got != test.own {
				t.Errorf("Steps() = %d, want %d", got, test.own)
			}
			if got := test.session.TotalSteps(); got != test.total {
				t.Errorf("TotalSteps() = %d, want %d", got, test.total)
			}
		})
	}
}

func TestEventRecordRefIsNotSerialized(t *testing.T) {
	event := Event{
		Kind:         EventUser,
		PricingModel: "fictional-pricing-model",
		RecordRef: RecordRef{
			Path:   "/fictional/session.jsonl",
			Offset: 17,
			Length: 23,
			Digest: sha256.Sum256([]byte("original record")),
		},
	}

	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "fictional") || strings.Contains(string(encoded), "Offset") ||
		strings.Contains(string(encoded), "Digest") || strings.Contains(string(encoded), "PricingModel") {
		t.Fatalf("json.Marshal(Event) included lazy detail metadata: %s", encoded)
	}
}

func TestCostSerializationCarriesEstimatedRates(t *testing.T) {
	want := Cost{Estimated: true, EstimatedRates: []EstimatedRate{{
		Model: "variant-a", PricingModel: "model-a",
	}}}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got Cost
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Cost JSON round trip = %#v, want %#v; JSON %s", got, want, data)
	}
}

func TestSessionTotalUsageIncludesNestedSubagents(t *testing.T) {
	session := Session{
		Requests: []RequestUsage{{Usage: Usage{InputTokens: 10, OutputTokens: 2}}},
		Subagents: []*Session{{
			Requests: []RequestUsage{{Usage: Usage{InputTokens: 20, CacheReadTokens: 4}}},
			Subagents: []*Session{{
				Requests: []RequestUsage{{Usage: Usage{OutputTokens: 3, CacheCreation1hTokens: 5}}},
			}},
		}},
	}

	want := Usage{
		InputTokens:           30,
		OutputTokens:          5,
		CacheCreation1hTokens: 5,
		CacheReadTokens:       4,
	}
	if got := session.TotalUsage(); !reflect.DeepEqual(got, want) {
		t.Fatalf("TotalUsage() = %#v, want %#v", got, want)
	}
}

func TestSessionDescendantAgentCountExcludesGroups(t *testing.T) {
	session := Session{Subagents: []*Session{
		{ID: "direct"},
		{ID: "wf-river-run", Group: true, Subagents: []*Session{{ID: "nested"}, {ID: "nested-group", Group: true, Subagents: []*Session{{ID: "deep"}}}}},
	}}

	if got := session.DescendantAgentCount(); got != 3 {
		t.Fatalf("DescendantAgentCount() = %d, want three agents excluding groups", got)
	}
}

func TestUsageAggregationSaturatesInsteadOfOverflowing(t *testing.T) {
	got := (Usage{InputTokens: math.MaxInt64}).Add(Usage{InputTokens: 1})
	if got.InputTokens != math.MaxInt64 {
		t.Fatalf("Usage.Add().InputTokens = %d, want MaxInt64", got.InputTokens)
	}
	if total := (Usage{InputTokens: math.MaxInt64, OutputTokens: 1}).TotalTokens(); total != math.MaxInt64 {
		t.Fatalf("Usage.TotalTokens() = %d, want MaxInt64", total)
	}
}

func TestUsagePromptAndFlowTokens(t *testing.T) {
	tests := []struct {
		name       string
		usage      Usage
		wantPrompt int64
		wantFlow   int64
	}{
		{
			// Claude input excludes cache reads, so the prompt adds them and the
			// flow omits them.
			name:       "claude separate cache read",
			usage:      Usage{InputTokens: 3_000, OutputTokens: 4_000, CacheCreation5mTokens: 500, CacheReadTokens: 37_000},
			wantPrompt: 40_500,
			wantFlow:   7_500,
		},
		{
			// Codex input includes cache reads, so the prompt is the input and the
			// flow subtracts the cache reads.
			name:       "codex inclusive cache read",
			usage:      Usage{InputTokens: 45_000, OutputTokens: 4_000, CacheReadTokens: 37_000, InputIncludesCacheRead: true},
			wantPrompt: 45_000,
			wantFlow:   12_000,
		},
		{name: "zero usage"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.usage.PromptTokens(); got != test.wantPrompt {
				t.Errorf("PromptTokens() = %d, want %d", got, test.wantPrompt)
			}
			if got := test.usage.FlowTokens(); got != test.wantFlow {
				t.Errorf("FlowTokens() = %d, want %d", got, test.wantFlow)
			}
		})
	}
}

func TestCostBreakdownAddAndTotal(t *testing.T) {
	left := CostBreakdown{RatedUSD: 10,
		Input:     CostBuckets{{RatePerToken: 1, Tokens: 2}, {RatePerToken: 2, Tokens: 3, AboveThreshold: true}},
		CacheRead: CostBuckets{{RatePerToken: 0.5, Tokens: 4}},
	}
	right := CostBreakdown{RatedUSD: 29,
		Input:     CostBuckets{{RatePerToken: 1, Tokens: 5}, {RatePerToken: 3, Tokens: 7}},
		CacheRead: CostBuckets{{RatePerToken: 0.5, Tokens: 6}},
	}

	got := left.Add(right)
	want := CostBreakdown{RatedUSD: 39,
		Input:     CostBuckets{{RatePerToken: 1, Tokens: 7}, {RatePerToken: 3, Tokens: 7}, {RatePerToken: 2, Tokens: 3, AboveThreshold: true}},
		CacheRead: CostBuckets{{RatePerToken: 0.5, Tokens: 10}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CostBreakdown.Add() = %#v, want %#v", got, want)
	}
	if tokens := got.Input.TotalTokens(); tokens != 17 {
		t.Fatalf("Input.TotalTokens() = %d, want 17", tokens)
	}
	if total := got.Total(); total != 39 {
		t.Fatalf("CostBreakdown.Total() = %v, want 39", total)
	}
}

func TestSessionTotalCostIncludesNestedSubagents(t *testing.T) {
	session := Session{
		Cost: Cost{USD: 1, EstimatedRates: []EstimatedRate{{Model: "variant-a", PricingModel: "model-a"}}, MissingPricingModels: []string{"unknown-a"}},
		Subagents: []*Session{{
			Cost: Cost{USD: 2, Estimated: true, EstimatedRates: []EstimatedRate{{Model: "variant-b", PricingModel: "model-b"}}},
			Subagents: []*Session{{
				Cost: Cost{USD: 3, EstimatedRates: []EstimatedRate{{Model: "variant-a", PricingModel: "model-a"}}, MissingPricingModels: []string{"unknown-a", "unknown-b"}},
			}},
		}},
	}

	want := Cost{
		USD: 6, Estimated: true,
		EstimatedRates:       []EstimatedRate{{Model: "variant-a", PricingModel: "model-a"}, {Model: "variant-b", PricingModel: "model-b"}},
		MissingPricingModels: []string{"unknown-a", "unknown-b"},
	}
	if got := session.TotalCost(); !reflect.DeepEqual(got, want) {
		t.Fatalf("TotalCost() = %#v, want %#v", got, want)
	}
}

func TestSessionTotalCostDoesNotShareFlagsWithSession(t *testing.T) {
	missing := make([]string, 1, 2)
	missing[0] = "unknown-root"
	child := &Session{Cost: Cost{MissingPricingModels: []string{"unknown-first"}}}
	session := Session{Cost: Cost{MissingPricingModels: missing}, Subagents: []*Session{child}}

	first := session.TotalCost()
	child.Cost.MissingPricingModels = []string{"unknown-second"}
	session.TotalCost()

	want := []string{"unknown-root", "unknown-first"}
	if !reflect.DeepEqual(first.MissingPricingModels, want) {
		t.Fatalf("first TotalCost().MissingPricingModels = %q after a later call, want %q", first.MissingPricingModels, want)
	}
	if !reflect.DeepEqual(session.Cost.MissingPricingModels, []string{"unknown-root"}) {
		t.Fatalf("session MissingPricingModels = %q, want unchanged", session.Cost.MissingPricingModels)
	}
}

func TestSessionOwnedCostEqualsGrossWithoutDuplicates(t *testing.T) {
	session := Session{
		Cost: Cost{USD: 1, MissingPricingModels: []string{"unknown-a"}},
		Subagents: []*Session{{
			Cost: Cost{USD: 2, Estimated: true},
		}},
	}

	want := session.TotalCost()
	if got := session.OwnedCost(); !reflect.DeepEqual(got, want) {
		t.Fatalf("OwnedCost() = %#v, want gross %#v", got, want)
	}
}

func TestSessionOwnedCostSubtractsDuplicatesAcrossSubagents(t *testing.T) {
	session := Session{
		Cost:          Cost{USD: 5, MissingPricingModels: []string{"unknown-a"}},
		DuplicatedUSD: 2,
		Subagents: []*Session{{
			Cost:          Cost{USD: 3, Estimated: true, MissingPricingModels: []string{"unknown-b"}},
			DuplicatedUSD: 1,
		}},
	}

	want := Cost{USD: 5, Estimated: true, MissingPricingModels: []string{"unknown-a", "unknown-b"}}
	if got := session.OwnedCost(); !reflect.DeepEqual(got, want) {
		t.Fatalf("OwnedCost() = %#v, want gross minus duplicates %#v", got, want)
	}
}

func TestSessionOwnedUsageEqualsGrossWithoutDuplicates(t *testing.T) {
	session := Session{
		Requests: []RequestUsage{{Usage: Usage{InputTokens: 10, OutputTokens: 2}}},
		Subagents: []*Session{{
			Requests: []RequestUsage{{Usage: Usage{InputTokens: 20, CacheReadTokens: 4}}},
		}},
	}

	want := session.TotalUsage()
	if got := session.OwnedUsage(); !reflect.DeepEqual(got, want) {
		t.Fatalf("OwnedUsage() = %#v, want gross %#v", got, want)
	}
}

func TestSessionOwnedUsageSubtractsDuplicatesAcrossSubagents(t *testing.T) {
	session := Session{
		Requests: []RequestUsage{{Usage: Usage{
			InputTokens: 10, OutputTokens: 5,
			CacheCreation5mTokens: 6, CacheCreation1hTokens: 7, CacheReadTokens: 8,
		}}},
		DuplicatedUsage: Usage{
			InputTokens: 2, OutputTokens: 1,
			CacheCreation5mTokens: 2, CacheCreation1hTokens: 3, CacheReadTokens: 4,
		},
		Subagents: []*Session{{
			Requests: []RequestUsage{{Usage: Usage{
				InputTokens: 20, OutputTokens: 4,
				CacheCreation5mTokens: 8, CacheCreation1hTokens: 10, CacheReadTokens: 12,
			}}},
			DuplicatedUsage: Usage{
				InputTokens: 5, OutputTokens: 1,
				CacheCreation5mTokens: 3, CacheCreation1hTokens: 4, CacheReadTokens: 5,
			},
		}},
	}

	want := Usage{
		InputTokens: 23, OutputTokens: 7,
		CacheCreation5mTokens: 9, CacheCreation1hTokens: 10, CacheReadTokens: 11,
	}
	if got := session.OwnedUsage(); !reflect.DeepEqual(got, want) {
		t.Fatalf("OwnedUsage() = %#v, want gross minus duplicates %#v", got, want)
	}
}

func TestSessionJSONCachesPricingInputsButNotPricedValues(t *testing.T) {
	session := Session{
		Requests: []RequestUsage{{
			MessageID: "message-fiction",
			RequestID: "request-fiction",
			Usage:     Usage{Model: "claude-fable-5", InputTokens: 10},
			Unix:      1767398400,
			USD:       0.25,
		}},
		ModelCosts: map[string]float64{"claude-fable-5": 0.25},
		ModelCostBreakdowns: map[string]CostBreakdown{
			"claude-fable-5": {Input: CostBuckets{{RatePerToken: 0.025, Tokens: 10}}},
		},
		Cost:               Cost{USD: 0.25},
		DuplicatedUSD:      0.25,
		DuplicatedUsage:    Usage{InputTokens: 10},
		DuplicatedCount:    1,
		DuplicatedRequests: []bool{true},
		DuplicatedOwners: []DuplicateOwner{{
			SessionID: "session-origin",
			Title:     "Origin",
			USD:       0.25,
			Count:     1,
		}},
	}

	encoded, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Session
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	wantRequests := append([]RequestUsage(nil), session.Requests...)
	wantRequests[0].USD = 0
	if !reflect.DeepEqual(decoded.Requests, wantRequests) {
		t.Fatalf("cached Requests = %#v, want ledger without priced USD %#v", decoded.Requests, wantRequests)
	}
	if !reflect.DeepEqual(decoded.Cost, Cost{}) || decoded.ModelCosts != nil || decoded.ModelCostBreakdowns != nil ||
		decoded.DuplicatedUSD != 0 || decoded.DuplicatedUsage.TotalTokens() != 0 ||
		decoded.DuplicatedCount != 0 || decoded.DuplicatedRequests != nil || decoded.DuplicatedOwners != nil {
		t.Fatalf("cached runtime fields = %#v, want zero pricing and ownership", decoded)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ModelCosts", "ModelCostBreakdowns", "Cost"} {
		if _, exists := fields[name]; exists {
			t.Fatalf("cached session contains priced field %q", name)
		}
	}
	var requestFields []map[string]json.RawMessage
	if err := json.Unmarshal(fields["Requests"], &requestFields); err != nil {
		t.Fatal(err)
	}
	if _, exists := requestFields[0]["USD"]; exists {
		t.Fatal("cached request contains priced field USD")
	}
}

func TestSessionJSONKeepsEventPricing(t *testing.T) {
	session := Session{Events: []Event{{
		Cost:          CostBreakdown{Input: CostBuckets{{RatePerToken: 2, Tokens: 3}}},
		Priced:        true,
		CostEstimated: true,
	}}}

	encoded, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Session
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Events, session.Events) {
		t.Fatalf("cached Events = %#v, want pricing preserved %#v", decoded.Events, session.Events)
	}
}

func TestCachedJSONFieldsRoundTrip(t *testing.T) {
	check := func(t *testing.T, input string, value any, key string, want float64) {
		t.Helper()
		if err := json.Unmarshal([]byte(input), value); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if got := fields[key]; got != want {
			t.Fatalf("cached %s = %#v, want %v", key, got, want)
		}
	}
	t.Run("request offset", func(t *testing.T) { check(t, `{"Offset":42}`, &RequestUsage{}, "Offset", 42) })
	t.Run("session source size", func(t *testing.T) { check(t, `{"SourceSize":8192}`, &Session{}, "SourceSize", 8192) })
}

func TestElideEncryptedReplacesOnlyWholeTokens(t *testing.T) {
	token64 := "gAAAA" + strings.Repeat("a", 59)
	for _, test := range []struct{ name, input, want string }{
		{"plain text", "ordinary lunar telemetry", "ordinary lunar telemetry"},
		{"short token", "gAAAAshort", "gAAAAshort"},
		{"one below the minimum length", token64[:63], token64[:63]},
		{"token", token64, "<encrypted 64 chars>"},
		{
			"token within JSON",
			`{"target":"/root/x","message":"gAAAA` + strings.Repeat("Ab9_-", 12) + `==","plain":"visible"}`,
			`{"target":"/root/x","message":"<encrypted 67 chars>","plain":"visible"}`,
		},
		{
			"several tokens",
			"gAAAAshort " + token64 + " between gAAAA" + strings.Repeat("C7_-", 15) + "= done",
			"gAAAAshort <encrypted 64 chars> between <encrypted 66 chars> done",
		},
		{"prefix within a word", "prefix" + token64, "prefix" + token64},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ElideEncrypted(test.input); got != test.want {
				t.Fatalf("ElideEncrypted(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}

func TestCleanTitleRemovesClosingXMLTag(t *testing.T) {
	if got := CleanTitle("<command-name>/goal</command-name>"); got != "/goal" {
		t.Fatalf("CleanTitle() = %q, want command title without XML", got)
	}
}

func TestCleanTitleBoundsRepeatedClosingTags(t *testing.T) {
	value := "Lunar survey" + strings.Repeat("</wrapper>", 100_000)
	if got := CleanTitle(value); got != "Lunar survey" {
		t.Fatalf("CleanTitle() = %q, want title without repeated wrappers", got)
	}
}

func TestCleanUniqueTitleUsesFirstUnsharedLine(t *testing.T) {
	value := "# Shared expedition brief\n\n## Map the eastern inlet\nIgnore later detail"
	shared := map[string]bool{"Shared expedition brief": true}
	if got := CleanUniqueTitle(value, shared); got != "Map the eastern inlet" {
		t.Fatalf("CleanUniqueTitle() = %q, want first unshared cleaned line", got)
	}
}

func TestCleanUniqueTitleFallsBackToFirstTitle(t *testing.T) {
	value := "# Shared expedition brief\n## Shared survey method"
	shared := map[string]bool{"Shared expedition brief": true, "Shared survey method": true}
	if got := CleanUniqueTitle(value, shared); got != CleanTitle(value) {
		t.Fatalf("CleanUniqueTitle() = %q, want existing title %q", got, CleanTitle(value))
	}
}

func TestBoundedDetailTextKeepsBothEnds(t *testing.T) {
	value := "first\n" + strings.Repeat("x", 10_000) + "\nlast"
	got := BoundedDetailText(value)
	if !strings.HasPrefix(got, "first\n") || !strings.HasSuffix(got, "\nlast") || len([]rune(got)) != maxDetailRunes {
		t.Fatalf("BoundedDetailText() did not preserve bounded ends: length %d", len([]rune(got)))
	}
}

func TestTerminalTextStripsSequencesBeforeReplacingControls(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{name: "color", value: "\x1b[31mred\x1b[0m", want: "red"},
		{name: "hyperlink", value: "\x1b]8;;https://example.invalid\alink\x1b]8;;\a", want: "link"},
		{name: "controls keep their position", value: "a\tb\r\nc", want: "a b  c"},
		{name: "bidirectional override", value: "safe\u202ereversed", want: "safe reversed"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := TerminalText(test.value); got != test.want {
				t.Fatalf("TerminalText(%q) = %q, want %q", test.value, got, test.want)
			}
		})
	}
}

func TestTerminalLineCollapsesWhitespaceAndCapsInputRunes(t *testing.T) {
	cases := []struct {
		name     string
		value    string
		maxRunes int
		want     string
	}{
		{name: "one line", value: "  \x1b[1mPlan\x1b[0m\n\troute  ", want: "Plan route"},
		{name: "cap", value: "界界界界", maxRunes: 3, want: "界界界"},
		{name: "sequence cut at the cap", value: "ab\x1b[31mcd", maxRunes: 5, want: "ab"},
		{name: "hyperlink cut at the cap", value: "ab\x1b]8;;https://example.invalid\acd", maxRunes: 12, want: "ab"},
		{name: "no trailing space at the cap", value: "ab  cd", maxRunes: 3, want: "ab"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := TerminalLine(test.value, test.maxRunes); got != test.want {
				t.Fatalf("TerminalLine(%q, %d) = %q, want %q", test.value, test.maxRunes, got, test.want)
			}
		})
	}
}

func TestSessionFilterMatchesEveryLabelInAnyCase(t *testing.T) {
	text := SessionFilterText(&Session{Agent: AgentClaude, Project: "Observatory", Title: "Map Craters"})
	for _, query := range []string{"CLAUDE", "OBSERVATORY", "MAP craters"} {
		if !strings.Contains(text, SessionFilterQuery(query)) {
			t.Errorf("filter text %q does not match %q", text, query)
		}
	}
}

func TestCleanTimelineTextRemovesEmbeddedHardNoise(t *testing.T) {
	value := "Keep this line\n<system-reminder>hidden metadata</system-reminder>\nWarmup\nAnd this line"
	if got := CleanTimelineText(value); got != "Keep this line\nAnd this line" {
		t.Fatalf("CleanTimelineText() = %q", got)
	}
}

func TestCleanTimelineTextKeepsParagraphsAndIndentation(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{
			name:  "paragraph break survives",
			value: "First paragraph.\n\nSecond paragraph.",
			want:  "First paragraph.\n\nSecond paragraph.",
		},
		{
			name:  "indentation survives, trailing blanks do not",
			value: "Steps:\n\n  - nested item\n\ttabbed line   \n\n",
			want:  "Steps:\n\n  - nested item\n\ttabbed line",
		},
		{
			name:  "blank runs left by a removed block collapse to one",
			value: "Before\n\n<system-reminder>hidden</system-reminder>\n\nAfter",
			want:  "Before\n\nAfter",
		},
		{
			name:  "whitespace-only text stays hard noise",
			value: "\n   \n\t\n",
			want:  "",
		},
		{
			name:  "uppercase tag",
			value: "Before <SYSTEM-REMINDER>hidden</System-Reminder> after",
			want:  "Before  after",
		},
		{
			name:  "letters with shorter lowercase forms",
			value: "İstanbul 5 Ω <system-reminder>hidden</system-reminder> after",
			want:  "İstanbul 5 Ω  after",
		},
		{
			name:  "letters with longer lowercase forms",
			value: strings.Repeat("Ⱥ", 50) + "<system-reminder>hidden</system-reminder> after",
			want:  strings.Repeat("Ⱥ", 50) + " after",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := CleanTimelineText(testCase.value); got != testCase.want {
				t.Fatalf("CleanTimelineText() = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestToolDuration(t *testing.T) {
	start := time.Unix(100, 0)
	end := start.Add(time.Second)
	if ToolDuration(start, end) != time.Second || ToolDuration(end, start) != 0 || ToolDuration(time.Time{}, end) != 0 || ToolDuration(start, time.Time{}) != 0 {
		t.Fatal("only ordered, complete timestamp pairs yield a duration")
	}
}
