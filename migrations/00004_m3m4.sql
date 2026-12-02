-- +goose Up
-- M3/M4：角色细分、工作空间、弱网健康、KB 适配、报告回写、Provider 节点、AI 确认（REQ-021～028）
CREATE TABLE users_new (
  id INTEGER PRIMARY KEY,
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL,
  workspace TEXT NOT NULL DEFAULT 'default',
  failed_count INTEGER NOT NULL DEFAULT 0,
  locked_until TEXT,
  created_at TEXT NOT NULL
);
INSERT INTO users_new(id,username,password_hash,role,failed_count,locked_until,created_at)
  SELECT id,username,password_hash,role,0,locked_until,created_at FROM users;
DROP TABLE users;
ALTER TABLE users_new RENAME TO users;
CREATE INDEX IF NOT EXISTS idx_users_workspace ON users(workspace);

CREATE TABLE IF NOT EXISTS kb_cache (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  version TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS kb_bindings (
  id INTEGER PRIMARY KEY,
  document_id TEXT NOT NULL,
  version TEXT NOT NULL DEFAULT '',
  entity_type TEXT NOT NULL,
  entity_id INTEGER NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_kb_bindings_entity ON kb_bindings(entity_type,entity_id);

CREATE TABLE IF NOT EXISTS writeback_log (
  id INTEGER PRIMARY KEY,
  run_id INTEGER NOT NULL,
  target TEXT NOT NULL,
  url TEXT NOT NULL,
  status TEXT NOT NULL,
  detail TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_writeback_run ON writeback_log(run_id);

CREATE TABLE IF NOT EXISTS ai_confirmations (
  id INTEGER PRIMARY KEY,
  username TEXT NOT NULL,
  prompt TEXT NOT NULL,
  steps TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  run_id INTEGER,
  created_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS ai_confirmations;
DROP TABLE IF EXISTS writeback_log;
DROP TABLE IF EXISTS kb_bindings;
DROP TABLE IF EXISTS kb_cache;
DROP INDEX IF EXISTS idx_users_workspace;
CREATE TABLE users_old (
  id INTEGER PRIMARY KEY,
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('admin','member')),
  failed_count INTEGER NOT NULL DEFAULT 0,
  locked_until TEXT,
  created_at TEXT NOT NULL
);
INSERT INTO users_old(id,username,password_hash,role,failed_count,locked_until,created_at)
  SELECT id,username,password_hash,CASE WHEN role IN ('admin','member') THEN role ELSE 'member' END,failed_count,locked_until,created_at FROM users;
DROP TABLE users;
ALTER TABLE users_old RENAME TO users;
