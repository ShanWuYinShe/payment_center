-- outbox 人工重放审计字段。
ALTER TABLE outbox_events ADD COLUMN IF NOT EXISTS replay_count integer NOT NULL DEFAULT 0;
ALTER TABLE outbox_events ADD COLUMN IF NOT EXISTS last_replayed_at timestamptz;