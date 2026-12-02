-- +goose Up
-- 控制程序常驻心跳用的设备令牌（只存 hash；REQ-028 一键接入）
ALTER TABLE wireless_devices ADD COLUMN agent_token_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE wireless_devices ADD COLUMN network TEXT NOT NULL DEFAULT '';
ALTER TABLE wireless_devices ADD COLUMN battery INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_wireless_agent_token ON wireless_devices(agent_token_hash);

-- +goose Down
DROP INDEX IF EXISTS idx_wireless_agent_token;
-- SQLite 不支持 DROP COLUMN（旧版本），降级时重建表
CREATE TABLE wireless_devices_old (
  id INTEGER PRIMARY KEY,
  addr TEXT NOT NULL UNIQUE,
  identity TEXT NOT NULL DEFAULT '',
  brand TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  android_version TEXT NOT NULL DEFAULT '',
  ip TEXT NOT NULL DEFAULT '',
  port INTEGER NOT NULL DEFAULT 0,
  workspace TEXT NOT NULL DEFAULT 'default',
  provider_id INTEGER NOT NULL DEFAULT 0,
  token_id INTEGER,
  status TEXT NOT NULL DEFAULT 'registered',
  network TEXT NOT NULL DEFAULT '',
  battery INTEGER NOT NULL DEFAULT 0,
  last_seen_at TEXT,
  created_at TEXT NOT NULL
);
INSERT INTO wireless_devices_old(id,addr,identity,brand,model,android_version,ip,port,workspace,provider_id,token_id,status,last_seen_at,created_at)
  SELECT id,addr,identity,brand,model,android_version,ip,port,workspace,provider_id,token_id,status,network,battery,last_seen_at,created_at FROM wireless_devices;
DROP TABLE wireless_devices;
ALTER TABLE wireless_devices_old RENAME TO wireless_devices;
