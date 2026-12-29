package freehand

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/model"
)

type journalRecord struct {
	Kind        string   `json:"kind"`
	TS          *float64 `json:"ts"`
	Status      string   `json:"status"`
	Text        string   `json:"text"`
	ContextOnly bool     `json:"context_only"`

	Tool     string  `json:"tool"`
	Args     string  `json:"args"`
	Output   string  `json:"output"`
	ExitCode int     `json:"exit_code"`
	Killed   bool    `json:"killed"`
	Duration float64 `json:"duration_s"`
	Error    string  `json:"error"`

	Model            string `json:"model"`
	RequestModel     string `json:"request_model"`
	Purpose          string `json:"purpose"`
	InputTokens      int64  `json:"input_tokens"`
	CachedTokens     int64  `json:"cached_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	OutputTokens     int64  `json:"output_tokens"`

	When           string          `json:"when"`
	ItemsBefore    int64           `json:"items_before"`
	ItemsAfter     int64           `json:"items_after"`
	TokensBefore   int64           `json:"tokens_before"`
	TokensAfterEst int64           `json:"tokens_after_est"`
	CompactTokens  int64           `json:"estimated_tokens_after"`
	Users          int64           `json:"users"`
	Details        json.RawMessage `json:"details"`
	Before         string          `json:"before"`
	After          string          `json:"after"`
}

func (rec journalRecord) timestamp() time.Time {
	if rec.TS == nil {
		return time.Time{}
	}
	seconds, fraction := math.Modf(*rec.TS)
	return time.Unix(int64(seconds), int64(math.Round(fraction*1000))*int64(time.Millisecond)).UTC()
}

func (rec journalRecord) usage() (model.Usage, bool) {
	name := rec.Model
	if name == "" {
		name = rec.RequestModel
	}
	usage := model.Usage{
		Model: name, InputTokens: rec.InputTokens,
		OutputTokens: rec.OutputTokens, CacheCreation5mTokens: rec.CacheWriteTokens,
		CacheReadTokens: rec.CachedTokens, InputIncludesCacheRead: true,
	}
	if !usage.Valid() || rec.CacheWriteTokens > rec.InputTokens || rec.CachedTokens > rec.InputTokens-rec.CacheWriteTokens {
		return model.Usage{}, false
	}
	usage.InputTokens -= rec.CacheWriteTokens
	return usage, true
}

func (rec journalRecord) hasAPIError() bool {
	switch rec.Kind {
	case "transcript_revert", "image_strip", "reasoning_strip":
		return true
	case "turn_end", "finish":
		return rec.Status == "error"
	default:
		return false
	}
}

func modelCallID(line []byte) string {
	digest := sha256.Sum256(line)
	return hex.EncodeToString(digest[:])
}

func userText(text string) string {
	if strings.HasPrefix(text, "<context>") {
		_, text, _ = strings.Cut(text, "</context>")
	}
	return strings.TrimSpace(text)
}
