package opencode_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/opencode"
	"github.com/ncruces/go-sqlite3"
)

const classic = `
CREATE TABLE session(id TEXT PRIMARY KEY,parent_id,directory,title,time_created,time_updated,revert);
CREATE TABLE message(id TEXT PRIMARY KEY,session_id,time_created,time_updated,data);
CREATE TABLE part(id TEXT PRIMARY KEY,message_id,session_id,time_created,time_updated,data);`
const projected = `
CREATE TABLE session_message(id TEXT PRIMARY KEY,session_id,type,seq,time_created,time_updated,data);`
const current = projected + `
CREATE TABLE session_v2(id TEXT PRIMARY KEY,parent_id,directory,title,time_created,time_updated,revert);
CREATE TABLE session_part(message_id,session_id,ordinal,type,call_id,time_created,time_updated,data,PRIMARY KEY(message_id,ordinal));
CREATE TABLE event_sequence(aggregate_id TEXT PRIMARY KEY,seq);`

func database(t *testing.T, sql string) (string, *sqlite3.Conn) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	path := filepath.Join(dir, "opencode.db")
	db, err := sqlite3.Open(path)
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	must(t, db.Exec(`PRAGMA journal_mode=WAL;`+sql))
	return path, db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func registry(t *testing.T, paths ...string) *source.Registry {
	t.Helper()
	calculator := cost.NewCalculator(cost.Table{"lamp": {Input: 0.01, Output: 0.02}})
	return source.NewRegistry([]source.Source{opencode.NewSource(calculator, paths)}, source.Options{CacheDir: t.TempDir()})
}

func discover(t *testing.T, r *source.Registry, count int) []*model.Session {
	t.Helper()
	sessions, diagnostics, err := r.DiscoverWithDiagnostics(t.Context())
	must(t, err)
	if len(sessions) != count || len(diagnostics) > 0 {
		t.Fatalf("got %d sessions, want %d; diagnostics %v", len(sessions), count, diagnostics)
	}
	return sessions
}

func load(t *testing.T, r *source.Registry, s *model.Session) []model.Event {
	t.Helper()
	must(t, r.LoadNodeDetail(t.Context(), s))
	var usage model.Usage
	var ledger model.Usage
	for _, req := range s.Requests {
		ledger = ledger.Add(req.Usage)
	}
	var usd float64
	for i, e := range s.Events {
		if e.Usage != nil {
			usage = usage.Add(*e.Usage)
			usd += e.Cost.Total()
		}
		raw, err := source.ReadRecord(t.Context(), e.RecordRef)
		must(t, err)
		if e.RecordRef.Row == nil || !json.Valid(raw) {
			t.Fatalf("event %d: not a row", i)
		}
	}
	if usage != ledger || usd != s.Cost.USD {
		t.Fatalf("ledger mismatch: %v $%g, requests %v", usage, usd, s.Requests)
	}
	return s.Events
}

