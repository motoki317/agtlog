package claude

import (
	"context"

	"github.com/motoki317/agtlog/internal/model"
)

type usageRecord struct {
	MessageID   string
	RequestID   string
	IsSidechain bool
	Usage       model.Usage
	Unix        int64 `json:",omitempty"`
	head        int
	fallback    bool
}

func deduplicateContext(ctx context.Context, records []usageRecord) ([]usageRecord, error) {
	out := make([]usageRecord, 0, len(records))
	indices := make(map[[2]string]int)
	firstByMessage := make(map[string]int)
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if record.MessageID == "" {
			out = append(out, record)
			continue
		}
		key := [2]string{record.MessageID, record.RequestID}
		index, exists := indices[key]
		if !exists && record.RequestID == "" {
			index, exists = firstByMessage[record.MessageID]
		}
		if !exists && record.RequestID != "" {
			if candidate, ok := firstByMessage[record.MessageID]; ok && out[candidate].RequestID == "" {
				index, exists = candidate, true
			}
		}
		if !exists {
			indices[key] = len(out)
			if _, ok := firstByMessage[record.MessageID]; !ok {
				firstByMessage[record.MessageID] = len(out)
			}
			out = append(out, record)
			continue
		}
		current := out[index]
		if betterRecord(record, current) {
			out[index] = record
		}
		// Streaming updates the bill but keeps the first visible block as the head.
		if !current.fallback {
			out[index].head, out[index].fallback = current.head, false
		} else if !record.fallback {
			out[index].head, out[index].fallback = record.head, false
		}
		indices[key] = index
	}
	return out, nil
}

func betterRecord(candidate, current usageRecord) bool {
	if candidate.IsSidechain != current.IsSidechain {
		return !candidate.IsSidechain
	}
	if candidate.Usage.TotalTokens() != current.Usage.TotalTokens() {
		return candidate.Usage.TotalTokens() > current.Usage.TotalTokens()
	}
	return candidate.Usage.Speed != "" && current.Usage.Speed == ""
}
