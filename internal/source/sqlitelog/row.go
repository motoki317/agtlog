package sqlitelog

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/ncruces/go-sqlite3"
)

// Row returns SQLite's json_object in column order and the SHA-256 of those
// bytes. Missing rows return sql.ErrNoRows. TEXT stays a string, even for JSON.
func Row(db *sqlite3.Conn, table string, rowid int64, columns []string, maxBytes int) ([]byte, [32]byte, error) {
	var zero [32]byte
	if maxBytes <= 0 {
		return nil, zero, sqlite3.TOOBIG
	}
	if len(columns) == 0 || !validName(table) {
		return nil, zero, errors.New("invalid table or empty column list")
	}
	args := make([]string, 0, 2*len(columns))
	for _, column := range columns {
		if !validName(column) {
			return nil, zero, errors.New("invalid column name")
		}
		args = append(args, sqlite3.Quote(column), "t."+sqlite3.QuoteIdentifier(column))
	}
	query := `SELECT json_object(` + strings.Join(args, ",") + `) FROM main.` + sqlite3.QuoteIdentifier(table) + ` AS t WHERE t.rowid=?`
	stmt, _, err := db.Prepare(query)
	if err != nil {
		return nil, zero, err
	}
	defer stmt.Close()
	if err := stmt.BindInt64(1, rowid); err != nil {
		return nil, zero, err
	}
	// Limit allocation in SQLite, before copying anything out of its memory.
	old := db.Limit(sqlite3.LIMIT_LENGTH, -1)
	db.Limit(sqlite3.LIMIT_LENGTH, min(old, maxBytes))
	defer db.Limit(sqlite3.LIMIT_LENGTH, old)
	if !stmt.Step() {
		if err := stmt.Err(); err != nil {
			return nil, zero, err
		}
		return nil, zero, sql.ErrNoRows
	}
	raw := stmt.ColumnRawText(0)
	if len(raw) > maxBytes {
		return nil, zero, sqlite3.TOOBIG
	}
	if !utf8.Valid(raw) {
		return nil, zero, errors.New("invalid UTF-8 in SQLite row")
	}
	return bytes.Clone(raw), sha256.Sum256(raw), nil
}

func validName(name string) bool {
	return name != "" && !strings.ContainsRune(name, 0) && utf8.ValidString(name)
}
