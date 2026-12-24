package claude

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

type memoryParts struct {
	data   map[string][]byte
	stores map[string]int
}

func newMemoryParts() *memoryParts {
	return &memoryParts{data: make(map[string][]byte), stores: make(map[string]int)}
}

func (m *memoryParts) load(path string) ([]byte, bool) {
	data, ok := m.data[path]
	return data, ok
}

func (m *memoryParts) store(path string, part any) {
	data, err := json.Marshal(part)
	if err != nil {
		panic(err)
	}
	m.data[path] = data
	m.stores[path]++
}

func appendPartRecord(t *testing.T, path string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString("\n" + `{"type":"assistant","timestamp":"2026-06-07T08:09:10Z","requestId":"cache-request","message":{"id":"cache-message","model":"claude-opus-4-8","usage":{"input_tokens":7,"output_tokens":3},"content":[{"type":"text","text":"Cache verification"}]}}` + "\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("append record: write = %v, close = %v", writeErr, closeErr)
	}
}

func assertPartsParity(t *testing.T, parser Parser, path string, parts *memoryParts) *model.Session {
	t.Helper()
	return assertPartsParityWithCache(t, parser, path, partCache{load: parts.load, store: parts.store})
}

func assertResumedPartsParity(t *testing.T, parser Parser, path string, parts *memoryParts) *model.Session {
	t.Helper()
	previous := new(filePart)
	if err := jsonl.Unmarshal(parts.data[path], previous); err != nil {
		t.Fatal(err)
	}
	memory := map[string]any{path: previous}
	session := assertPartsParityWithCache(t, parser, path, partCache{memory: memory, load: parts.load, store: parts.store})
	if part, ok := memory[path].(*filePart); !ok || part.Accumulator != previous.Accumulator {
		t.Fatal("cached part did not resume")
	}
	return session
}

func assertPartsParityWithCache(t *testing.T, parser Parser, path string, parts partCache) *model.Session {
	t.Helper()
	want, err := parser.ParseContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := parser.parseSummary(context.Background(), path, nil, parts)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		t.Fatalf("part parse differs from full parse:\ngot %s\nwant %s", gotJSON, wantJSON)
	}
	return got
}

