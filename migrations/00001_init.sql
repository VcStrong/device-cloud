-- +goose Up
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE users (
  id INTEGER PRIMARY KEY,
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('admin','member')),
  failed_count INTEGER NOT NULL DEFAULT 0,
  locked_until TEXT,
  created_at TEXT NOT NULL
);

CREATE TABLE api_tokens (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  user_id INTEGER NOT NULL,
  last_used_at TEXT,
  created_at TEXT NOT NULL
);

CREATE TABLE providers (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  host TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'offline',
  version TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT,
  created_at TEXT NOT NULL
);

CREATE TABLE devices (
  id INTEGER PRIMARY KEY,
  serial TEXT NOT NULL,
  provider_id INTEGER NOT NULL,
  adb_serial TEXT NOT NULL DEFAULT '',
  conn_state TEXT NOT NULL DEFAULT 'offline',
  alias TEXT NOT NULL DEFAULT '',
  brand TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  android_version TEXT NOT NULL DEFAULT '',
  sdk INTEGER NOT NULL DEFAULT 0,
  abi TEXT NOT NULL DEFAULT '',
  width INTEGER NOT NULL DEFAULT 0,
  height INTEGER NOT NULL DEFAULT 0,
  battery INTEGER NOT NULL DEFAULT 0,
  charging INTEGER NOT NULL DEFAULT 0,
  network TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'offline',
  maintenance INTEGER NOT NULL DEFAULT 0,
  tags TEXT NOT NULL DEFAULT '[]',
  last_seen_at TEXT,
  offline_since TEXT,
  created_at TEXT NOT NULL,
  UNIQUE (provider_id, serial)
);

CREATE TABLE device_groups (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL
);
CREATE TABLE device_group_members (
  group_id INTEGER NOT NULL REFERENCES device_groups(id) ON DELETE CASCADE,
  device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  PRIMARY KEY (group_id, device_id)
);

CREATE TABLE leases (
  id INTEGER PRIMARY KEY,
  device_id INTEGER NOT NULL,
  holder_type TEXT NOT NULL,
  holder_id INTEGER NOT NULL,
  holder_name TEXT NOT NULL,
  purpose TEXT NOT NULL CHECK (purpose IN ('manual','group','batch','job')),
  ref_id INTEGER NOT NULL DEFAULT 0,
  reservation_id INTEGER NOT NULL DEFAULT 0,
  no_renew INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  opened_at TEXT,
  released_at TEXT,
  release_reason TEXT NOT NULL DEFAULT ''
);
-- 同一设备只有一个有效租约（REQ-006）
CREATE UNIQUE INDEX leases_one_active ON leases(device_id) WHERE released_at IS NULL;

CREATE TABLE reservations (
  id INTEGER PRIMARY KEY,
  device_id INTEGER NOT NULL,
  user_id INTEGER NOT NULL,
  username TEXT NOT NULL,
  start_at TEXT NOT NULL,
  end_at TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  lease_id INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);
CREATE INDEX reservations_dev ON reservations(device_id, start_at);

