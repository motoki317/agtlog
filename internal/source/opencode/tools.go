package opencode

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

func (t *transcript) toolPart(e model.Event, p content, data []byte) {
	var part struct {
		State struct {
			Status, Output string
			Time           struct{ Start, End int64 }
			Input, Error   json.RawMessage
			Content        []attachment
			Metadata       struct {
				Exit  *int
				Diff  string
				Files []struct{ Patch string }
			}
		}
	}
	_ = jsonl.Unmarshal(data, &part)
	s := part.State
	e.Timestamp = timestamp(cmp.Or(p.Time.Ran, s.Time.Start, p.Time.Created))
	var args struct{ Command, Path, FilePath, Content, Description string }
	_ = jsonl.Unmarshal(s.Input, &args)
	input := model.ElideEncrypted(string(s.Input))
	e.ToolInput = input
	detail := &model.ToolDetail{Input: sourceinternal.PrettyToolInput(input)}
	if (e.ToolName == "shell" || e.ToolName == "bash") && args.Command != "" {
		detail.Input = model.ElideEncrypted(args.Command)
		e.ToolInput, _, _ = strings.Cut(detail.Input, "\n")
	} else if e.Kind == model.EventSubagent && args.Description != "" {
		e.ToolInput = model.ElideEncrypted(args.Description)
	} else if path := cmp.Or(args.Path, args.FilePath); path != "" {
		e.ToolInput = model.ElideEncrypted(path)
	}
	var patches []string
	for _, f := range s.Metadata.Files {
		if f.Patch != "" {
			patches = append(patches, f.Patch)
		}
	}
	detail.Diff = model.ElideEncrypted(cmp.Or(strings.Join(patches, "\n"), s.Metadata.Diff))
	if detail.Diff == "" && e.ToolName == "write" {
		detail.Diff = sourceinternal.ReplacementDiff("", args.Content)
	}
	var output []string
	if _, text := errorText(s.Error); text != "" {
		output = append(output, text)
	}
	if s.Output != "" {
		output = append(output, s.Output)
	}
	for _, c := range s.Content {
		switch c.Type {
		case "text":
			output = append(output, c.Text)
		case "file":
			output = append(output, c.label())
		}
	}
	detail.Output = model.ElideEncrypted(strings.Join(output, "\n"))
	e.Detail = detail
	switch s.Status {
	case "completed":
		e.ResultSummary = "Completed"
		if exit := s.Metadata.Exit; exit != nil {
			e.ResultSummary = "Exit " + strconv.Itoa(*exit)
		}
	case "error":
		e.ResultSummary = "Error"
	}
	if e.Kind != model.EventSubagent {
		e.Kind = model.EventToolCall
	}
	end := timestamp(cmp.Or(p.Time.Completed, s.Time.End))
	e.Duration = model.ToolDuration(e.Timestamp, end)
	t.emit(e)
	if e.ResultSummary != "" {
		t.emit(model.Event{
			Kind: model.EventToolResult, CallID: e.CallID, ToolName: e.ToolName,
			Timestamp: end, Text: e.ResultSummary, Duration: e.Duration, RecordRef: e.RecordRef,
		})
	}
}
