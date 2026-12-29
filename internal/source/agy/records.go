package agy

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/model"
)

const (
	userInput       = "USER_INPUT"
	systemMessage   = "SYSTEM_MESSAGE"
	plannerResponse = "PLANNER_RESPONSE"
	genericResult   = "GENERIC"
	errorMessage    = "ERROR_MESSAGE"
	invokeSubagent  = "invoke_subagent"
)

type transcriptStep struct {
	Index           int             `json:"step_index"`
	Type            string          `json:"type"`
	Status          string          `json:"status"`
	ExitCode        json.RawMessage `json:"exit_code"`
	CreatedAt       string          `json:"created_at"`
	Content         string          `json:"content"`
	Error           string          `json:"error"`
	Thinking        string          `json:"thinking"`
	ToolCalls       []toolCall      `json:"tool_calls"`
	Model           string          `json:"model"`
	InputTokens     int64           `json:"input_tokens"`
	CacheReadTokens int64           `json:"cache_read_tokens"`
	OutputTokens    int64           `json:"output_tokens"`
}

type toolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type toolCallRef struct {
	stepIndex int
	position  int
	ordinal   int
	name      string
}

func toolCallID(stepIndex, position int) string {
	return fmt.Sprintf("%d:%d", stepIndex, position)
}

func (step transcriptStep) timestamp() time.Time {
	stamp, _ := time.Parse(time.RFC3339Nano, step.CreatedAt)
	return stamp
}

func (step transcriptStep) message() string {
	switch step.Type {
	case userInput:
		return userRequest(step.Content)
	case systemMessage, plannerResponse:
		return step.Content
	default:
		return ""
	}
}

func (step transcriptStep) usage() (model.Usage, bool) {
	usage := model.Usage{
		Model: step.Model, InputTokens: step.InputTokens, CacheReadTokens: step.CacheReadTokens,
		OutputTokens: step.OutputTokens,
	}
	return usage, usage.Valid()
}

func userRequest(content string) string {
	body, wrapped := strings.CutPrefix(strings.TrimSpace(content), "<USER_REQUEST>")
	request, _, closed := strings.Cut(body, "</USER_REQUEST>")
	if wrapped && closed {
		return strings.TrimSpace(request)
	}
	return content
}
