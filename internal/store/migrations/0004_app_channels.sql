-- 每 app 每渠道的商户配置（凭据密文由应用层 AES-256-GCM 加密后保存）。
CREATE TABLE IF NOT EXISTS app_channel_configs (
    app_id text NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
    provider text NOT NULL,
    config_ciphertext text NOT NULL,
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (app_id, provider)
);