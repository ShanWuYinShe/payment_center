-- 渠道回调通知审计：仅记录验签通过且商户标识匹配渠道配置的通知（含业务拒绝结果）。
-- raw_body 保留原始请求体；headers 保存验签相关请求头（微信）；支付宝签名与字段在原始表单体内。
CREATE TABLE IF NOT EXISTS callback_notifications (
    id bigserial PRIMARY KEY,
    app_id text NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
    provider text NOT NULL CHECK (provider IN ('wechat', 'alipay')),
    kind text NOT NULL CHECK (kind IN ('payment', 'refund')),
    outcome text NOT NULL CHECK (outcome IN ('accepted', 'rejected')),
    error_code text NOT NULL DEFAULT '',
    error_message text NOT NULL DEFAULT '',
    order_id text NOT NULL DEFAULT '',
    provider_trade_no text NOT NULL DEFAULT '',
    raw_body text NOT NULL,
    headers jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS callback_notifications_created_idx
    ON callback_notifications (id DESC);
CREATE INDEX IF NOT EXISTS callback_notifications_app_created_idx
    ON callback_notifications (app_id, id DESC);
CREATE INDEX IF NOT EXISTS callback_notifications_app_order_idx
    ON callback_notifications (app_id, order_id, id DESC);