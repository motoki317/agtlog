package freehand

import (
	"testing"

	"github.com/motoki317/agtlog/internal/model"
)

func TestUserTextStripsOnlyLeadingContext(t *testing.T) {
	for _, test := range []struct{ raw, want string }{
		{"<context>project notes</context>\n\n Check the relay. ", "Check the relay."},
		{"Here is a literal </context> marker.", "Here is a literal </context> marker."},
		{"<context>unfinished", ""},
		{"After this: <context>example</context>", "After this: <context>example</context>"},
	} {
		if got := userText(test.raw); got != test.want {
			t.Errorf("userText(%q) = %q, want %q", test.raw, got, test.want)
		}
	}
}

func TestModelCallUsage(t *testing.T) {
	record := journalRecord{Kind: "model_call", Model: "rated-model", RequestModel: "requested-model",
		InputTokens: 80, CachedTokens: 30, CacheWriteTokens: 10, OutputTokens: 12}
	want := model.Usage{Model: "rated-model", InputTokens: 70, CacheReadTokens: 30,
		CacheCreation5mTokens: 10, OutputTokens: 12, InputIncludesCacheRead: true}
	if got, ok := record.usage(); !ok || got != want || got.PromptTokens() != 80 || got.TotalTokens() != 92 {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
	record.Model = ""
	want.Model = record.RequestModel
	if got, ok := record.usage(); !ok || got != want {
		t.Fatalf("usage without response model = %+v, want %+v", got, want)
	}
}

func TestAPIErrorSignals(t *testing.T) {
	for _, test := range []struct {
		record journalRecord
		want   bool
	}{
		{journalRecord{Kind: "turn_end", Status: "error"}, true},
		{journalRecord{Kind: "finish", Status: "error"}, true},
		{journalRecord{Kind: "transcript_revert"}, true},
		{journalRecord{Kind: "turn_end", Status: "replied"}, false},
		{journalRecord{Kind: "tool_result", ExitCode: 1}, false},
		{journalRecord{Kind: "tool_error"}, false},
	} {
		if got := test.record.hasAPIError(); got != test.want {
			t.Errorf("hasAPIError for %q, status %q, exit %d = %t, want %t",
				test.record.Kind, test.record.Status, test.record.ExitCode, got, test.want)
		}
	}
}
