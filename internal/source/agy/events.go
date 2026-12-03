package agy

import (
	"context"
	"crypto/sha256"

	"github.com/motoki317/agtlog/internal/model"
)

func (s Source) LoadEvents(ctx context.Context, session *model.Session) error {
	if err := s.LoadNodeEvents(ctx, session); err != nil {
		return err
	}
	for _, child := range session.Subagents {
		if err := s.LoadEvents(ctx, child); err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return ctx.Err()
}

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
	_, err = readTranscript(ctx, root, session.SourceSize, func(step transcriptStep, answered *toolCallRef, line []byte, offset, length int64) {
		base := model.Event{
			Timestamp: step.timestamp(), Model: step.Model,
			RecordRef: model.RecordRef{Path: session.Path, Offset: offset, Length: length, Digest: sha256.Sum256(line)},
		}
		switch step.Type {
		case userInput:
			base.Kind, base.Text = model.EventUser, userRequest(step.Content)
		case systemMessage:
			base.Kind, base.Text, base.Harness = model.EventUser, step.Content, true
		case plannerResponse:
			if step.Thinking != "" {
				thinking := base
				thinking.Kind, thinking.Text = model.EventThinking, step.Thinking
				events = append(events, thinking)
			}
			if step.Content != "" {
				assistant := base
				assistant.Kind, assistant.Text = model.EventAssistantText, step.Content
				events = append(events, assistant)
			}
			for index, tool := range step.ToolCalls {
				call := base
				call.Kind, call.ToolName, call.ToolInput = model.EventToolCall, tool.Name, string(tool.Args)
				call.CallID = toolCallID(step.Index, index)
				call.Detail = &model.ToolDetail{Input: call.ToolInput}
				if child := spawnedByCall[call.CallID]; tool.Name == invokeSubagent && child != nil {
					call.Kind, call.AgentID, call.Subagent = model.EventSubagent, child.ID, child
					delete(spawnedByCall, call.CallID)
				}
				callEvents = append(callEvents, len(events))
				events = append(events, call)
			}
			base.Kind, base.Text, base.Usage = model.EventUsage, "Model call", new(step.usage())
			s.priceEvent(&base)
		case genericResult:
			base.Kind = model.EventToolResult
			output := step.Content
			base.Text = "Completed"
			if step.Status == "ERROR" {
				base.Text = "Error"
				if step.Error != "" {
					if output == "" || output == step.Error {
						output = step.Error
					} else {
						output = step.Error + "\n" + output
					}
				}
			}
			if answered != nil {
				call := &events[callEvents[answered.ordinal]]
				base.CallID, base.ToolName = call.CallID, call.ToolName
				call.ResultSummary, call.Detail.Output = base.Text, output
			} else {
				base.Detail = &model.ToolDetail{Output: output}
			}
		case errorMessage:
			base.Kind, base.Text = model.EventSystem, step.Error
			if base.Text == "" {
				base.Text = step.Content
			}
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
