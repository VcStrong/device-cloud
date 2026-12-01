-- +goose Up
-- APK 最近一次上传 / 复用 / 被安装的时间：清理按它判断新旧，刚复用的不会被当成最旧删掉（REQ-012）
ALTER TABLE apks ADD COLUMN touched_at TEXT;
UPDATE apks SET touched_at = created_at;

-- +goose Down
ALTER TABLE apks DROP COLUMN touched_at;