CREATE TABLE apks (
  id INTEGER PRIMARY KEY,
  sha256 TEXT NOT NULL UNIQUE,
  package TEXT NOT NULL,
  version_name TEXT NOT NULL DEFAULT '',
  version_code INTEGER NOT NULL DEFAULT 0,
  label TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL,
  path TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE batch_ops (
  id INTEGER PRIMARY KEY,
  type TEXT NOT NULL,
  apk_id INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  finished_at TEXT
);
CREATE TABLE batch_op_items (
  id INTEGER PRIMARY KEY,
  batch_id INTEGER NOT NULL,
  device_id INTEGER NOT NULL,
  status TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);

CREATE TABLE templates (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  current_version INTEGER NOT NULL,
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  deleted_at TEXT
);
CREATE TABLE template_versions (
  template_id INTEGER NOT NULL,
  version INTEGER NOT NULL,
  name TEXT NOT NULL,
  steps TEXT NOT NULL,
  settings TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (template_id, version)
);

CREATE TABLE group_sessions (
  id INTEGER PRIMARY KEY,
  master_device_id INTEGER NOT NULL,
  device_ids TEXT NOT NULL,
  settings TEXT NOT NULL,
  status TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  ended_at TEXT
);
CREATE TABLE group_executions (
  id INTEGER PRIMARY KEY,
  session_id INTEGER NOT NULL,
  template_id INTEGER NOT NULL DEFAULT 0,
  template_version INTEGER NOT NULL DEFAULT 0,
  steps TEXT NOT NULL,
  settings TEXT NOT NULL,
  status TEXT NOT NULL,
  created_at TEXT NOT NULL,
  finished_at TEXT
);
CREATE TABLE group_step_results (
  id INTEGER PRIMARY KEY,
  session_id INTEGER NOT NULL,
  execution_id INTEGER NOT NULL DEFAULT 0,
  step_index INTEGER NOT NULL,
  device_id INTEGER NOT NULL,
  status TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  artifact_id INTEGER NOT NULL DEFAULT 0,
  at TEXT NOT NULL
);
CREATE INDEX gsr_session ON group_step_results(session_id, execution_id);

CREATE TABLE jobs (
  id INTEGER PRIMARY KEY,
  key TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  apk_id INTEGER NOT NULL DEFAULT 0,
  command TEXT NOT NULL,
  workdir TEXT NOT NULL DEFAULT '',
  repo_url TEXT NOT NULL DEFAULT '',
  branch TEXT NOT NULL DEFAULT '',
  match TEXT NOT NULL DEFAULT '{}',
  params TEXT NOT NULL DEFAULT '{}',
  priority INTEGER NOT NULL DEFAULT 3,
  retries INTEGER NOT NULL DEFAULT 0,
  timeout_sec INTEGER NOT NULL DEFAULT 1800,
  cron TEXT NOT NULL DEFAULT '',
  callback_url TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE runs (
  id INTEGER PRIMARY KEY,
  job_id INTEGER NOT NULL,
  job_name TEXT NOT NULL DEFAULT '',
  trigger TEXT NOT NULL,
  build_no TEXT NOT NULL DEFAULT '',
  params TEXT NOT NULL DEFAULT '{}',
  apk_id INTEGER NOT NULL DEFAULT 0,
  apk_url TEXT NOT NULL DEFAULT '',
  callback_url TEXT NOT NULL DEFAULT '',
  priority INTEGER NOT NULL DEFAULT 3,
  status TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  queued_at TEXT NOT NULL,
  started_at TEXT,
  finished_at TEXT
);
CREATE INDEX runs_status ON runs(status, priority, queued_at);

CREATE TABLE run_items (
  id INTEGER PRIMARY KEY,
  run_id INTEGER NOT NULL,
  slot INTEGER NOT NULL,
  pinned_device_id INTEGER NOT NULL DEFAULT 0,
  device_id INTEGER NOT NULL DEFAULT 0,
  attempt INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL,
  cases_total INTEGER NOT NULL DEFAULT 0,
  cases_failed INTEGER NOT NULL DEFAULT 0,
  cases_skipped INTEGER NOT NULL DEFAULT 0,
  exit_code INTEGER,
  message TEXT NOT NULL DEFAULT '',
  failed_at TEXT,
  started_at TEXT,
  finished_at TEXT
);
CREATE INDEX run_items_run ON run_items(run_id);

CREATE TABLE artifacts (
  id INTEGER PRIMARY KEY,
  owner_type TEXT NOT NULL,
  owner_id INTEGER NOT NULL DEFAULT 0,
  device_id INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL,
  name TEXT NOT NULL,
  path TEXT NOT NULL,
  size INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  expired INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX artifacts_owner ON artifacts(owner_type, owner_id);

CREATE TABLE audit_logs (
  id INTEGER PRIMARY KEY,
  at TEXT NOT NULL,
  actor_type TEXT NOT NULL,
  actor_id INTEGER NOT NULL DEFAULT 0,
  actor_name TEXT NOT NULL DEFAULT '',
  ip TEXT NOT NULL DEFAULT '',
  action TEXT NOT NULL,
  device_id INTEGER NOT NULL DEFAULT 0,
  params TEXT NOT NULL DEFAULT '',
  result TEXT NOT NULL DEFAULT ''
);
CREATE INDEX audit_at ON audit_logs(at);
-- 审计只追加：不能改；180 天内不能删（REQ-018）
CREATE TRIGGER audit_no_update BEFORE UPDATE ON audit_logs
BEGIN SELECT RAISE(ABORT, 'audit_logs is append-only'); END;
CREATE TRIGGER audit_no_delete BEFORE DELETE ON audit_logs
WHEN OLD.at >= strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-180 days')
BEGIN SELECT RAISE(ABORT, 'audit_logs is append-only'); END;

CREATE TABLE perf_samples (
  device_id INTEGER NOT NULL,
  at TEXT NOT NULL,
  cpu REAL NOT NULL DEFAULT 0,
  mem REAL NOT NULL DEFAULT 0,
  battery INTEGER NOT NULL DEFAULT 0,
  temp REAL NOT NULL DEFAULT 0
);
CREATE INDEX perf_dev_at ON perf_samples(device_id, at);

-- +goose Down
DROP TABLE perf_samples;
DROP TRIGGER audit_no_delete;
DROP TRIGGER audit_no_update;
DROP TABLE audit_logs;
DROP TABLE artifacts;
DROP TABLE run_items;
DROP TABLE runs;
DROP TABLE jobs;
DROP TABLE group_step_results;
DROP TABLE group_executions;
DROP TABLE group_sessions;
DROP TABLE template_versions;
DROP TABLE templates;
DROP TABLE batch_op_items;
DROP TABLE batch_ops;
DROP TABLE apks;
DROP TABLE reservations;
DROP TABLE leases;
DROP TABLE device_group_members;
DROP TABLE device_groups;
DROP TABLE devices;
DROP TABLE providers;
DROP TABLE api_tokens;
DROP TABLE users;
DROP TABLE settings;
