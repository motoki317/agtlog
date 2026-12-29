package freehand

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/logfile"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

func (s Source) LoadNodeEvents(ctx context.Context, session *model.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := openSession(session.Path)
	if err != nil {
		return err
	}
	defer root.Close()

	var events []model.Event
	pending := -1
	var command string
	_, err = readJournal(ctx, root, session.SourceSize, func(rec journalRecord, line []byte, offset int64) {
		event := model.Event{
			Timestamp: rec.timestamp(), Text: rec.Text,
			ContextBefore: rec.TokensBefore, ContextAfter: rec.tokensAfter(),
		}
		switch rec.Kind {
		case "user":
			pending = -1
			event.Kind, event.Harness = model.EventUser, rec.ContextOnly
			if !rec.ContextOnly {
				event.Text = userText(rec.Text)
			}
		case "assistant":
			pending = -1
			event.Kind = model.EventAssistantText
		case "reasoning":
			event.Kind = model.EventThinking
		case "tool_call":
			event.Kind, event.ToolName, event.CallID = model.EventToolCall, rec.Tool, strconv.FormatInt(offset, 10)
			command = rec.toolInput()
			event.ToolInput = model.ElideEncrypted(command)
			event.Detail = &model.ToolDetail{Input: event.ToolInput}
			pending = len(events)
		case "tool_result", "tool_error":
			if pending < 0 || events[pending].ToolName != rec.Tool {
				return
			}
			call := &events[pending]
			pending = -1
			event.Kind, event.ToolName, event.CallID = model.EventToolResult, rec.Tool, call.CallID
			event.Text = rec.resultSummary()
			event.Duration = time.Duration(rec.Duration * float64(time.Second))
			call.ResultSummary, call.Duration = event.Text, event.Duration
			if rec.Kind == "tool_error" {
				call.Detail.Output = rec.Error
			} else {
				call.Detail.Output = readToolOutput(root, rec.Output, command)
			}
			call.Detail.Output = model.ElideEncrypted(call.Detail.Output)
		case "model_call":
			event.Kind, event.Text = model.EventUsage, "Model call"
			if rec.Purpose == "compaction" {
				event.Text = "Compaction call"
			}
			usage, ok := rec.usage()
			if !ok {
				return
			}
			event.Model, event.Usage = usage.Model, &usage
			_, event.Cost, event.Priced = s.calculator.PriceRequest(usage)
		case "compaction":
			event.Kind, event.CompactTrigger = model.EventCompact, "auto"
			event.Text = rec.tokenChange()
		default:
			text := rec.systemText()
			if text == "" {
				return
			}
			if rec.Kind == "rewind" || rec.Kind == "interrupt" {
				pending = -1
			}
			event.Kind, event.Text = model.EventSystem, text
		}
		if event.Kind == model.EventUser || event.Kind == model.EventAssistantText {
			event.Text = model.CleanMessageText(event.Text)
		} else {
			event.Text = model.ElideEncrypted(event.Text)
		}
		event.RecordRef = jsonl.RecordRef(session.Path, offset, line)
		events = append(events, event)
	})
	if err != nil {
		return err
	}
	session.Events = events
	return nil
}

func (rec journalRecord) toolInput() string {
	var args struct {
		Command string `json:"command"`
	}
	if rec.Tool == "bash" && jsonl.Unmarshal([]byte(rec.Args), &args) == nil && args.Command != "" {
		return args.Command
	}
	return rec.Args
}

func (rec journalRecord) resultSummary() string {
	switch {
	case rec.Kind == "tool_error":
		return "Tool error"
	case rec.Killed:
		return "Killed"
	default:
		return fmt.Sprintf("Exit %d", rec.ExitCode)
	}
}

func (rec journalRecord) systemText() string {
	switch rec.Kind {
	case "transcript_edit":
		actor := "model"
		if rec.When == "between turns" {
			actor = "user"
		}
		return fmt.Sprintf("Context edit by %s\nItems: %d → %d\n%s", actor, rec.ItemsBefore, rec.ItemsAfter, rec.tokenChange())
	case "rewind":
		return fmt.Sprintf("Rewind · kept %d user turns", rec.Users)
	case "interrupt":
		return "Interrupted"
	case "refusal":
		return withDetails("Model refusal", string(rec.Details))
	case "transcript_revert":
		return withDetails("Transcript reverted", rec.Error)
	case "compaction_failed":
		return withDetails("Compaction failed", rec.Error)
	case "api_switch":
		return fmt.Sprintf("API switch\n%s → %s (%s)", rec.Before, rec.After, rec.Model)
	default:
		return ""
	}
}

func withDetails(label, details string) string {
	if details == "" {
		return label
	}
	return label + "\n" + details
}

func (rec journalRecord) tokensAfter() int64 { return cmp.Or(rec.TokensAfterEst, rec.CompactTokens) }

func (rec journalRecord) tokenChange() string {
	count := func(tokens int64) string {
		if tokens == 0 {
			return "unknown"
		}
		return strconv.FormatInt(tokens, 10)
	}
	return fmt.Sprintf("Context tokens: %s → %s (estimated)", count(rec.TokensBefore), count(rec.tokensAfter()))
}

var toolOutputDir = filepath.Join("log", "outputs")

func readToolOutput(root *os.Root, path, command string) string {
	sessionDir, ok := strings.CutSuffix(filepath.Dir(path), string(filepath.Separator)+toolOutputDir)
	if !ok || filepath.Base(sessionDir) != filepath.Base(root.Name()) {
		return ""
	}
	file, info, err := logfile.OpenRegular(root, filepath.Join(toolOutputDir, filepath.Base(path)))
	if err != nil {
		return ""
	}
	defer file.Close()
	output, err := io.ReadAll(io.LimitReader(file, min(info.Size(), jsonl.MaxLineBytes)))
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToValidUTF8(string(output), "�"), "$ "+command+"\n")
}
