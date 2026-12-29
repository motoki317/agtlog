package jsonl

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"sync/atomic"

	"github.com/motoki317/agtlog/internal/model"
)

const (
	readerBufferBytes = 64 * 1024
	MaxLineBytes      = 16 * 1024 * 1024
)

type progressKey struct{}

// WithProgress makes the readers below this context add the bytes that they read.
func WithProgress(ctx context.Context, read *atomic.Int64) context.Context {
	return context.WithValue(ctx, progressKey{}, read)
}

// LineMetadata locates one physical line. Length excludes the line ending, and
// NextOffset is the offset after the line ending. Terminated is false for a
// final line without a newline. An Oversized line exceeds MaxLineBytes, counting
// its line ending. It arrives empty with Length 0, so its physical size is
// NextOffset - Offset.
type LineMetadata struct {
	Offset     int64
	Length     int64
	NextOffset int64
	Terminated bool
	Oversized  bool
}

// ForEachContext skips empty and oversized lines and continues, so one
// oversized record does not fail the whole file.
func ForEachContext(ctx context.Context, reader io.Reader, visit func([]byte)) error {
	return ForEachContextWithOffset(ctx, reader, func(line []byte, _, _ int64) {
		visit(line)
	})
}

func ForEachContextWithOffset(ctx context.Context, reader io.Reader, visit func(line []byte, offset, length int64)) error {
	return ForEachContextWithMetadata(ctx, reader, func(line []byte, metadata LineMetadata) {
		if !metadata.Oversized && len(line) > 0 {
			visit(line, metadata.Offset, metadata.Length)
		}
	})
}

// ForEachContextWithMetadata visits every line, including empty and oversized
// lines, and holds at most MaxLineBytes of one line in memory.
func ForEachContextWithMetadata(ctx context.Context, reader io.Reader, visit func([]byte, LineMetadata)) error {
	buffered := bufio.NewReaderSize(reader, readerBufferBytes)
	line := make([]byte, 0, readerBufferBytes)
	tooLong := false
	var offset, position int64
	progress, _ := ctx.Value(progressKey{}).(*atomic.Int64)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		fragment, err := buffered.ReadSlice('\n')
		position += int64(len(fragment))
		if progress != nil {
			progress.Add(int64(len(fragment)))
		}
		if !tooLong {
			if len(line)+len(fragment) <= MaxLineBytes {
				line = append(line, fragment...)
			} else {
				tooLong = true
				line = line[:0]
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if position > offset {
			if !tooLong {
				line = trimLineEnding(line)
			}
			visit(line, LineMetadata{
				Offset:     offset,
				Length:     int64(len(line)),
				NextOffset: position,
				Terminated: err == nil,
				Oversized:  tooLong,
			})
		}
		line = line[:0]
		tooLong = false
		offset = position
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func trimLineEnding(line []byte) []byte {
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	return line
}

// ForEachFile freezes the read boundary at open time or at the earlier summary snapshot.
func ForEachFile(ctx context.Context, file *os.File, size, limit int64, visit func(line []byte, offset int64)) (int64, error) {
	if limit > 0 {
		size = min(size, limit)
	}
	err := ForEachContextWithOffset(ctx, io.NewSectionReader(file, 0, size), func(line []byte, offset, _ int64) { visit(line, offset) })
	return size, err
}

func RecordRef(path string, offset int64, line []byte) model.RecordRef {
	return model.RecordRef{Path: path, Offset: offset, Length: int64(len(line)), Digest: sha256.Sum256(line)}
}
