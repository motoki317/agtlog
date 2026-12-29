package sqlitelog_test

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/motoki317/agtlog/internal/source/sqlitelog"
	"github.com/ncruces/go-sqlite3"
)

func TestRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.db")
	w := writer(t, path)
	must(t, w.Exec(`CREATE TABLE "entry's" (id INTEGER, "a""b" TEXT, blank TEXT, other TEXT);
		INSERT INTO "entry's" VALUES (3, 'first', NULL, ''), (4, '{"n":1}', NULL, 'omitted'),
		(5, printf('%100000s', 'a'), NULL, '')`))
	guard(t, path)
	must(t, sqlitelog.Read(t.Context(), path, func(db *sqlite3.Conn) error {
		const want = `{"id":4,"a\"b":"{\"n\":1}","blank":null}`
		cols := []string{"id", `a"b`, "blank"}
		for _, tc := range []struct {
			id    int64
			limit int
			err   error
		}{{2, len(want) - 1, sqlite3.TOOBIG}, {3, 1024, sqlite3.TOOBIG}, {4, 1024, sql.ErrNoRows}} {
			data, _, err := sqlitelog.Row(db, "entry's", tc.id, cols, tc.limit)
			if !errors.Is(err, tc.err) || data != nil {
				t.Fatalf("row %d: %d bytes, %v, want %v", tc.id, len(data), err, tc.err)
			}
		}
		for _, column := range []string{"missing", "id\x00other", `id" FROM "entry's" --`} {
			if _, _, err := sqlitelog.Row(db, "entry's", 2, []string{column}, 1024); err == nil {
				t.Fatalf("accepted column %q", column)
			}
		}
		data, digest, err := sqlitelog.Row(db, "entry's", 2, cols, len(want))
		if err != nil || string(data) != want || digest != sha256.Sum256([]byte(want)) {
			t.Fatalf("row = %s (%x), %v", data, digest, err)
		}
		return nil
	}))
}
