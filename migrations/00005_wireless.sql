-- +goose Up
-- 无线连接与扫码注册（REQ-028）：一次性配对令牌 + 记忆的无线设备
CREATE TABLE IF NOT EXISTS pair_tokens (
  id INTEGER PRIMARY KEY,
  token_hash TEXT NOT NULL UNIQUE,
  status TEXT NOT NULL DEFAULT 'pending',       -- pending | used | revoked | expired
  workspace TEXT NOT NULL DEFAULT 'default',
  provider_id INTEGER NOT NULL DEFAULT 0,
  created_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  used_at TEXT,
  used_by TEXT NOT NULL DEFAULT '',
  revoked_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_pair_tokens_status ON pair_tokens(status);

CREATE TABLE IF NOT EXISTS wireless_devices (
  id INTEGER PRIMARY KEY,
  addr TEXT NOT NULL UNIQUE,                    -- adb connect 地址 ip:port
  identity TEXT NOT NULL DEFAULT '',            -- ro.serialno，跨 transport 不变的设备身份
  brand TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  android_version TEXT NOT NULL DEFAULT '',
  ip TEXT NOT NULL DEFAULT '',
  port INTEGER NOT NULL DEFAULT 0,
  workspace TEXT NOT NULL DEFAULT 'default',
  provider_id INTEGER NOT NULL DEFAULT 0,
  token_id INTEGER,
  status TEXT NOT NULL DEFAULT 'registered',    -- registered | online | offline
  last_seen_at TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_wireless_status ON wireless_devices(status);

-- +goose Down
DROP TABLE IF EXISTS wireless_devices;
DROP TABLE IF EXISTS pair_tokens;
