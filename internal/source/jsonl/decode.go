package jsonl

import (
	jsoniter "github.com/json-iterator/go"
)

// Parsers decode a record several times. encoding/json revalidates even multi-megabyte
// tool outputs on each pass.
var decoder = jsoniter.ConfigCompatibleWithStandardLibrary

// Unmarshal leaves fields after a type mismatch unset, unlike encoding/json.
// Use json.RawMessage for variable shapes and decode them where the shape is known.
func Unmarshal(data []byte, value any) error {
	return decoder.Unmarshal(data, value)
}
