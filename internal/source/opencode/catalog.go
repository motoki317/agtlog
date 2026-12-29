package opencode

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/sqlitelog"
	"github.com/ncruces/go-sqlite3"
)

type catalog struct {
	path, header string
	stamp        sqlitelog.Version
	young        bool
	issue        error
	tables       map[string]bool
	nodes        map[string]*node
	logs         []model.Log
}

type node struct {
	row                              int64
	id, parentID, title, cwd, revert string
	created, updated                 int64
	parent                           *node
	children                         []*node
	revision                         string
}

func timestamp(ms int64) time.Time {
	stamp := time.UnixMilli(ms).UTC()
	if ms <= 0 || stamp.Year() > 9999 {
		return time.Time{}
	}
	return stamp
}

func readCatalog(db *sqlite3.Conn, path string, stamp sqlitelog.Version) (*catalog, error) {
	c := &catalog{
		path: path, stamp: stamp, young: time.Since(stamp.ModTime()) < 2*time.Second,
		tables: make(map[string]bool), nodes: make(map[string]*node),
	}
	tables, _, err := db.Prepare(`SELECT name FROM sqlite_schema WHERE type='table' AND name IN
  ('session','session_v2','message','part','session_message','session_part','event_sequence')`)
	if err != nil {
		return nil, err
	}
	defer tables.Close()
	for tables.Step() {
		c.tables[tables.ColumnText(0)] = true
	}
	if err := tables.Err(); err != nil {
		return nil, err
	}
	// A deletion in v2 leaves the original v1 rows behind.
	switch {
	case c.tables["session_v2"]:
		if !c.tables["session_message"] {
			return nil, errors.New("missing OpenCode session_message table")
		}
		c.header = "session_v2"
	case c.tables["session"]:
		c.header = "session"
	default:
		return nil, errors.New("missing OpenCode session table")
	}
	seq, join := "NULL", ""
	if c.tables["event_sequence"] {
		seq = "e.seq"
		join = " LEFT JOIN event_sequence e ON e.aggregate_id=s.id"
	}
	seq = "coalesce(" + seq + "," + c.contentVersionSQL() + ")"
	rows, _, err := db.Prepare(`SELECT s.rowid,s.` + strings.Join(headerColumns, ",s.") + "," + seq +
		" FROM " + c.header + " s" + join + " ORDER BY s.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ordered []*node
	for rows.Step() {
		n := &node{
			row: rows.ColumnInt64(0), id: rows.ColumnText(1), parentID: rows.ColumnText(2),
			cwd: rows.ColumnText(3), title: rows.ColumnText(4),
			created: rows.ColumnInt64(5), updated: rows.ColumnInt64(6), revert: rows.ColumnText(7),
		}
		if !fs.ValidPath(n.id) || n.id == "." || strings.ContainsAny(n.id, "/\\\x00") || c.nodes[n.id] != nil {
			c.issue = errors.New("invalid OpenCode session ID")
			continue
		}
		sequence := rows.ColumnText(8)
		n.revision = fmt.Sprintf("%q %q %d %d %q %q %q %q\n", n.id, n.parentID, n.created, n.updated, n.cwd, n.title, n.revert, sequence)
		c.nodes[n.id] = n
		ordered = append(ordered, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	c.link(ordered)
	return c, nil
}

func (c *catalog) link(ordered []*node) {
	for _, n := range ordered {
		if p := c.nodes[n.parentID]; p != nil {
			n.parent = p
			p.children = append(p.children, n)
		}
	}
	count := 0
	for _, n := range ordered {
		if n.parent != nil {
			continue
		}
		digest := sha256.New()
		fmt.Fprintln(digest, c.header)
		members := []*node{n}
		var updated int64
		for i := 0; i < len(members); i++ {
			m := members[i]
			updated = max(updated, m.updated)
			digest.Write([]byte(m.revision))
			members = append(members, m.children...)
		}
		revision := hex.EncodeToString(digest.Sum(nil))
		for _, m := range members {
			m.revision = revision
		}
		c.logs = append(c.logs, model.Log{Path: filepath.Join(c.path, n.id), Modified: timestamp(updated), Revision: revision})
		count += len(members)
	}
	if count != len(ordered) {
		c.issue = errors.Join(c.issue, errors.New("cycle in OpenCode session parents"))
	}
}

// Without a sequence, a rewrite that preserves both count and maximum
// time_updated (including two edits in one millisecond) can go unnoticed.
func (c *catalog) contentVersionSQL() string {
	stamp := func(table string) string {
		if !c.tables[table] {
			return "''"
		}
		return `(SELECT printf('%d:%d',count(*),max(time_updated)) FROM ` + table + ` WHERE session_id=s.id)`
	}
	projected := `'p:'||` + stamp("session_message") + `||':'||` + stamp("session_part")
	if c.header == "session_v2" || !c.tables["message"] {
		return projected
	}
	return `CASE WHEN EXISTS(SELECT 1 FROM message WHERE session_id=s.id)
 THEN 'm:'||` + stamp("message") + `||':'||` + stamp("part") + ` ELSE ` + projected + ` END`
}
