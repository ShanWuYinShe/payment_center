# payment_center 项目规范

- 定位：跨项目多租户支付中心（Go + PostgreSQL）。支付订单/退款/渠道回调/outbox Webhook/对账是核心；业务账户余额、会员与权益不属于本服务。
- 金额一律整数分（`amount_fen`，`int64`），禁止浮点；所有业务查询必须带 `app_id` 隔离租户。
- 状态迁移必须在事务内完成并加行锁/唯一约束：支付确认幂等、退款不得超退、重复回调不得重复变更。
- 数据库变更：新增版本化 SQL 迁移文件（`internal/store/migrations/NNNN_*.sql`），不要修改已发布的迁移。
- 密钥与凭据：仓库禁止提交真实商户密钥/证书、`.env`、API 密钥明文或日志中的凭据。`MOCK_PAY_ENABLED` 仅用于本地/测试，生产必须关闭。`WEBHOOK_ENCRYPTION_KEY`、各 app Webhook secret 只在配置面出现，不写日志/响应（secret 明文仅配置响应一次）。
- 真实渠道：未完成渠道回调验签/对账前，不要宣称支持真实收款。公开 mock 支付端点仅用于联调。
- Webhook/outbox：
  - 事件写入（outbox）必须与对应状态变更在同一数据库事务；仅当 app 已配置且启用 Webhook 端点时入队。
  - 事件信封固定为 `{event_id,type,occurred_at,app_id,data}`；`event_id` 全局唯一；消费者按 `event_id` 幂等。
  - 投递语义为至少一次（可能重复/乱序）；不得改成至多一次。worker 调用外部端点不得持有数据库事务/行锁。
  - 签名：`X-Pay-Signature = hex(HMAC-SHA256(secret, X-Pay-Timestamp + "." + raw_body))`，并发送 `X-Pay-Event-Id`、`X-Pay-Timestamp` 与 `User-Agent: payment_center-webhook/1`；验签必须基于原始请求体字节。
  - 仅 2xx 视为成功；不跟随 HTTP 重定向；响应体最多读取有限字节；失败按退避重试，达到次数置 `dead`。
  - Webhook URL 仅允许 `https://`，本地/测试允许回环地址的 `http://`；拒绝 userinfo 与 fragment；改动白名单需补测试。
- Outbox 管理 API（`/v1/admin/outbox-events`）：仅 Admin Token 可访问；列表按 `id` 倒序，过滤条件限定合法取值，`before_id` 游标、`limit` 1–100；仅 `dead` 事件可重放，重放保留 `event_id`/payload 并重置 `attempts=0`/`last_error`/`delivered_at`，累加 `replay_count` 并记录 `last_replayed_at`；不得允许重放 `delivered`/`pending` 或删除事件行；并发重放靠行锁只允许一个成功，测试需覆盖。
- 凭据生命周期：API Key 列表响应不得包含 secret 哈希/明文；吊销幂等并保留首次 `revoked_at`；禁用 app 后所有 key 认证 401、不可签发新 key 或配置 Webhook，重新启用后未吊销 key 恢复而已吊销 key 永久无效；轮换采用签发新 key 后吊销旧 key。
- 提交前检查：`gofmt -l .`（无输出）、`go vet ./...`、`go test ./...`；数据库测试需 `TEST_DATABASE_URL`（未设置时自动跳过，CI 提供 Postgres 18.4）。
- 提交走 PR；新功能必须带测试；新增渠道以 `internal/provider` 接口实现并补契约/安全测试。