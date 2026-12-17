-- payment_center 初始 schema：多租户 app/API Key、支付订单、退款。
-- 金额单位为整数分；所有业务表带 app_id；时间均为 timestamptz。

CREATE TABLE IF NOT EXISTS apps (
    app_id text PRIMARY KEY,
    name text NOT NULL,
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at timestamptz NOT NULL
);

CREATE TABLE IF NOT EXISTS app_api_keys (
    key_id text PRIMARY KEY,
    app_id text NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
    secret_hash text NOT NULL,
    created_at timestamptz NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX IF NOT EXISTS app_api_keys_app_idx ON app_api_keys(app_id);

CREATE TABLE IF NOT EXISTS payment_orders (
    id text PRIMARY KEY,
    app_id text NOT NULL REFERENCES apps(app_id),
    out_trade_no text NOT NULL,
    account_ref text NOT NULL DEFAULT '',
    provider text NOT NULL,
    amount_fen bigint NOT NULL CHECK (amount_fen > 0),
    currency text NOT NULL DEFAULT 'CNY',
    description text NOT NULL DEFAULT '',
    status text NOT NULL CHECK (status IN ('pending', 'paid', 'closed', 'failed')),
    provider_trade_no text NOT NULL DEFAULT '',
    pay_url text NOT NULL DEFAULT '',
    expires_at timestamptz NOT NULL,
    paid_at timestamptz,
    closed_at timestamptz,
    refunded_fen bigint NOT NULL DEFAULT 0 CHECK (refunded_fen >= 0 AND refunded_fen <= amount_fen),
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    UNIQUE (app_id, out_trade_no)
);
CREATE INDEX IF NOT EXISTS payment_orders_app_created_idx ON payment_orders(app_id, created_at DESC, id DESC);
-- 说明：当前只有 mock 渠道；接入真实多商户渠道时需将商户配置维度并入该唯一约束（迁移调整）。
CREATE UNIQUE INDEX IF NOT EXISTS payment_orders_provider_trade_uidx
    ON payment_orders(provider, provider_trade_no) WHERE provider_trade_no <> '';

CREATE TABLE IF NOT EXISTS refunds (
    id text PRIMARY KEY,
    app_id text NOT NULL REFERENCES apps(app_id),
    order_id text NOT NULL REFERENCES payment_orders(id),
    app_refund_no text NOT NULL,
    amount_fen bigint NOT NULL CHECK (amount_fen > 0),
    status text NOT NULL CHECK (status IN ('processing', 'success', 'failed')),
    provider_refund_no text NOT NULL DEFAULT '',
    reason text NOT NULL DEFAULT '',
    failure_reason text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    finished_at timestamptz,
    UNIQUE (app_id, app_refund_no)
);
CREATE INDEX IF NOT EXISTS refunds_order_idx ON refunds(order_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS refunds_app_created_idx ON refunds(app_id, created_at DESC, id DESC);