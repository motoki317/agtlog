package sourceinternal

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
)

func PrettyToolInput(input string) string {
	if bounded := model.BoundedDetailText(input); bounded != input {
		return input
	}
	raw := bytes.TrimSpace([]byte(input))
	if !jsonNestingWithin(raw, 32) {
		return input
	}
	var formatted bytes.Buffer
	if json.Indent(&formatted, raw, "", "  ") == nil {
		return formatted.String()
	}
	return input
}

func jsonNestingWithin(input []byte, limit int) bool {
	depth := 0
	inString := false
	escaped := false
	for _, char := range input {
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if char == '\\' {
				escaped = true
			} else if char == '"' {
				inString = false
			}
			continue
		}
		switch char {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > limit {
				return false
			}
		case '}', ']':
			depth--
		}
	}
	return true
}

func ReplacementDiff(oldText, newText string) string {
	var output strings.Builder
	if oldText != "" {
		writePrefixedLines(&output, '-', model.ElideEncrypted(oldText))
	}
	if newText != "" {
		if oldText != "" {
			output.WriteByte('\n')
		}
		writePrefixedLines(&output, '+', model.ElideEncrypted(newText))
	}
	return output.String()
}

func writePrefixedLines(output *strings.Builder, prefix rune, text string) {
	output.WriteRune(prefix)
	for _, char := range text {
		output.WriteRune(char)
		if char == '\n' {
			output.WriteRune(prefix)
		}
	}
}
