package opencode

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/jsonl"
	"github.com/motoki317/agtlog/internal/source/sqlitelog"
	"github.com/ncruces/go-sqlite3"
)

const maxRowBytes = 2 * jsonl.MaxLineBytes

// SQLite can check the byte length on the page before loading a large value.
var payload = fmt.Sprintf(`CASE WHEN octet_length(data)<=%d THEN data END`, jsonl.MaxLineBytes)

func limitRows(db *sqlite3.Conn) error {
	db.Limit(sqlite3.LIMIT_LENGTH, maxRowBytes)
	// A view substituted for a transcript table must not expose other tables.
	_, err := db.Config(sqlite3.DBCONFIG_ENABLE_VIEW, false)
	return err
}

var headerColumns = []string{"id", "parent_id", "directory", "title", "time_created", "time_updated", "revert"}
var columns = map[string][]string{
	"session": headerColumns, "session_v2": headerColumns,
	"message":         {"id", "session_id", "time_created", "time_updated", "data"},
	"part":            {"id", "message_id", "session_id", "time_created", "time_updated", "data"},
	"session_message": {"id", "session_id", "type", "seq", "time_created", "time_updated", "data"},
	"session_part":    {"message_id", "session_id", "ordinal", "type", "call_id", "time_created", "time_updated", "data"},
}

func readRow(ctx context.Context, path, table string, row int64) ([]byte, error) {
	var data []byte
	err := sqlitelog.Read(ctx, path, func(db *sqlite3.Conn) error {
		if err := limitRows(db); err != nil {
			return err
		}
		var err error
		data, _, err = sqlitelog.Row(db, table, row, columns[table], maxRowBytes)
		if errors.Is(err, sql.ErrNoRows) {
			return os.ErrNotExist
		}
		return err
	})
	return data, err
}

type transcript struct {
	*catalog
	db           *sqlite3.Conn
	session      *model.Session
	detail       bool
	digest       hash.Hash
	children     map[string]*model.Session
	summaries    map[string]message
	legacyTotals map[string]int64
}

func (t *transcript) ref(table string, row int64) (model.RecordRef, error) {
	if !t.detail {
		return model.RecordRef{}, nil
	}
	_, digest, err := sqlitelog.Row(t.db, table, row, columns[table], maxRowBytes)
	return model.RecordRef{Path: t.path, Digest: digest, Row: &model.RowRef{Table: table, RowID: row, Read: readRow}}, err
}

func (c *catalog) parseTree(db *sqlite3.Conn, n *node) (*model.Session, error) {
	var children []*model.Session
	for _, member := range n.children {
		child, err := c.parseTree(db, member)
		if err != nil {
			return nil, err
		}
		children = append(children, child)
	}
	return c.parseNode(db, n, children, false)
}

