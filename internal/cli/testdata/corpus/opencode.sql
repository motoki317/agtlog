PRAGMA journal_mode = WAL;
CREATE TABLE session_v2(id TEXT PRIMARY KEY, parent_id, directory, title, time_created, time_updated, revert);
CREATE TABLE session_message(id TEXT PRIMARY KEY, session_id, type, seq, time_created, time_updated, data);
CREATE TABLE session_part(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data);

INSERT INTO session_v2 VALUES
 ('ses-dock', NULL, '/work/harbor', 'Light the pier', 1785894000000, 1785894004000, NULL),
 ('ses-lamp', 'ses-dock', '/work/harbor', 'North lamp', 1785894002000, 1785894003000, NULL);
INSERT INTO session_message VALUES
 ('prompt', 'ses-dock', 'user', 1, 1785894000000, 1785894000000, '{"text":"Test the pier relay"}'),
 ('delegate', 'ses-dock', 'assistant', 3, 1785894001000, 1785894004000,
  '{"model":{"id":"beacon","providerID":"port"},"tokens":{"input":10,"output":2,"reasoning":1,"cache":{"read":4,"write":2}},"cost":0.02}'),
 ('result', 'ses-lamp', 'assistant', 1, 1785894002000, 1785894003000,
  '{"model":{"id":"beacon","providerID":"port"},"tokens":{"input":5,"output":1},"cost":0.01,"content":[{"type":"text","text":"Relay working"}]}');
INSERT INTO session_part VALUES
 ('delegate', 'ses-dock', 0, 'tool', 'spawn', 1785894001500, 1785894004000,
  '{"type":"tool","name":"subagent","id":"spawn","time":{"ran":1785894001600,"completed":1785894004000},"state":{"input":{"prompt":"Test the lamp"},"status":"completed","metadata":{"sessionID":"ses-lamp"}}}');