func TestLiveTree(t *testing.T) {
	path, db := database(t, current+`
 INSERT INTO session_v2 VALUES ('port',NULL,'/work/harbor',NULL,1000,2900,NULL),('north','port','/work/harbor','North',2000,3000,NULL);
 INSERT INTO event_sequence VALUES ('port',4),('north',3);
 INSERT INTO session_message VALUES
 ('a','port','assistant',4,2000,2800,'{"model":{"id":"lamp","providerID":"relay"},"time":{"created":2000},"tokens":{"input":10,"cache":{"read":7,"write":6},"output":3,"reasoning":1},"cost":0.05,"content":[{"type":"text","text":"Done"}]}'),
 ('b','port','synthetic',1,1200,1200,'{"text":"Wake"}'),('u','port','user',3,1500,1500,'{"text":"Check signals"}'),
 ('c','north','assistant',3,3000,3000,'{"model":{"id":"lamp"},"tokens":{"input":5,"output":2},"cost":0,"content":[{"type":"text","text":"Bright"}]}');
 INSERT INTO session_part VALUES
 ('a','port',1,'tool','s',2100,2400,'{"type":"tool","id":"s","name":"subagent","time":{"created":2100,"ran":2200,"completed":2400},"state":{"status":"completed","metadata":{"sessionID":"north"}}}'),
 ('a','port',0,'reasoning',NULL,2000,2100,'{"type":"reasoning","text":"Look"}');`)
	r := registry(t, path)
	for range 2 {
		root := discover(t, r, 1)[0]
		if root.Path != filepath.Join(path, "port") || root.Project != "harbor" || root.Title != "Check signals" ||
			root.Messages != 2 || root.ToolCalls != 1 || root.TotalSteps() != 4 || root.UpdatedAt.UnixMilli() != 3000 ||
			len(root.Subagents) != 1 || root.Events != nil {
			t.Fatalf("root: %+v", root)
		}
		child := root.Subagents[0]
		if child.SpawnCallID != "s" || child.ParentID != root.ID || child.InlineName() != "" ||
			root.OwnedUsage().TotalTokens() != 34 || root.Cost.USD != .05 || child.Cost.USD != .09 {
			t.Fatalf("child: %+v, cost: %+v", child, root.Cost)
		}
		if u := root.OwnedSelfUsage(); u.InputTokens != 10 || u.CacheReadTokens != 7 || u.CacheWriteTokens() != 6 || u.OutputTokens != 4 {
			t.Fatal(u)
		}
		events := load(t, r, root)
		if len(events) != 6 || !events[0].Harness || events[1].Harness || events[2].Kind != model.EventThinking ||
			events[3].Subagent != child || events[3].Duration != 200*time.Millisecond || events[4].Kind != model.EventToolResult ||
			events[5].Text != "Done" {
			t.Fatal(events)
		}
		if e := load(t, r, child); len(e) != 1 || e[0].Text != "Bright" {
			t.Fatal(e)
		}
	}
	old := discover(t, r, 1)[0]
	follower, err := r.Follow(t.Context(), source.WatchOptions{Interval: 10 * time.Millisecond})
	must(t, err)
	defer follower.Close()
	must(t, db.Exec(`BEGIN;UPDATE session_message SET data='{"content":[{"type":"text","text":"Dim"}]}' WHERE id='c'; UPDATE event_sequence SET seq=4 WHERE aggregate_id='north';COMMIT;`))
	if err := r.LoadNodeDetail(t.Context(), old); err == nil {
		t.Fatal("accepted a newer tree")
	}
	select {
	case update := <-follower.Updates():
		if len(update.Sessions) != 1 || update.Sessions[0].ID != "port" || update.Sessions[0].OwnedUsage().TotalTokens() != 27 {
			t.Fatal(update)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("missed a child-only commit")
	}
	ref := load(t, r, discover(t, r, 1)[0])[2].RecordRef
	must(t, db.Exec(`UPDATE session_part SET data='{"type":"reasoning","text":"New"}' WHERE ordinal=0`))
	if _, err := source.ReadRecord(t.Context(), ref); !errors.Is(err, source.ErrRecordChanged) {
		t.Fatalf("mutated row: %v", err)
	}
	must(t, db.Exec(`DELETE FROM session_part WHERE ordinal=0`))
	if _, err := source.ReadRecord(t.Context(), ref); !errors.Is(err, source.ErrRecordChanged) {
		t.Fatalf("deleted row: %v", err)
	}
}

func TestClassicAndConverted(t *testing.T) {
	path, db := database(t, classic+projected+`
 INSERT INTO session VALUES ('beam',NULL,'/work/dock','New session - 2026-10-01T00:00:00.000Z',1000,2000,'{}'),('alternate',NULL,'/work','',2000,2100,NULL);
 INSERT INTO message VALUES ('u','beam',1001,1002,'{"role":"user"}'), ('a','beam',1100,1300,'{"role":"assistant","modelID":"lamp","time":{"created":1100},"tokens":{"output":5}}'),
 ('mark','beam',1400,1400,'{"role":"user"}'),('summary','beam',1500,1600,'{"role":"assistant","modelID":"lamp","parentID":"mark","summary":true,"tokens":{"input":8}}');
 INSERT INTO part VALUES
 ('b','u','beam',1001,1001,'{"type":"text","text":"Aim"}'),('a','u','beam',1002,1002,'{"type":"text","text":"Injected","synthetic":true}'),
 ('bb','u','beam',1003,1003,'{"type":"file","filename":"map.png"}'),
 ('c','a','beam',1100,1200,'{"type":"tool","tool":"edit","callID":"t","state":{"status":"completed","input":{"filePath":"test"},"metadata":{"diff":"-a\n+b"},"output":"Replaced","time":{"start":1100,"end":1200}}}'),
 ('d','a','beam',1300,1300,'{"type":"step-finish","tokens":{"output":5}}'), ('e','mark','beam',1400,1400,'{"type":"compaction","auto":true}'),
 ('f','summary','beam',1500,1500,'{"type":"reasoning","text":"Sum up"}'), ('g','summary','beam',1500,1500,'{"type":"text","text":"Aim north"}');
 INSERT INTO session_message VALUES ('exp','alternate','user',1,2000,2000,'{"text":"Other"}'), ('old','beam','user',0,2000,2000,'{"text":"Ignore"}');`)
	r := registry(t, path)
	sessions := discover(t, r, 2)
	if sessions[0].Title != "Other" || sessions[1].Title != "Aim" {
		t.Fatal(sessions[0].Title, sessions[1].Title)
	}
	s := sessions[1]
	events := load(t, r, s)
	if len(events) != 9 || !events[0].Harness || events[1].Text != "Aim" || events[2].Text != "map.png" || events[3].Detail.Diff != "-a\n+b" ||
		events[3].Duration != 100*time.Millisecond || events[5].CompactTrigger != "auto" || events[5].Text != "Aim north" || s.Messages != 1 ||
		events[7].Kind != model.EventUsage || events[8].Kind != model.EventSystem || s.TotalUsage().TotalTokens() != 13 {
		t.Fatal(events, s.Messages, s.Requests)
	}
	must(t, db.Exec(`UPDATE part SET time_updated=3000,data='{"type":"text","text":"Changed"}' WHERE id='b'`))
	if s := discover(t, r, 2)[1]; s.Title != "Changed" {
		t.Fatal("cached old layout", s.Title)
	}
	must(t, db.Exec(`CREATE TABLE session_v2 AS SELECT * FROM session WHERE id='beam'; DELETE FROM session_message;
 INSERT INTO session_message VALUES ('a','beam','assistant',1,1234,1350,'{"model":{"id":"lamp"},"time":{"created":1100,"completed":1350},"tokens":{"output":5}}'),
 ('mark','beam','compaction',2,1400,1600,'{"reason":"auto","status":"completed","summary":"Aim north"}');`))
	converted := discover(t, r, 1)[0]
	events = load(t, r, converted)
	if len(events) != 4 || events[3].Text != "Revert staged" || events[1].Kind != model.EventCompact ||
		events[2].RecordRef.Row.Table != "message" || !events[2].Usage.Aggregate || events[2].Usage.PromptTokens() != 0 ||
		converted.TotalUsage().TotalTokens() != 13 {
		t.Fatal(events, converted.Requests)
	}
	for i, request := range converted.Requests {
		if request.MessageID == "" || request.MessageID != s.Requests[i].MessageID {
			t.Fatalf("request %d changed on conversion", i)
		}
	}
	must(t, db.Exec(`UPDATE session_message SET time_updated=3000,data='{"reason":"auto","tokens":{"input":7},"model":{"id":"lamp"}}' WHERE id='mark'`))
	if got := discover(t, r, 1)[0].OwnedUsage().TotalTokens(); got != 12 {
		t.Fatal(got)
	}
	must(t, db.Exec(`DELETE FROM session_v2`))
	discover(t, r, 0)
}

func TestMirrorForkAndMissingSequence(t *testing.T) {
	const history = `
 INSERT INTO session_v2 VALUES ('light',NULL,'/dock','Watch',1000,2000,NULL);
 INSERT INTO session_message VALUES ('a','light','assistant',1,1100,1200,'{"time":{"created":1100,"completed":1200},"model":{"id":"lamp"},"tokens":{"input":4,"output":1},"content":[{"type":"text","text":"On"}]}');`
	first, _ := database(t, current+history+`
 INSERT INTO session_v2 VALUES ('copy',NULL,'/dock','Copy',3000,4000,NULL);
 INSERT INTO session_message VALUES ('new','copy','assistant',1,3100,3200,'{"time":{"created":1100,"completed":3200},"model":{"id":"lamp"},"tokens":{"input":4,"output":1},"content":[{"type":"text","text":"On"}]}');`)
	second, db := database(t, current+history+`UPDATE session_v2 SET rowid=3; UPDATE session_message SET rowid=6;`)
	r := registry(t, first, second)
	sessions := discover(t, r, 2)
	var found bool
	for _, s := range sessions {
		if s.ID == "copy" {
			found = true
		}
		if s.ID == "copy" && (s.DuplicatedCount != 1 || s.OwnedUsage().TotalTokens() != 0 || s.Steps() != 1) {
			t.Fatal("copy charged or lost activity", s)
		}
	}
	if !found {
		t.Fatal("lost the fork")
	}
	must(t, db.Exec(`UPDATE session_message SET time_updated=3000,data=replace(data,'"On"','"Off"')`))
	sessions = discover(t, r, 3)
	var changed bool
	for _, s := range sessions {
		if filepath.Dir(s.Path) == second {
			changed = load(t, r, s)[0].Text == "Off"
		}
	}
	if !changed {
		t.Fatal("merged diverged mirrors with identical summary fields")
	}
}

func TestInvalidRowsDoNotHideOtherSessions(t *testing.T) {
	path, _ := database(t, current+`
 INSERT INTO session_v2 VALUES ('one','two','','',1,1,NULL),('two','one','','',1,1,NULL),('../bad',NULL,'','',1,1,NULL),('orphan','gone','','',1,1,NULL);
 INSERT INTO session_message VALUES ('safe','orphan','user',1,1000,1100,'{"text":"Keep"}');`)
	sessions, diagnostics, err := registry(t, path).DiscoverWithDiagnostics(t.Context())
	must(t, err)
	if len(sessions) != 1 || sessions[0].Title != "Keep" || sessions[0].ParentID != "" || len(diagnostics) == 0 {
		t.Fatal(sessions, diagnostics)
	}
}

func TestUnsupportedRowsAndFailures(t *testing.T) {
	path, _ := database(t, current+`
 INSERT INTO session_v2 VALUES ('signal',NULL,'/port','',1000,2000,NULL);
 INSERT INTO session_message VALUES
 ('bad','signal','user',1,1000,1000,'{'),
 ('huge','signal','user',2,1000,1000,'{"text":"'||printf('%034000000d',0)||'"}'),
 ('a','signal','assistant',3,1200,1300,'{"model":{"id":"lamp"},"tokens":{"reasoning":-1,"output":3},"content":[{"type":"text","text":"Keep me"}]}'),
 ('s','signal','skill',4,1400,1400,'{"text":"Flash"}'),
 ('b','signal','assistant',5,1500,1500,'{"tokens":{"input":0},"error":{"type":"aborted","message":"Stopped"}}'),
 ('c','signal','idle',6,1600,1600,'{"outcome":"interrupted"}'),
 ('d','signal','assistant',7,1700,1800,'{"model":{"id":"lamp"},"cost":-3,"tokens":{"input":5},"content":[{"type":"tool","id":"b","name":"shell","state":{"input":{"command":"false"},"metadata":{"exit":7},"status":"completed"}},{"type":"tool","id":"c","name":"shell","state":{"status":"error","error":{"type":"permission.rejected","message":"Denied"}}}]}'),
 ('e','signal','user',8,2000,2000,'{"text":"<system-reminder>Skip</system-reminder>Send signal"}');`)
	r := registry(t, path)
	s := discover(t, r, 1)[0]
	e := load(t, r, s)
	if s.HasError || len(s.Requests) != 0 || s.Title != "Send signal" || s.Steps() != 4 || len(e) != 9 {
		t.Fatalf("error=%v, requests=%d, title=%q, steps=%d, events=%d", s.HasError, len(s.Requests), s.Title, s.Steps(), len(e))
	}
	if e[0].Text != "Keep me" || !e[1].Harness || e[2].Kind != model.EventSystem || e[3].Text != "Interrupted" ||
		e[4].ToolInput != "false" || e[4].ResultSummary != "Exit 7" || e[6].Detail.Output != "permission.rejected: Denied" ||
		e[8].Text != "Send signal" {
		t.Fatal(e)
	}
}

func TestFailureAfterDiscovery(t *testing.T) {
	path, db := database(t, current+`
 INSERT INTO session_v2 VALUES ('keep',NULL,'/port','',1000,2000,NULL);
 INSERT INTO event_sequence VALUES ('keep',1);
 INSERT INTO session_message VALUES ('a','keep','user',1,1000,1000,'{"text":"Beam"}');`)
	adapter := opencode.NewSource(cost.Calculator{}, []string{path})
	ctx, err := adapter.PrepareDiscoveryContext(t.Context())
	must(t, err)
	logs, err := adapter.Discover(ctx)
	must(t, err)
	before, err := adapter.FingerprintContext(ctx, logs[0].Path)
	must(t, err)
	must(t, db.Exec(`INSERT INTO session_message VALUES ('b','keep','assistant',2,1600,1700,'{"error":{"type":"provider.invalid-request","message":"Unavailable"},"tokens":{"input":1},"cost":0.2}'); UPDATE event_sequence SET seq=2;`))
	s, err := adapter.ParseContext(ctx, logs[0].Path)
	must(t, err)
	if s.SourceVersion == before || s.Cost.USD != 0.2 || !s.HasError {
		t.Fatal(s.SourceVersion, s.Cost, s.HasError)
	}
	must(t, adapter.LoadNodeEvents(ctx, s))
	if len(s.Events) != 3 || s.Events[1].Kind != model.EventUsage || s.Events[2].Text != "provider.invalid-request: Unavailable" {
		t.Fatal(s.Events)
	}
}

func TestToolDetailsAndTypedTitle(t *testing.T) {
	path, _ := database(t, current+`
 INSERT INTO session_v2 VALUES ('work',NULL,'/dock','',1000,2000,NULL);
 INSERT INTO session_message VALUES
 ('1','work','user',1,1100,1100,'{"files":[{"name":"map.png","mime":"image/png"}]}'),
 ('2','work','user',2,1200,1200,'{"text":"Locate the light"}'),
 ('3','work','assistant',3,1300,1500,'{"content":[
  {"type":"tool","name":"edit","id":"x","state":{"status":"completed","metadata":{"files":[{"patch":"-red\n+blue"}]},
  "content":[{"type":"text","text":"Saved"},{"type":"file","uri":"file:///missing.png"}]}},
  {"type":"tool","name":"write","id":"y","state":{"status":"completed","input":{"path":"note","content":"Blue"}}},
  {"type":"tool","name":"shell","id":"z","state":{"status":"running","input":{"command":"sleep 1"}}}]}'),
 ('4','work','skill',4,1600,1600,'{"skill":"signal","name":"signal","text":"Raise the flag"}'),
 ('5','work','shell',5,1700,1800,'{"command":"ls dock","status":"exited","exit":2,"output":{"output":"none"}}');`)
	r := registry(t, path)
	s := discover(t, r, 1)[0]
	events := load(t, r, s)
	if s.Title != "Locate the light" || len(events) != 10 || events[0].Text != "map.png" || s.Messages != 4 || s.ToolCalls != 3 {
		t.Fatalf("title %q, %d events", s.Title, len(events))
	}
	if e := events[2]; e.Detail.Diff != "-red\n+blue" || e.Detail.Output != "Saved\nfile:///missing.png" {
		t.Fatal(e.Detail)
	}
	if e := events[4]; e.ToolInput != "note" || e.Detail.Diff != "+Blue" {
		t.Fatal(e.Detail)
	}
	if e := events[6]; e.ToolInput != "sleep 1" || e.ResultSummary != "" {
		t.Fatal(e)
	}
	if events[7].Text != "/signal" || events[7].Harness || !events[8].Harness || events[9].Text != "!ls dock\nnone\nExit 2" || !events[9].Harness {
		t.Fatal(events[7:])
	}
}

func TestPollKeepsUnreadableDatabaseWithoutHidingDeletions(t *testing.T) {
	const log = `INSERT INTO session_v2 VALUES ('active',NULL,'/dock','',1,2,NULL);`
	first, broken := database(t, current+log)
	second, working := database(t, current+log)
	adapter := opencode.NewSource(cost.Calculator{}, []string{first, second})
	scan := func() error { return adapter.VisitLogs(t.Context(), func(model.Log) {}) }
	must(t, scan())
	must(t, broken.Exec(`DROP TABLE session_v2`))
	must(t, working.Exec(`DELETE FROM session_v2`))
	if scan() == nil || adapter.LogRemoved(t.Context(), filepath.Join(first, "active")) || !adapter.LogRemoved(t.Context(), filepath.Join(second, "active")) {
		t.Fatal("a partial poll must establish removal separately in each database")
	}
}

func TestOnlyChangedUnsequencedSessionRefreshes(t *testing.T) {
	path, db := database(t, current+`
 INSERT INTO session_v2 VALUES ('a',NULL,'','',1,2,NULL),('b',NULL,'','',1,2,NULL);
 INSERT INTO session_message VALUES ('m','a','assistant',1,1,2,'{}');
 INSERT INTO session_part VALUES ('m','a',0,'text',NULL,1,2,'{}');`)
	adapter := opencode.NewSource(cost.Calculator{}, []string{path})
	poll := func() map[string]string {
		versions := map[string]string{}
		must(t, adapter.VisitLogs(t.Context(), func(l model.Log) { versions[filepath.Base(l.Path)] = l.Revision }))
		return versions
	}
	before := poll()
	for _, q := range []string{`UPDATE session_part SET time_updated=3`, `INSERT INTO session_message VALUES ('n','a','user',2,2,2,'{}')`, `DELETE FROM session_part`} {
		must(t, db.Exec(q))
		after := poll()
		if after["b"] != before["b"] {
			t.Fatal("unrelated session refreshed")
		}
		if after["a"] == before["a"] {
			t.Fatal("missed", q)
		}
		before = after
	}
}

func TestLegacyInclusiveOutputSurvivesMigration(t *testing.T) {
	path, db := database(t, classic+projected+`
 INSERT INTO session VALUES ('old',NULL,'/dock','',1,2,NULL);
 INSERT INTO message VALUES ('a','old',10,11,'{"role":"assistant","modelID":"lamp","tokens":{"input":100,"output":30,"reasoning":7,"cache":{"read":20},"total":150}}'),
 ('b','old',20,21,'{"role":"assistant","modelID":"lamp","tokens":{"input":100,"output":23,"reasoning":7,"cache":{"read":20},"total":150}}');`)
	r := registry(t, path)
	check := func() *model.Session {
		s := discover(t, r, 1)[0]
		load(t, r, s)
		if len(s.Requests) != 2 || s.Requests[0].Usage.OutputTokens != 30 || s.Requests[1].Usage.OutputTokens != 30 {
			t.Errorf("output = %d, want 60", s.TotalUsage().OutputTokens)
		}
		return s
	}
	old := check()
	must(t, db.Exec(`CREATE TABLE session_v2 AS SELECT * FROM session;
 INSERT INTO session_message SELECT id,session_id,'assistant',rowid,time_created,time_updated,json_remove(data,'$.tokens.total') FROM message;`))
	upgraded := check()
	if old.Requests[0].MessageID == old.Requests[1].MessageID || old.Requests[0].MessageID != upgraded.Requests[0].MessageID {
		t.Fatal("lost raw request identity")
	}
}

func TestForkedGeneratedTitle(t *testing.T) {
	path, _ := database(t, classic+`
 INSERT INTO session VALUES ('a',NULL,'','New session - 2026-10-01T00:00:00.000Z (fork #1)',1,2,NULL),('b',NULL,'','Custom (fork #1)',1,2,NULL);
 INSERT INTO message VALUES ('u','a',1,2,'{"role":"user"}'),('v','b',1,2,'{"role":"user"}');
 INSERT INTO part VALUES ('p','u','a',1,2,'{"type":"text","text":"Aim"}'),('q','v','b',1,2,'{"type":"text","text":"Ignore"}');`)
	sessions := discover(t, registry(t, path), 2)
	if sessions[0].Title != "Aim" || sessions[1].Title != "Custom (fork #1)" {
		t.Fatalf("titles %q and %q", sessions[0].Title, sessions[1].Title)
	}
}