func TestPartCacheFixtureParity(t *testing.T) {
	err := filepath.WalkDir("testdata", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".jsonl" {
			return err
		}
		relative, err := filepath.Rel("testdata", path)
		if err != nil {
			return err
		}
		t.Run(relative, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.CopyFS(dir, os.DirFS("testdata")); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, relative)
			childPath := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", "agent-cache-child.jsonl")
			if err := os.MkdirAll(filepath.Dir(childPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(childPath, []byte(`{"type":"user","agentId":"cache-child","message":{"content":"Check the cache"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			parser, parts := testParser(), newMemoryParts()
			assertPartsParity(t, parser, path, parts)
			assertPartsParity(t, parser, path, parts)
			for file, count := range parts.stores {
				if count != 1 {
					t.Fatalf("warm parse stored %s %d times, want once", file, count)
				}
			}
			appendPartRecord(t, childPath)
			assertPartsParity(t, parser, path, parts)
			appendPartRecord(t, path)
			assertPartsParity(t, parser, path, parts)
			for file, count := range parts.stores {
				want := 1
				if file == path || file == childPath {
					want = 2
				}
				if count != want {
					t.Errorf("stores for %s = %d, want %d", file, count, want)
				}
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPartCacheLegacyParity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-main.jsonl")
	legacyPath := filepath.Join(dir, "agent-legacy.jsonl")
	unrelatedPath := filepath.Join(dir, "agent-unrelated.jsonl")
	for file, line := range map[string]string{
		path:          `{"type":"user","sessionId":"session-main","message":{"content":"Coordinate the survey"}}`,
		legacyPath:    `{"type":"user","sessionId":"session-main","agentId":"legacy","message":{"content":"Inspect the river"}}`,
		unrelatedPath: `{"type":"user","sessionId":"session-other","agentId":"unrelated","message":{"content":"Inspect the mountain"}}`,
	} {
		if err := os.WriteFile(file, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	parser, parts := testParser(), newMemoryParts()
	assertPartsParity(t, parser, path, parts)
	session := assertPartsParity(t, parser, path, parts)
	if len(session.Subagents) != 1 || session.Subagents[0].ID != "legacy" || len(parts.data) != 2 {
		t.Fatalf("legacy session = %#v, parts = %d", session, len(parts.data))
	}
	appendPartRecord(t, legacyPath)
	assertPartsParity(t, parser, path, parts)
	appendPartRecord(t, path)
	assertPartsParity(t, parser, path, parts)
	if err := os.WriteFile(legacyPath, []byte(`{"type":"user","sessionId":"session-other","agentId":"legacy"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if session := assertPartsParity(t, parser, path, parts); len(session.Subagents) != 0 {
		t.Fatal("legacy session ID change retained the child")
	}
}

func TestPartCacheRereadsAssemblyInputs(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "flat-sidecars"))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "subagents", "session-orchard.jsonl")
	childDir := filepath.Join(dir, "subagents", "session-orchard", "subagents")
	parser, parts := testParser(), newMemoryParts()
	assertPartsParity(t, parser, path, parts)
	if err := os.WriteFile(filepath.Join(childDir, "agent-reviewer.meta.json"), []byte(`{"parentAgentId":"east","toolUseId":"new-spawn"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	assertPartsParity(t, parser, path, parts)
	newChild := filepath.Join(childDir, "agent-late.jsonl")
	if err := os.WriteFile(newChild, []byte(`{"type":"user","timestamp":"2026-12-30T12:00:00Z","agentId":"late","message":{"content":"Review late changes"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertPartsParity(t, parser, path, parts)
	if err := os.Remove(newChild); err != nil {
		t.Fatal(err)
	}
	assertPartsParity(t, parser, path, parts)
	for file, count := range parts.stores {
		if count != 1 {
			t.Errorf("assembly change reparsed %s: stores = %d", file, count)
		}
	}
}

func TestPartCacheResumesValidFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "project-alpha"))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session-main.jsonl")
	childPath := filepath.Join(dir, "session-main", "subagents", "agent-scout.jsonl")
	for _, file := range []string{path, childPath} {
		_, previous, err := parseFilePart(context.Background(), file, nil, nil)
		if err != nil || previous == nil {
			t.Fatalf("cold parse: part = %v, error = %v", previous, err)
		}
		if file == path {
			appendPartRecord(t, file)
		} else {
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(file, info.ModTime(), info.ModTime().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		resumed := false
		result, next, err := parseFilePart(context.Background(), file, previous, func() { resumed = true })
		if err != nil || next == nil || !resumed {
			t.Fatalf("resume: part = %v, resumed = %v, error = %v", next, resumed, err)
		}
		got, names, title, err := result.finish(context.Background())
		want, wantNames, wantTitle, wantErr := parseFile(context.Background(), file, partCache{})
		if err != nil || wantErr != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(names, wantNames) || title != wantTitle {
			t.Fatalf("resumed parse differs: %v, %v", err, wantErr)
		}
	}
}

func TestPartCacheDoesNotRewriteTouchedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-touched.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"content":"Survey river"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	parser, parts := testParser(), newMemoryParts()
	assertPartsParity(t, parser, path, parts)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	assertPartsParity(t, parser, path, parts)
	if parts.stores[path] != 1 {
		t.Fatalf("touch rewrote the part: stores = %d, want 1", parts.stores[path])
	}
}

func TestPartCacheRejectsInvalidPayload(t *testing.T) {
	for _, shape := range []string{"size", "session path", "agent", "missing accumulator", "subagents", "workflow map", "head length", "offset", "invalid JSON", "trailing JSON", "legacy part"} {
		t.Run(shape, func(t *testing.T) {
			parser, parts := testParser(), newMemoryParts()
			path := mainFixture()
			assertPartsParity(t, parser, path, parts)
			var part filePart
			if err := json.Unmarshal(parts.data[path], &part); err != nil {
				t.Fatal(err)
			}
			switch shape {
			case "size":
				part.Checkpoint.Size++
			case "session path":
				part.Accumulator.Session.Path += ".other"
			case "agent":
				part.Accumulator.Session.Agent = model.AgentCodex
			case "missing accumulator":
				part.Accumulator = nil
			case "subagents":
				part.Accumulator.Session.Subagents = []*model.Session{{ID: "unexpected-child"}}
			case "workflow map":
				part.Accumulator.WorkflowNames = nil
			case "head length":
				part.Checkpoint.HeadLength = 0
			case "offset":
				part.Checkpoint.ResumeAt = part.Checkpoint.Size + 1
			}
			data, err := json.Marshal(part)
			if err != nil {
				t.Fatal(err)
			}
			if shape == "invalid JSON" {
				data = []byte(`{`)
			} else if shape == "trailing JSON" {
				data = append(data, []byte(`{}`)...)
			} else if shape == "legacy part" {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				session, names, prompt, err := parseFile(context.Background(), path, partCache{})
				if err != nil {
					t.Fatal(err)
				}
				data, err = json.Marshal(map[string]any{
					"fingerprint": map[string]any{"path": path, "mtime": info.ModTime().UnixNano(), "size": info.Size()},
					"session":     session, "workflowNames": names, "titlePrompt": prompt,
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			parts.data[path] = data
			assertPartsParity(t, parser, path, parts)
			if parts.stores[path] != 2 {
				t.Fatalf("invalid part was reused: stores = %d", parts.stores[path])
			}
		})
	}
}

func TestPartCacheDoesNotStoreUnstableOrFailedParse(t *testing.T) {
	for _, scenario := range []string{"append", "removed", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, []byte(`{"type":"user","message":{"content":"Check stability"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, previous, err := parseFilePart(context.Background(), path, nil, nil)
			if err != nil || previous == nil {
				t.Fatalf("initial parse: %v, %v", previous, err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, next, err := parseFilePart(ctx, path, previous, func() {
				switch scenario {
				case "append":
					appendPartRecord(t, path)
				case "removed":
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				case "canceled":
					cancel()
				}
			})
			if scenario != "append" && err == nil {
				t.Fatal("parse failure was swallowed")
			}
			if next != nil {
				t.Fatal("stored an unstable or failed part")
			}
		})
	}
}

// expiringContext ends after a number of checks, which stops a parse at any step.
type expiringContext struct {
	context.Context
	checks int
}

func (c *expiringContext) Err() error {
	if c.checks == 0 {
		return context.Canceled
	}
	c.checks--
	return nil
}

func TestStoppedParseLeavesNoWrongPartInMemory(t *testing.T) {
	parser := testParser()
	for checks := 0; ; checks++ {
		path := filepath.Join(t.TempDir(), "session.jsonl")
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		parts := newMemoryParts()
		cache := partCache{memory: make(map[string]any), load: parts.load}
		if _, err := parser.parseSummary(t.Context(), path, nil, cache); err != nil {
			t.Fatal(err)
		}
		appendPartRecord(t, path)
		appendPartRecord(t, path)
		_, stopped := parser.parseSummary(&expiringContext{Context: t.Context(), checks: checks}, path, nil, cache)
		assertPartsParityWithCache(t, parser, path, cache)
		if stopped == nil {
			return
		}
	}
}
