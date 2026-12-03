package agy

import (
	"testing"

	"github.com/motoki317/agtlog/internal/model"
)

func TestUserRequest(t *testing.T) {
	for _, test := range []struct{ name, content, want string }{
		{"wrapped", " \n<USER_REQUEST>\nCheck the relay.\nThen report back.\n</USER_REQUEST>\n<ADDITIONAL_METADATA>harness</ADDITIONAL_METADATA>", "Check the relay.\nThen report back."},
		{"plain", "  Exact plain prompt.\n", "  Exact plain prompt.\n"},
		{"incomplete wrapper", "<USER_REQUEST>Unclosed prompt", "<USER_REQUEST>Unclosed prompt"},
		{"nested in text", "Quote <USER_REQUEST>verbatim</USER_REQUEST>", "Quote <USER_REQUEST>verbatim</USER_REQUEST>"},
		{"empty", "<USER_REQUEST>\n</USER_REQUEST>", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := userRequest(test.content); got != test.want {
				t.Fatalf("userRequest = %q, want %q", got, test.want)
			}
		})
	}
}

func TestStepUsage(t *testing.T) {
	step := transcriptStep{Model: "gemini-4-hydrogen-tiered-high", InputTokens: 8, CacheReadTokens: 20, OutputTokens: 4}
	want := model.Usage{Model: step.Model, InputTokens: 8, CacheReadTokens: 20, OutputTokens: 4}
	if got := step.usage(); got != want || got.PromptTokens() != 28 || got.TotalTokens() != 32 {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
}