func (c *catalog) parseNode(db *sqlite3.Conn, n *node, children []*model.Session, detail bool) (*model.Session, error) {
	s := &model.Session{
		ID: n.id, Agent: model.AgentOpenCode, Path: filepath.Join(c.path, n.id),
		SourceVersion: n.revision, CWD: n.cwd, Subagents: children,
		StartedAt: timestamp(n.created), UpdatedAt: timestamp(n.updated),
	}
	if n.parent != nil {
		s.ParentID = n.parent.id
	}
	if n.cwd != "" {
		s.Project = filepath.Base(strings.ReplaceAll(n.cwd, `\`, "/"))
	}
	if !defaultTitle.MatchString(n.title) {
		s.Title = model.CleanTitle(model.ElideEncrypted(n.title))
	}
	t := transcript{catalog: c, db: db, session: s, detail: detail, digest: sha256.New(), children: make(map[string]*model.Session)}
	for _, child := range children {
		t.children[child.ID] = child
		if child.UpdatedAt.After(s.UpdatedAt) {
			s.UpdatedAt = child.UpdatedAt
		}
	}
	fmt.Fprintf(t.digest, "%q %q %q %d %d %q", n.id, n.title, n.cwd, n.created, n.updated, n.revert)
	var classic bool
	var err error
	if c.header == "session" && c.tables["message"] {
		classic, err = t.messages("message")
		if err != nil {
			return nil, err
		}
	}
	if !classic && c.tables["session_message"] {
		if _, err = t.messages("session_message"); err != nil {
			return nil, err
		}
	}
	if detail && n.revert != "" && n.revert != "null" {
		ref, err := t.ref(c.header, n.row)
		if err != nil {
			return nil, err
		}
		s.Events = append(s.Events, model.Event{Kind: model.EventSystem, Text: "Revert staged", Timestamp: timestamp(n.updated), RecordRef: ref})
	}
	copy(s.SourceDigest[:], t.digest.Sum(nil))
	return s, nil
}

var rowsByTable = map[string]string{
	"message": `SELECT rowid,id,'',time_created,time_updated,` + payload + `
 FROM message WHERE session_id=? ORDER BY time_created,id`,
	"session_message": `SELECT rowid,id,type,time_created,time_updated,` + payload + `,seq
 FROM session_message WHERE session_id=? ORDER BY seq`,
	"part": `SELECT rowid,id,'',time_created,time_updated,` + payload + `
 FROM part WHERE message_id=? AND session_id=? ORDER BY id`,
	"session_part": `SELECT rowid,ordinal,type,time_created,time_updated,` + payload + `,call_id
 FROM session_part WHERE message_id=? AND session_id=? ORDER BY ordinal`,
}

func (m *message) init(row *sqlite3.Stmt) {
	m.id = row.ColumnText(1)
	m.Time.Created = cmp.Or(m.Time.Created, row.ColumnInt64(3))
	m.ModelID = cmp.Or(m.Model.ID, m.ModelID)
	m.ProviderID = cmp.Or(m.Model.ProviderID, m.ProviderID)
}

func (t *transcript) messages(table string) (bool, error) {
	part := "session_part"
	if table == "message" {
		part = "part"
	}
	rows, _, err := t.db.Prepare(rowsByTable[table])
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if err := rows.BindText(1, t.session.ID); err != nil {
		return false, err
	}
	var parts *sqlite3.Stmt
	if t.tables[part] {
		parts, _, err = t.db.Prepare(rowsByTable[part])
		if err != nil {
			return false, err
		}
		defer parts.Close()
		if err := parts.BindText(2, t.session.ID); err != nil {
			return false, err
		}
	}
	found := false
	for rows.Step() {
		found = true
		var m message
		if !t.decode(rows, &m) {
			continue
		}
		if table != "message" {
			m.Role = rows.ColumnText(2)
		}
		m.init(rows)
		m.ref, err = t.ref(table, rows.ColumnInt64(0))
		if err != nil {
			return false, err
		}
		missingSummary := m.Role == "compaction" && m.Tokens == nil
		missingTotal := m.Role == "assistant" && m.Tokens != nil && m.Tokens.Reasoning > 0 && m.Tokens.Total == 0
		if t.header == "session_v2" && t.tables["message"] && (missingSummary || missingTotal) {
			if err := t.recoverUsage(&m); err != nil {
				return false, err
			}
		}
		start := len(t.session.Events)
		t.begin(&m)
		if parts != nil {
			if err := parts.Reset(); err != nil {
				return false, err
			}
			if err := parts.BindText(1, m.id); err != nil {
				return false, err
			}
			for parts.Step() {
				var p content
				if !t.decode(parts, &p) {
					continue
				}
				if part == "session_part" {
					p.Type = parts.ColumnText(2)
				}
				ref, err := t.ref(part, parts.ColumnInt64(0))
				if err != nil {
					return false, err
				}
				t.part(&m, p, parts.ColumnRawText(5), ref)
			}
			if err := parts.Err(); err != nil {
				return false, err
			}
		}
		for _, data := range m.Content {
			var p content
			if jsonl.Unmarshal(data, &p) == nil {
				t.part(&m, p, data, m.ref)
			}
		}
		t.finish(&m, start)
	}
	return found, rows.Err()
}

func (t *transcript) decode(row *sqlite3.Stmt, value any) bool {
	if !t.detail {
		for i := 1; i < row.ColumnCount(); i++ {
			data := row.ColumnRawText(i)
			fmt.Fprintf(t.digest, "%d:", len(data))
			t.digest.Write(data)
		}
	}
	data := row.ColumnRawText(5)
	return jsonl.Unmarshal(data, value) == nil
}

// Migration drops token totals and folds each summary into its parent marker.
// Both lookups share a single scan of the retained messages.
func (t *transcript) recoverUsage(m *message) error {
	if t.summaries == nil {
		t.summaries = make(map[string]message)
		t.legacyTotals = make(map[string]int64)
		rows, _, err := t.db.Prepare(rowsByTable["message"])
		if err != nil {
			return err
		}
		defer rows.Close()
		if err := rows.BindText(1, t.session.ID); err != nil {
			return err
		}
		for rows.Step() {
			var old message
			data := rows.ColumnRawText(5)
			if jsonl.Unmarshal(data, &old) != nil || old.Role != "assistant" {
				continue
			}
			old.init(rows)
			if old.Tokens != nil && old.Tokens.Total > 0 {
				t.legacyTotals[old.id] = old.Tokens.Total
			}
			if !old.isSummary() || old.ParentID == "" {
				continue
			}
			old.ref, err = t.ref("message", rows.ColumnInt64(0))
			if err != nil {
				return err
			}
			t.summaries[old.ParentID] = old
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if m.Tokens != nil {
		m.Tokens.Total = t.legacyTotals[m.id]
	} else if old, ok := t.summaries[m.id]; ok {
		m.recovered = &old
	}
	return nil
}
