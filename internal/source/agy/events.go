package agy

import (
	"context"
	"strconv"

	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

func (s Source) LoadNodeEvents(ctx context.Context, session *model.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	conversation, err := locateConversation(session.Path)
	if err != nil {
		return err
	}
	root, err := conversation.open()
	if err != nil {
		return err
	}
	defer root.Close()

	var events []model.Event
	var callEvents []int
	spawnedByCall := make(map[string]*model.Session, len(session.Subagents))
	for _, child := range session.Subagents {
		if child.SpawnCallID != "" && spawnedByCall[child.SpawnCallID] == nil {
			spawnedByCall[child.SpawnCallID] = child
		}
	}
	_, err = readTranscript(ctx, root, session.SourceSize, func(step transcriptStep, answered *toolCallRef, line []byte, offset int64) {
		base := model.Event{
			Timestamp: step.timestamp(), Model: step.Model,
			RecordRef: jsonl.RecordRef(session.Path, offset, line),
		}
		switch step.Type {
		case userInput:
			base.Kind, base.Text = model.EventUser, model.CleanMessageText(userRequest(step.Content))
		case systemMessage:
			base.Kind, base.Text, base.Harness = model.EventUser, model.CleanMessageText(step.Content), true
		case plannerResponse:
			if step.Thinking != "" {
				thinking := base
				thinking.Kind, thinking.Text = model.EventThinking, model.ElideEncrypted(step.Thinking)
				events = append(events, thinking)
			}
			if text := model.CleanMessageText(step.Content); text != "" {
				assistant := base
				assistant.Kind, assistant.Text = model.EventAssistantText, text
				events = append(events, assistant)
			}
			for index, tool := range step.ToolCalls {
				call := base
				call.Kind, call.ToolName, call.ToolInput = model.EventToolCall, tool.Name, model.ElideEncrypted(string(tool.Args))
				call.CallID = toolCallID(step.Index, index)
				call.Detail = &model.ToolDetail{Input: call.ToolInput}
				if child := spawnedByCall[call.CallID]; tool.Name == invokeSubagent && child != nil {
					call.Kind, call.AgentID, call.Subagent = model.EventSubagent, child.ID, child
					delete(spawnedByCall, call.CallID)
				}
				callEvents = append(callEvents, len(events))
				events = append(events, call)
			}
			if step.Status == "CANCELED" {
				canceled := base
				canceled.Kind, canceled.Text = model.EventSystem, "Canceled"
				events = append(events, canceled)
			}
			usage, ok := step.usage()
			if !ok {
				return
			}
			base.Kind, base.Text, base.Usage = model.EventUsage, "Model call", &usage
			s.priceEvent(&base)
		case genericResult:
			base.Kind = model.EventToolResult
			output := step.Content
			base.Text = step.resultSummary()
			if step.Error != "" && output != step.Error {
				if output == "" {
					output = step.Error
				} else {
					output = step.Error + "\n" + output
				}
			}
			output = model.ElideEncrypted(output)
			if answered != nil {
				call := &events[callEvents[answered.ordinal]]
				base.CallID, base.ToolName = call.CallID, call.ToolName
				call.ResultSummary, call.Detail.Output = base.Text, output
				call.Duration = model.ToolDuration(call.Timestamp, base.Timestamp)
			} else {
				base.Detail = &model.ToolDetail{Output: output}
			}
		case errorMessage:
			base.Kind, base.Text = model.EventSystem, step.Error
			if base.Text == "" {
				base.Text = step.Content
			}
			base.Text = model.ElideEncrypted(base.Text)
		default:
			return
		}
		events = append(events, base)
	})
	if err != nil {
		return err
	}
	session.Events = events
	return nil
}

func (s Source) priceEvent(event *model.Event) {
	priced, breakdown, ok := s.calculator.PriceAgyRequest(*event.Usage)
	event.Cost, event.Priced, event.CostEstimated = breakdown, ok, priced.Estimated
	if len(priced.EstimatedRates) != 0 {
		event.PricingModel = priced.EstimatedRates[0].PricingModel
	}
}

func (step transcriptStep) resultSummary() string {
	switch step.Status {
	case "CANCELED":
		return "Canceled"
	case "ERROR":
		return "Error"
	}
	if code, err := strconv.Atoi(string(step.ExitCode)); err == nil {
		return "Exit " + strconv.Itoa(code)
	}
	return "Completed"
}
