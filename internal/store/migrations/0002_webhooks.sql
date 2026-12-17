-- Webhook 订阅配置与 outbox 事件表。
CREATE TABLE IF NOT EXISTS app_webhooks (
    app_id text PRIMARY KEY REFERENCES apps(app_id) ON DELETE CASCADE,
    url text NOT NULL,
    secret_ciphertext text NOT NULL,
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);

CREATE TABLE IF NOT EXISTS outbox_events (
    id bigserial PRIMARY KEY,
    event_id text NOT NULL UNIQUE,
    app_id text NOT NULL REFERENCES apps(app_id),
    event_type text NOT NULL,
    aggregate_id text NOT NULL,
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'dead')),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL,
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    delivered_at timestamptz
);
CREATE INDEX IF NOT EXISTS outbox_events_due_idx ON outbox_events(next_attempt_at, id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS outbox_events_app_idx ON outbox_events(app_id, created_at DESC, id DESC);