-- +goose Up
-- 任务项各自的排队时间（重试项从重新排队时算），用于排队超时转 blocked（REQ-015）
ALTER TABLE run_items ADD COLUMN queued_at TEXT;
UPDATE run_items SET queued_at = (SELECT queued_at FROM runs WHERE runs.id = run_items.run_id);

-- +goose Down
ALTER TABLE run_items DROP COLUMN queued_at;
