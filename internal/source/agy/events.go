package agy

import (
	"context"
	"strconv"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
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
				call.Kind, call.ToolName = model.EventToolCall, tool.Name
				call.CallID = toolCallID(step.Index, index)
				call.ToolInput, call.Detail = tool.presentation()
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

func (tool toolCall) presentation() (string, *model.ToolDetail) {
	switch tool.Name {
	case "run_command":
		var args struct{ CommandLine string }
		if jsonl.Unmarshal(tool.Args, &args) == nil && args.CommandLine != "" {
			command := model.ElideEncrypted(args.CommandLine)
			first, _, _ := strings.Cut(command, "\n")
			return first, &model.ToolDetail{Input: command}
		}
	case "edit_file":
		if path, diff, ok := tool.editDiff(); ok {
			return path, &model.ToolDetail{Input: path, Diff: diff}
		}
	}
	input := model.ElideEncrypted(string(tool.Args))
	return input, &model.ToolDetail{Input: sourceinternal.PrettyToolInput(input)}
}

func (tool toolCall) editDiff() (string, string, bool) {
	type edit struct{ Target, Replacement *string }
	var args struct {
		Path string
		edit
		Edits []edit
	}
	if jsonl.Unmarshal(tool.Args, &args) != nil || args.Path == "" {
		return "", "", false
	}
	if args.Edits == nil {
		args.Edits = []edit{args.edit}
	}
	var diff strings.Builder
	for i, e := range args.Edits {
		if e.Target == nil || e.Replacement == nil {
			return "", "", false
		}
		if i > 0 {
			diff.WriteString("\n\n")
		}
		diff.WriteString(sourceinternal.ReplacementDiff(*e.Target, *e.Replacement))
	}
	return model.ElideEncrypted(args.Path), diff.String(), diff.Len() > 0
}
