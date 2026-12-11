package claude

import (
	"testing"

	"github.com/motoki317/agtlog/internal/model"
)

func TestDeduplicatePrefersNonSidechainRecord(t *testing.T) {
	records := []usageRecord{
		{MessageID: "message-a", RequestID: "request-a", IsSidechain: true, Usage: model.Usage{InputTokens: 20}},
		{MessageID: "message-a", RequestID: "request-a", Usage: model.Usage{InputTokens: 10}},
	}

	got, err := deduplicateContext(t.Context(), records)
	if err != nil || len(got) != 1 || got[0].IsSidechain {
		t.Fatalf("deduplicateContext() = %#v, %v, want one non-sidechain record", got, err)
	}
}

func TestDeduplicatePrefersHigherTokenTotal(t *testing.T) {
	records := []usageRecord{
		{MessageID: "message-a", RequestID: "request-a", Usage: model.Usage{InputTokens: 10}},
		{MessageID: "message-a", RequestID: "request-a", Usage: model.Usage{InputTokens: 20}},
	}

	got, err := deduplicateContext(t.Context(), records)
	if err != nil || len(got) != 1 || got[0].Usage.InputTokens != 20 {
		t.Fatalf("deduplicateContext() = %#v, %v, want higher-token record", got, err)
	}
}

func TestDeduplicatePrefersRecordWithSpeed(t *testing.T) {
	records := []usageRecord{
		{MessageID: "message-a", RequestID: "request-a", Usage: model.Usage{InputTokens: 10}},
		{MessageID: "message-a", RequestID: "request-a", Usage: model.Usage{InputTokens: 10, Speed: "fast"}},
	}

	got, err := deduplicateContext(t.Context(), records)
	if err != nil || len(got) != 1 || got[0].Usage.Speed != "fast" {
		t.Fatalf("deduplicateContext() = %#v, %v, want record with speed", got, err)
	}
}

func TestDeduplicateUsesSidechainFallbackWhenRequestIDDiffers(t *testing.T) {
	records := []usageRecord{
		{MessageID: "message-a", IsSidechain: true, Usage: model.Usage{InputTokens: 20}},
		{MessageID: "message-a", RequestID: "request-a", Usage: model.Usage{InputTokens: 10}},
	}

	got, err := deduplicateContext(t.Context(), records)
	if err != nil || len(got) != 1 || got[0].IsSidechain || got[0].RequestID != "request-a" {
		t.Fatalf("deduplicateContext() = %#v, %v, want one non-sidechain request-a record", got, err)
	}
}

func TestDeduplicateKeepsDistinctNonemptyRequestIDs(t *testing.T) {
	records := []usageRecord{
		{MessageID: "message-a", RequestID: "request-a"},
		{MessageID: "message-a", RequestID: "request-b"},
	}

	if got, err := deduplicateContext(t.Context(), records); err != nil || len(got) != 2 {
		t.Fatalf("deduplicateContext() = %#v, %v, want two distinct requests", got, err)
	}
}

func TestDeduplicateNeverMergesRecordsWithoutMessageID(t *testing.T) {
	records := []usageRecord{{RequestID: "request-a"}, {RequestID: "request-a"}}

	if got, err := deduplicateContext(t.Context(), records); err != nil || len(got) != 2 {
		t.Fatalf("deduplicateContext() = %#v, %v, want two records", got, err)
	}
}
