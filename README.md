# payment_center

[![CI](https://github.com/ShanWuYinShe/payment_center/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/ShanWuYinShe/payment_center/actions/workflows/ci.yml)

跨项目多租户支付中心（Go + PostgreSQL）。面向多个业务项目复用支付能力：统一支付订单、退款、渠道适配、异步事件（outbox + 签名 Webhook）、对账。

> **当前状态：MVP。已实现微信支付 H5 与支付宝手机网站支付（WAP）渠道适配器（下单、退款、支付/退款通知验签），但仅用 mock 上游与测试 RSA 密钥验证，尚未用真实商户号做实盘联调。`mock` 渠道与公开 Mock 支付端点仅用于本地与 CI 联调；真实渠道需管理员配置商户凭据后才启用，未部署上线。**

## 目标与边界

支付中心负责：

- 多租户应用注册（`app_id`）与服务端 API Key 鉴权；
- 支付订单创建、幂等、过期关闭、支付确认状态机；
- 退款申请、幂等、防超退/重复结算状态机；
- 每 app Webhook 配置；与状态迁移同事务写入 outbox 的签名事件投递（重试/死信）；
- 已实现：微信支付 H5 与支付宝 WAP 渠道适配器（每 app 加密商户配置、下单 URL、退款、支付/退款通知验签与幂等结算，待真实商户号实盘联调）；
- 后续：真实商户实盘联调、微信平台证书自动轮换、渠道对账、管理后台与运维能力。

支付中心不负责：业务项目的用户登录、余额钱包、会员/权益、积分/优惠券、LLM 计费等业务账。业务项目通过支付中心 API 创建订单，并在收到签名 Webhook（按 `event_id` 幂等）或主动查询后更新自己的业务账。

设计与边界背景可参考 persona_ar 仓库的 [支付中心设计评估](https://github.com/ShanWuYinShe/persona_ar/blob/main/docs/architecture/payment-center.md)。

## 当前状态

| 能力 | 状态 |
| --- | --- |
| PostgreSQL 版本化迁移（`0001_init.sql`、`0002_webhooks.sql`、`0003_outbox_admin.sql`、`0004_app_channels.sql`、`0005_callback_notifications.sql`） | 已实现 |
| 多租户 `app` 创建、API Key 签发（仅存 secret 哈希）、API Key 元数据列表/吊销、app 禁用/启用 | 已实现 |
| 支付订单：创建（按 `out_trade_no` 幂等）、按订单号/业务单号查询、关闭、过期惰性关闭、Mock 支付确认（幂等） | 已实现 |
| 退款：按 `app_refund_no` 幂等、部分/全额退款、超退拦截、处理中拦截、Mock 即时成功结算 | 已实现 |
| 同一订单并发支付确认、并发退款申请、并发结算保护（行锁 + 约束） | 已实现并有集成测试 |
| Mock 渠道 | 已实现（仅本地/测试，默认关闭） |
| Webhook 管理：`PUT/DELETE /v1/admin/apps/{appID}/webhook`；每 app 单端点、secret 轮换 | 已实现 |
| Webhook 签名密钥 AES-256-GCM 加密存储；明文仅在配置响应出现一次 | 已实现 |
| 事务 outbox 事件：`payment.succeeded`、`order.closed`、`refund.succeeded`、`refund.failed` | 已实现（Mock 同步迁移与微信回调状态迁移均可触发） |
| Webhook worker：HMAC-SHA256 签名、至少一次投递、失败退避重试、达到上限置 `dead` | 已实现 |
| Outbox 管理 API：事件过滤/游标分页查询；仅 `dead` 事件可人工重放（保留 `event_id`/payload，记录 `replay_count`/`last_replayed_at`） | 已实现 |
| 渠道回调审计：验签/商户匹配通过的微信与支付宝通知原文、微信验签头、accepted/rejected 与错误码落库；Admin 游标列表/详情查询 | 已实现（无自动归档清理） |
| 微信支付 H5 渠道：每 app 加密商户配置（Admin API）、H5 下单/退款、支付/退款回调验签与异步结算 | 已实现；仅 mock 上游/测试密钥验证，未用真实商户号联调 |
| 支付宝 WAP 渠道：每 app 加密商户配置、收银台 URL 签名、同步退款、支付/退款通知验签与幂等结算 | 已实现；仅 mock 网关/测试密钥验证，未用真实商户号联调 |
| 真实商户号实盘联调、平台证书自动轮换、渠道对账、退款查询/重试 | 未实现（路线图） |
| 管理后台、API Key 轮换编排/过期策略、限流/指标/Tracing、SDK | 未实现（路线图） |

## 目录结构

```
cmd/paymentd/           HTTP 服务入口、后台 Webhook worker 启停
internal/config/        环境变量配置与校验
internal/domain/        领域模型、状态/事件常量与错误
internal/provider/      渠道接口、Mock 渠道、微信 H5 与支付宝 WAP 适配器（含签名/回调验签）
internal/store/         PostgreSQL 持久层、迁移 SQL（含 outbox/app_webhooks/app_channel_configs）、并发测试
internal/service/       业务编排、幂等/校验、API Key 鉴权、Webhook/渠道加密配置、签名投递 worker、微信/支付宝回调处理
internal/api/           HTTP 路由、鉴权中间件、错误映射、渠道回调端点、端到端/Webhook/微信/支付宝集成测试
```

## 快速开始

需要 Go 1.26+（CI 固定使用 Go 1.27.5）与 PostgreSQL 18。

```bash
# 1. 启动本地 Postgres（或使用已有实例）
docker compose up -d postgres

# 2. 准备环境变量（包含本地占位密钥；禁止提交真实密钥）
cp .env.example .env
set -a; source .env; set +a

# 3. 启动（自动执行迁移并启动 Webhook worker）
go run ./cmd/paymentd

# 4. 健康检查
curl -sS http://127.0.0.1:8080/healthz
```

也可以直接 `docker compose up --build`（需通过环境或 `.env` 提供 `WEBHOOK_ENCRYPTION_KEY`、`ADMIN_TOKEN`；默认 `MOCK_PAY_ENABLED=false`）。

环境变量：

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `DATABASE_URL` | 必填 | PostgreSQL DSN，启动时自动迁移 |
| `PAYMENT_CENTER_ADDR` | `:8080` | HTTP 监听地址 |
| `PUBLIC_BASE_URL` | 由监听地址推导 | 生成 Mock `pay_url` 使用的对外基址 |
| `ADMIN_TOKEN` | 空（禁用 Admin API） | 创建 app/签发 Key/配置 Webhook/查询与重放 outbox 的管理凭据；生产必须设置高强度随机值 |
| `MOCK_PAY_ENABLED` | `false` | 是否启用 mock 渠道与公开 mock 支付端点；生产必须为 `false` |
| `ORDER_MIN_AMOUNT_FEN` / `ORDER_MAX_AMOUNT_FEN` | `1` / `100000000` | 单笔订单金额上下限（分） |
| `ORDER_TTL_SECONDS` | `900` | 默认订单有效期（60–86400） |
| `WEBHOOK_ENCRYPTION_KEY` | 必填 | 64 位十六进制（32 字节）主密钥，用于 AES-256-GCM 加密各 app 的 Webhook 签名密钥与渠道商户配置（含私钥）；丢失后无法解密已有 secret/渠道配置，生产需通过密钥管理注入 |
| `WEBHOOK_MAX_ATTEMPTS` | `7` | 单事件最大投递尝试次数（1–20），达到后置 `dead` |
| `WEBHOOK_POLL_INTERVAL_SECONDS` | `5` | worker 轮询到期 outbox 的间隔（1–300 秒） |
| `WEBHOOK_DELIVERY_TIMEOUT_SECONDS` | `10` | 单次 Webhook HTTP 投递超时（1–60 秒） |
| `WECHAT_API_BASE` | `https://api.mch.weixin.qq.com` | 微信支付 API 基址；测试/沙箱可覆盖，生产使用默认正式地址 |
| `ALIPAY_GATEWAY` | `https://openapi.alipay.com/gateway.do` | 支付宝开放平台网关；测试/沙箱可覆盖，生产使用默认正式网关 |

## API 速览

所有 JSON 响应均带 `Content-Type: application/json; charset=utf-8`，金额为整数分。错误格式：

```json
{"error":{"code":"order_not_found","message":"order not found"}}
```

### 管理 API（`X-Admin-Token`）

```bash
# 创建租户 app（app_id: 2-32 位小写字母/数字/下划线）
curl -sS -X POST http://127.0.0.1:8080/v1/admin/apps \
  -H "X-Admin-Token: $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"app_id":"persona_ar","name":"Persona AR"}'

# 为 app 签发 API Key（明文 api_key 只在本次响应出现一次）
curl -sS -X POST http://127.0.0.1:8080/v1/admin/apps/persona_ar/keys \
  -H "X-Admin-Token: $ADMIN_TOKEN"

# 列出/查看 app；PATCH 禁用或启用 app（status: active|disabled）
curl -sS http://127.0.0.1:8080/v1/admin/apps -H "X-Admin-Token: $ADMIN_TOKEN"
curl -sS -X PATCH http://127.0.0.1:8080/v1/admin/apps/persona_ar \
  -H "X-Admin-Token: $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"status":"disabled"}'

# 列出 app 的 API Key 元数据（不返回 secret/哈希）；吊销指定 key（幂等，保留首次 revoked_at）
curl -sS http://127.0.0.1:8080/v1/admin/apps/persona_ar/keys \
  -H "X-Admin-Token: $ADMIN_TOKEN"
curl -sS -X POST http://127.0.0.1:8080/v1/admin/apps/persona_ar/keys/$KEY_ID/revoke \
  -H "X-Admin-Token: $ADMIN_TOKEN"

# 配置/替换 app 的微信渠道商户凭据（upsert；密钥仅加密存储，响应只返回非敏感元数据）
curl -sS -X PUT http://127.0.0.1:8080/v1/admin/apps/persona_ar/channels/wechat \
  -H "X-Admin-Token: $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"app_id":"wx...","mch_id":"1900000001","serial_no":"...","api_v3_key":"...","private_key_pem":"<PEM>","platform_public_key_pem":"<PEM>"}'

# 列出渠道元数据（不含密钥）；删除渠道配置（幂等 204）
curl -sS http://127.0.0.1:8080/v1/admin/apps/persona_ar/channels -H "X-Admin-Token: $ADMIN_TOKEN"
curl -sS -X DELETE http://127.0.0.1:8080/v1/admin/apps/persona_ar/channels/wechat \
  -H "X-Admin-Token: $ADMIN_TOKEN"

# 配置/替换支付宝渠道商户凭据（app_id 为支付宝应用 ID，public_key_pem 为支付宝公钥）
curl -sS -X PUT http://127.0.0.1:8080/v1/admin/apps/persona_ar/channels/alipay \
  -H "X-Admin-Token: $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"app_id":"2021...","private_key_pem":"<PEM>","public_key_pem":"<PEM>"}'
curl -sS -X DELETE http://127.0.0.1:8080/v1/admin/apps/persona_ar/channels/alipay \
  -H "X-Admin-Token: $ADMIN_TOKEN"

# 设置/替换 Webhook URL 并轮换签名 secret（secret 明文只在本次响应出现一次，以 whsec_ 开头）
curl -sS -X PUT http://127.0.0.1:8080/v1/admin/apps/persona_ar/webhook \
  -H "X-Admin-Token: $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"url":"https://your-app.example/webhooks/payment"}'

# 删除 Webhook 配置（幂等 204；之后该 app 不再入队新事件）
curl -sS -X DELETE http://127.0.0.1:8080/v1/admin/apps/persona_ar/webhook \
  -H "X-Admin-Token: $ADMIN_TOKEN"

# 查询 outbox 事件（过滤：app_id/status/event_type/aggregate_id；limit 1-100 默认 20；before_id 游标）
curl -sS "http://127.0.0.1:8080/v1/admin/outbox-events?app_id=persona_ar&status=dead&limit=20" \
  -H "X-Admin-Token: $ADMIN_TOKEN"

# 人工重放 dead 事件（只允许 dead；保留 event_id/payload，attempts=0、last_error 清空）
curl -sS -X POST "http://127.0.0.1:8080/v1/admin/outbox-events/$EVENT_ID/replay" \
  -H "X-Admin-Token: $ADMIN_TOKEN"

# 查询渠道回调审计摘要（过滤：app_id/provider/kind/outcome/order_id；limit 默认 20；before_id 游标）
curl -sS "http://127.0.0.1:8080/v1/admin/callback-notifications?provider=wechat&outcome=rejected&limit=20" \
  -H "X-Admin-Token: $ADMIN_TOKEN"

# 查看单条审计详情（仅详情返回 raw_body 与 headers）
curl -sS http://127.0.0.1:8080/v1/admin/callback-notifications/$NOTIFICATION_ID \
  -H "X-Admin-Token: $ADMIN_TOKEN"
```

`PUT .../webhook` 返回 `{"app_id","url","secret","created_at","updated_at"}`。每个 app 当前只有一个 Webhook 端点；重复 `PUT` 会替换 URL 并生成新 secret（旧 secret 立即失效）。配置第二个 app 的 Webhook 不影响其他 app。

`GET /v1/admin/outbox-events` 返回 `{"events":[...],"next_before_id":...}`：事件按 `id` 倒序；`status` 只接受 `pending|delivered|dead`，`event_type` 只接受当前已支持的四类事件，`app_id`/`aggregate_id` 需符合格式；非法过滤或分页参数返回 400 `invalid_request`。`POST .../replay` 返回更新后的完整事件记录。

渠道回调审计：`GET /v1/admin/callback-notifications` 返回 `{"notifications":[...],"next_before_id":...}`，按 `id` 倒序、`limit` 1–100（默认 20）、`before_id` 游标；过滤参数 `app_id`、`provider`（`wechat|alipay`）、`kind`（`payment|refund`）、`outcome`（`accepted|rejected`）、`order_id`（支付中心订单 ID）。摘要不含 `raw_body`/`headers`；`GET .../{id}` 返回单条完整记录，含原始请求体、微信验签头（若有）、`order_id`、`provider_trade_no`、`error_code`/`error_message`、`created_at`；不存在返回 404 `callback_notification_not_found`。审计只记录验签通过且商户标识匹配渠道配置的通知（验签失败、未知 app/无渠道配置不落库）；每次通知投递一条（渠道重试会再记一条），accepted/rejected 均记录。审计写入失败时不给渠道返回成功，渠道重试会幂等补写。当前无自动归档/清理策略，生产需按保留要求运维。

租户与凭据：`GET /v1/admin/apps` 返回 `{"apps":[...]}`（按 app_id 升序）；`GET /v1/admin/apps/{appID}` 返回单个 app；`PATCH .../{appID}` 仅接受 `{"status":"active"|"disabled"}`（幂等，其他值 400 `invalid_request`）。`GET .../keys` 返回 `{"keys":[...]}`，仅含 `key_id`/`app_id`/`created_at`/`revoked_at`，不返回 secret 哈希或明文；`POST .../keys/{keyID}/revoke` 幂等并保留首次 `revoked_at`，跨 app 或不存在按 404 `key_not_found` / `app_not_found`。禁用 app 后其所有 API Key 认证立即 401，且不可签发新 key 或配置 Webhook（409 `app_disabled`）；重新启用后未吊销 key 恢复可用，已吊销 key 永久无效，需签发新 key。密钥轮换步骤：先签发新 key 并部署到业务方，再吊销旧 key。

渠道配置：`PUT /v1/admin/apps/{appID}/channels/{provider}` 支持 `wechat` 与 `alipay`。微信 body 字段为 `app_id`（微信 AppID）、`mch_id`、`serial_no`、`api_v3_key`（必须 32 字节）、`private_key_pem`、`platform_public_key_pem`（PEM 文本或 Base64 DER）；支付宝 body 字段为 `app_id`（支付宝应用 ID）、`private_key_pem`（商户 RSA 私钥）、`public_key_pem`（支付宝公钥）。成功返回非敏感元数据 `{"app_id":"<支付中心 app>","provider":"...","channel_app_id":"...","mch_id":"...","serial_no":"...","enabled":true,"created_at":...,"updated_at":...}`（支付宝无 `mch_id`/`serial_no`），**不返回任何密钥、PEM 或密文**；`GET .../channels` 返回 `{"channels":[...]}`；`DELETE .../channels/{provider}` 幂等 204。重复 `PUT` 替换凭据并轮换密钥；禁用 app 不可配置渠道（409 `app_disabled`）。渠道凭据与 Webhook secret 共用 `WEBHOOK_ENCRYPTION_KEY` 主密钥，请通过密钥管理注入强随机值。

### 业务 API（`Authorization: Bearer pc_<key_id>.<secret>`）

| 方法与路径 | 说明 |
| --- | --- |
| `POST /v1/payment-orders` | 创建支付订单（幂等）；首次 201，重放 200 |
| `GET /v1/payment-orders/{id}` | 按支付中心订单号查询 |
| `GET /v1/payment-orders?out_trade_no=...` | 按业务订单号查询 |
| `POST /v1/payment-orders/{id}/close` | 关闭待支付订单；已关闭重复调用幂等返回 200 |
| `POST /v1/refunds` | 发起退款（幂等）；首次 201，重放 200 |
| `GET /v1/refunds/{id}` | 查询退款单 |

`provider` 支持 `mock`、`wechat` 与 `alipay`。使用真实渠道前必须通过 Admin API 配置该 app 的对应商户凭据，否则下单/退款返回 503 `provider_unavailable`（下单在落库前即被拒绝）。微信订单的 `pay_url` 为上游返回的 `h5_url`；支付宝订单的 `pay_url` 为带 RSA2 签名的支付宝 WAP 收银台跳转 URL。微信 `out_trade_no` 使用支付中心订单 ID（`pay_...`），退款 `out_refund_no` 使用退款 ID（`rf_...`）；支付宝 `out_trade_no` 同用订单 ID，`out_request_no` 同用退款 ID。`description` 为空时默认商品描述为 `支付订单`；微信 `payer_client_ip` 取请求连接地址（H5 场景字段）。

```bash
# 1) 创建订单
curl -sS -X POST http://127.0.0.1:8080/v1/payment-orders \
  -H "Authorization: Bearer $PAY_API_KEY" -H "Content-Type: application/json" \
  -d '{"out_trade_no":"recharge_20261218_001","account_ref":"acct_demo","provider":"mock","amount_fen":500,"currency":"CNY","description":"充值","expires_in_seconds":900,"metadata":{"plan":"vip30"}}'
# 响应包含 id（pay_...）、status=pending、pay_url（mock 时为 PUBLIC_BASE_URL/v1/mock/pay/<id>）

# 2) 模拟支付成功（无 app 凭据的联调端点；仅 MOCK_PAY_ENABLED=true 时可用）
curl -sS -X POST "http://127.0.0.1:8080/v1/mock/pay/$ORDER_ID"
# 再次调用幂等返回 paid，不改变 paid_at / provider_trade_no；状态迁移会写入 outbox 事件（若已配置 Webhook）

# 3) 查询订单
curl -sS "http://127.0.0.1:8080/v1/payment-orders/$ORDER_ID" -H "Authorization: Bearer $PAY_API_KEY"

# 4) 发起部分退款（Mock 即时 success）
curl -sS -X POST http://127.0.0.1:8080/v1/refunds \
  -H "Authorization: Bearer $PAY_API_KEY" -H "Content-Type: application/json" \
  -d "{\"order_id\":\"$ORDER_ID\",\"app_refund_no\":\"refund_001\",\"amount_fen\":200,\"reason\":\"部分退款\"}"
```

订单状态：`pending`、`paid`、`closed`、`failed`。退款状态：`processing`、`success`、`failed`。

### 幂等语义

- **下单**：同一 `(app_id, out_trade_no)` 且 `account_ref`、`provider`、`amount_fen`、`currency`、`description` 一致时返回原订单；任一不一致返回 409 `idempotency_conflict`；`metadata`/`expires_in_seconds` 不参与冲突判定。
- **退款**：同一 `(app_id, app_refund_no)` 且 `order_id`、`amount_fen` 一致时返回原退款单；不一致返回 409 `idempotency_conflict`；`reason` 不参与冲突判定。同一订单同一时刻只允许一笔 `processing` 退款。
- **支付确认**：重复 mock 支付返回 200 与原支付数据，不重复发事件；已关闭或已过期订单返回 409 `order_not_pending` / `order_expired`。
- 渠道下单失败时订单置 `failed` 并返回错误；业务重试应使用新的 `out_trade_no`。

### 常见错误码

| HTTP | code | 含义 |
| --- | --- | --- |
| 400 | `invalid_request` / `invalid_amount` / `invalid_currency` / `invalid_provider` | 请求参数/URL/渠道名不合法 |
| 401 | `unauthorized` | 缺少/错误 API Key 或 Admin Token |
| 403 | `admin_disabled` | 未配置 `ADMIN_TOKEN` |
| 404 | `order_not_found` / `refund_not_found` / `app_not_found` / `key_not_found` / `webhook_not_found` / `outbox_event_not_found` | 资源不存在，或订单/退款/Key 不属于当前 app |
| 409 | `app_exists` / `app_disabled` / `key_exists` / `idempotency_conflict` / `order_not_pending` / `order_expired` / `order_not_paid` / `refund_in_progress` / `refund_exceeds_amount` / `refund_not_processing` / `outbox_not_replayable` | 状态冲突或幂等参数冲突 |
| 502 | `provider_error` | 渠道调用失败（当前 Mock 不会触发） |
| 503 | `provider_unavailable` / `webhook_unavailable` | 渠道未启用或该 app 未配置/已删除（如 `MOCK_PAY_ENABLED=false`、wechat/alipay 无渠道配置）或加密器未配置 |

## Webhook 事件与签名

### 事件信封

Outbox 中保存并由 worker 原样 POST 的请求体是 JSON 信封（`Content-Type: application/json`）：

```json
{
  "event_id": "evt_0123456789abcdef01234567",
  "type": "payment.succeeded",
  "occurred_at": "2026-12-18T01:30:00.123456+08:00",
  "app_id": "persona_ar",
  "data": {
    "order_id": "pay_...",
    "out_trade_no": "recharge_20261218_001",
    "account_ref": "acct_demo",
    "provider": "mock",
    "amount_fen": 500,
    "currency": "CNY",
    "description": "充值",
    "status": "paid",
    "provider_trade_no": "MOCK-pay_...",
    "paid_at": "2026-12-18T01:30:00+08:00",
    "closed_at": null,
    "refunded_fen": 0,
    "metadata": {"plan": "vip30"}
  }
}
```

当前事件类型：

| `type` | 触发迁移 | `data` 关键字段 |
| --- | --- | --- |
| `payment.succeeded` | 订单 `pending → paid`（重复 mock 支付不触发） | 订单快照：`order_id`、`out_trade_no`、`account_ref`、`provider`、`amount_fen`、`currency`、`description`、`status`、`provider_trade_no`、`paid_at`、`closed_at`、`refunded_fen`、`metadata` |
| `order.closed` | 待支付订单手动关闭或过期惰性关闭 | 订单快照：同上，`status=closed`、`closed_at` 非空 |
| `refund.succeeded` | 退款 `processing → success` | `refund_id`、`order_id`、`out_trade_no`、`account_ref`、`provider`、`app_refund_no`、`amount_fen`、`status=success`、`provider_refund_no`、`reason`、`failure_reason=""`、`created_at`、`finished_at` |
| `refund.failed` | 退款 `processing → failed` | 同上，`status=failed`、`provider_refund_no=""`、`failure_reason` 非空、`finished_at` 非空；订单 `refunded_fen` 不变 |

事件入队规则：

- 事件写入 outbox 与状态迁移在同一数据库事务，迁移回滚则事件不落库。
- 仅当 app 已配置且启用 Webhook 端点时入队；未配置或已删除端点的状态迁移不产生新事件（不会追溯补发历史事件）。
- 同一业务状态只迁移一次，因此对应事件只入队一次（如重复关闭已关单、重复退款幂等重放、重复 mock 支付都不再产生事件）。

### 请求头与签名

每次投递尝试 HTTP POST 到配置的 Webhook URL，带以下请求头：

| Header | 值 |
| --- | --- |
| `Content-Type` | `application/json` |
| `User-Agent` | `payment_center-webhook/1` |
| `X-Pay-Event-Id` | 事件信封中的 `event_id`（全局唯一，形如 `evt_<24 hex>`） |
| `X-Pay-Timestamp` | 本次发送尝试的 Unix 秒级时间戳（十进制字符串） |
| `X-Pay-Signature` | `hex(HMAC-SHA256(secret, X-Pay-Timestamp + "." + raw_body_bytes))` |

其中 `secret` 是配置 Webhook 时返回的完整 `whsec_...` 字符串（UTF-8 作为 HMAC key），`raw_body_bytes` 是请求体的原始字节（验签前不要把 JSON 解析后再序列化）。

接收方验签参考（Go 伪代码）：

```go
body, _ := io.ReadAll(r.Body)
ts := r.Header.Get("X-Pay-Timestamp")
// 1) 校验 ts 与当前时间偏差（建议 ±5 分钟）
// 2) 用本地保存的 webhook secret 重算 HMAC-SHA256(secret, ts + "." + body)
mac := hmac.New(sha256.New, []byte(webhookSecret))
mac.Write([]byte(ts))
mac.Write([]byte("."))
mac.Write(body)
want := hex.EncodeToString(mac.Sum(nil))
if !hmac.Equal([]byte(r.Header.Get("X-Pay-Signature")), []byte(want)) { http.Error(w, "bad signature", 401); return }
// 3) 解析信封，按 event_id 幂等去重；先完成幂等入账再返回 2xx
```

### 投递语义、重试与死信

- **至少一次（at-least-once）**：成功投递后不再重发；worker 崩溃、租约过期或不确定结果可能造成重复投递，消费者必须按 `event_id` 幂等；事件可能乱序到达。
- 仅 HTTP 2xx 视为成功；不跟随重定向（3xx 视为失败）；读取响应体上限 4 KiB；单次请求超时默认 10 秒。
- 失败后递增 `attempts`，记录截断到 500 字符的 `last_error`；未达 `WEBHOOK_MAX_ATTEMPTS` 时保持 `pending` 并按退避表安排 `next_attempt_at`。
- 默认退避（按新尝试序号）：第 1 次失败后 1 分钟、第 2 次 5 分钟、第 3 次 30 分钟、第 4 次 2 小时、第 5 次 6 小时、第 6 次起 24 小时。
- 达到 `WEBHOOK_MAX_ATTEMPTS`（默认 7）后事件状态置 `dead`，不再自动重试；可按下方运维 API 查询并在修复端点后人工重放。
- worker 领取事件使用 `FOR UPDATE SKIP LOCKED` + 30 秒租约，支持多实例部署；调用外部 HTTP 不持有数据库事务/行锁。
- 端点配置在事件入队后被删除或禁用：已入队的事件由 worker 标记 `dead`（`last_error=webhook endpoint missing/disabled`），不再投递。
- 可通过下方 `GET /v1/admin/outbox-events` 查询事件状态、错误与重放审计字段。

### 运维查询与死信重放

- `GET /v1/admin/outbox-events`（`X-Admin-Token`）：列出 outbox 事件（按 `id` 倒序）。字段含 `id`、`event_id`、`app_id`、`event_type`、`aggregate_id`、`payload`（完整信封）、`status`、`attempts`、`next_attempt_at`、`last_error`、`created_at`、`delivered_at`、`replay_count`、`last_replayed_at`；不包含任何 Webhook secret。
- 过滤参数：`app_id`、`status`（`pending|delivered|dead`）、`event_type`（`payment.succeeded|order.closed|refund.succeeded|refund.failed`）、`aggregate_id`（订单 ID 或退款 ID）；分页参数：`limit`（1–100，默认 20）与 `before_id`（正整数，取 `id < before_id` 的更旧事件）。`next_before_id` 非空表示还有更旧的一页，传入下一请求的 `before_id`；无更多时为 `null`。非法参数返回 400 `invalid_request`。
- `POST /v1/admin/outbox-events/{eventID}/replay`（`X-Admin-Token`）：**仅 `dead` 事件可重放**（事件 ID 格式 `evt_<24 位小写 hex>`）。成功返回 200 与更新后的完整事件记录；未知事件 404 `outbox_event_not_found`；非 dead（pending/delivered）409 `outbox_not_replayable`；Webhook 加密器未配置 503 `webhook_unavailable`。
- 重放效果：同一行事件保留原 `event_id`、`payload`、`event_type`、`aggregate_id`，状态重置为 `pending`，`attempts=0`、`last_error=""`、`delivered_at=null`、`next_attempt_at=now`（worker 下次轮询即可领取）；`replay_count` 自增 1 并记录 `last_replayed_at`。并发重放同一 dead 事件时行锁保证只有一个请求成功，其余返回 409。
- 重放后 worker 使用该 app **当前**的 Webhook URL/secret 投递；`X-Pay-Timestamp` 与 `X-Pay-Signature` 按本次尝试重新生成，事件 `event_id` 与 payload 不变。若端点仍缺失/禁用，worker 会再次将事件置 `dead`。消费者必须继续按 `event_id` 幂等去重。
- 重放不会追溯补发历史未入队事件（只有已存在的 dead 事件可重放）；目前没有管理界面，仅有上述 JSON API。

### 安全说明

- 业务 API Key 仅在签发响应出现一次；数据库仅保存 `SHA-256(secret)`；日志不记录凭据/请求体。 吊销 API Key 保留首次 `revoked_at` 并立即令认证 401；禁用 app 令其全部 key 立即 401、不可签发新 key/配置 Webhook，重新启用不恢复已吊销 key。
- Webhook secret 以 AES-256-GCM 加密后存入 `app_webhooks.secret_ciphertext`，明文仅在 `PUT .../webhook` 响应出现一次；加密主密钥来自环境变量 `WEBHOOK_ENCRYPTION_KEY`，不落库、不写日志。
- 微信/支付宝渠道商户配置（含 APIv3 密钥、商户私钥、平台/支付宝公钥等）整包以 AES-256-GCM 加密后存入 `app_channel_configs.config_ciphertext`；Admin API 与列表只返回非敏感元数据，密钥不落日志、不在响应回显。`WEBHOOK_ENCRYPTION_KEY` 是 Webhook 与渠道凭据共用主密钥。
- 回调审计 `callback_notifications` 保存验签通过通知的原始报文与微信验签头（可能含渠道通知中的交易/买方信息），仅 Admin Token 可查询；列表不返回原文、仅详情返回。审计不替代验签，且当前不做自动清理/归档，需运维按数据保留策略处理。
- 支付宝商户私钥与网关调用只在服务端；WAP 收银台 URL 含 RSA2 签名但不含私钥；异步通知必须用支付宝公钥验签后再入账/退款，验签失败/金额或归属不符不得变更状态且日志不记原始通知表单。
- 所有业务查询都带 `app_id` 过滤；跨租户访问订单/退款按不存在（404）处理。
- Webhook URL 仅接受 `https://`（全局任何域名）或本地回环 `http://localhost` / `http://127.0.0.1` / `http://[::1]`；拒绝 URL userinfo 与 `#` fragment；解析 URL 后拒绝重定向。当前尚未实现出站 IP allowlist / DNS 解析后私网拦截，生产需配合受限出站网络。
- `MOCK_PAY_ENABLED` 默认关闭；Mock 支付端点在 API 层、Service 层与 provider 层三重检查；**生产严禁开启**。
- `ADMIN_TOKEN` 为空时管理 API 禁用；生产应使用长随机值并通过密钥管理注入。仓库不包含真实商户证书/密钥；`.env` 已忽略。
- 资金合规：真实接入时每个经营主体应使用自己的商户号，避免资金池/二清风险；详见 persona_ar 的设计评估文档。

## 微信支付 H5 渠道（待真实商户号实盘联调）

已实现范围：微信支付 H5 下单（`POST /v3/pay/transactions/h5`）、退款（`POST /v3/refund/domestic/refunds`）以及支付/退款通知验签与状态推进。**尚未使用真实商户号实盘联调**；自动化测试基于 mock 上游 HTTP 与测试 RSA 密钥，不能替代真实渠道验收。

### 下单与退款适配

- 每 app 的微信商户配置由 Admin API `PUT .../channels/wechat` 加密保存（`app_channel_configs`），`DELETE` 后该 app 的新微信订单/退款返回 503 `provider_unavailable`，回调也返回 503。
- 微信下单的 `out_trade_no` 是支付中心订单 ID（`pay_...`），退款 `out_refund_no` 是退款 ID（`rf_...`）。`notify_url` 由 `PUBLIC_BASE_URL` 派生：`{PUBLIC_BASE_URL}/v1/callbacks/wechat/{appID}/payment` 与 `.../refund`；**生产 `PUBLIC_BASE_URL` 必须为 https**。
- H5 下单请求使用 APIv3 商户 RSA 签名（`WECHATPAY2-SHA256-RSA2048 mchid,nonce_str,timestamp,serial_no,signature`），请求体包含 `appid`、`mchid`、`description`、`out_trade_no`、`time_expire`（CST +08:00）、`notify_url`、`amount.total/currency`、`scene_info.payer_client_ip` 与 `h5_info.type=Wap`；`payer_client_ip` 取 HTTP 连接远端地址。上游返回的 `h5_url` 原样作为订单 `pay_url`。`description` 为空时默认 `支付订单`。
- 退款请求体包含 `out_trade_no`、`out_refund_no`、`reason`、`amount.refund/total/currency`（total 为原订单金额）与 `notify_url`。上游同步返回：`SUCCESS` → 退款 `success`；`PROCESSING` → 退款保持 `processing` 并等待回调；其他状态/非 200 → 退款 `failed` 且返回 provider 错误（HTTP 502）。
- `WECHAT_API_BASE` 默认 `https://api.mch.weixin.qq.com`，可在本地测试指向 mock 网关；生产不要改到不可信地址。

### 回调端点与验签

微信回调端点为公开端点（不需要业务 API Key，微信不会携带）：

| 方法与路径 | 用途 |
| --- | --- |
| `POST /v1/callbacks/wechat/{appID}/payment` | 支付结果通知 |
| `POST /v1/callbacks/wechat/{appID}/refund` | 退款结果通知 |

处理步骤：
1. 按 `appID` 取出该 app 的微信商户配置，构造当前商户适配器（未配置/已删除 → 503）。
2. 验签：读取 `Wechatpay-Timestamp`、`Wechatpay-Nonce`、`Wechatpay-Signature`，使用平台公钥对 `timestamp + "\n" + nonce + "\n" + 原始请求体 + "\n"` 做 RSA-SHA256 验证（原始字节，不得重序列化）。
3. 解密 `resource`：要求 `algorithm=AEAD_AES_256_GCM`，以 `api_v3_key` 做 AES-256-GCM 解密（使用 `resource.nonce` 与 `resource.associated_data`）。
4. 业务校验：
   - 支付：`trade_state=SUCCESS`、解密后 `appid`/`mchid` 与配置一致、订单存在且 `order.app_id` 等于路径 appID、`order.provider=wechat`、`amount.total` 等于订单金额、`transaction_id` 非空；通过 `MarkOrderPaid` 幂等置 paid（已支付订单若 transaction_id 不一致则拒绝）。
   - 退款：`out_refund_no` 是该 app 的退款 ID、`out_trade_no` 等于原订单 ID、原订单/provider 归属一致、`amount.total`/`amount.refund` 分别等于订单金额/退款金额。`SUCCESS` 要求 `refund_id` 非空并调用 `CompleteRefund`（重复通知幂等；已结算的 `provider_refund_no` 必须一致）；`CLOSED`/`ABNORMAL` 调用 `FailRefund`；`PROCESSING` 等中间状态直接应答成功待后续通知，不改变本地状态。
5. 应答：成功 HTTP 200 `{"code":"SUCCESS","message":"成功"}`；校验/状态失败 HTTP 400 `{"code":"FAIL","message":"处理失败"}`（渠道会重试）；渠道配置缺失 503 同 FAIL 体。失败不改变订单/退款状态，日志只记 appID/类型/错误类型，不记原始报文、签名或密钥。

当前限制：未校验回调时间窗（依赖验签、状态机幂等与终态不可逆）；平台证书尚未支持自动轮换/多平台证书；`payer_client_ip` 当前取 HTTP 连接 RemoteAddr，部署在反向代理后需增加可信代理/真实 IP 配置（尚未实现）；真实商户实盘前需补足并完成联调。回调通知审计已落库（见管理 API），无自动清理/归档策略。

## 支付宝手机网站支付（WAP，待真实商户号实盘联调）

已实现范围：`alipay.trade.wap.pay` 收银台 URL 构造、`alipay.trade.refund` 同步退款、支付宝异步通知验签（支付与退款共用同一端点）。**仅使用 mock 网关与测试 RSA 密钥验证，尚未使用真实商户号实盘联调**；不包含 APP/PC/小程序支付。

### 下单与退款

- 每 app 的支付宝配置通过 `PUT /v1/admin/apps/{appID}/channels/alipay` 加密保存，字段 `app_id`（支付宝应用 ID）、`private_key_pem`（商户 RSA 私钥）、`public_key_pem`（支付宝公钥）；`DELETE .../channels/alipay` 后该 app 的新支付宝订单/退款返回 503 `provider_unavailable`（新订单不落库），回调返回 503 `failure`。
- `ALIPAY_GATEWAY` 默认 `https://openapi.alipay.com/gateway.do`，可指向测试/沙箱网关；生产不要改到不可信地址。`notify_url` 由 `PUBLIC_BASE_URL` 派生为 `{PUBLIC_BASE_URL}/v1/callbacks/alipay/{appID}/notify`，生产 `PUBLIC_BASE_URL` 必须为 https。
- 下单（`provider=alipay`）不调用支付宝网关，而是返回跳转 URL：`{ALIPAY_GATEWAY}?` 公共参数 `app_id`、`method=alipay.trade.wap.pay`、`charset=utf-8`、`sign_type=RSA2`、`timestamp`（东八区 `2006-01-02 15:04:05`）、`version=1.0`、`notify_url`、`biz_content`、`sign`。`biz_content` 含 `out_trade_no=支付中心订单 ID（pay_...）`、`total_amount`（分转元、两位小数字符串）、`subject=description`（空则 `支付订单`）、`product_code=QUICK_WAP_WAY`、`time_expire`（订单过期时间转东八区）。签名：非空参数按 ASCII 升序、`k=v` 以 `&` 连接（仅排除 `sign`），商户私钥 RSA-SHA256（PKCS#1 v1.5）签名后 Base64。支付宝返回的 URL 原样保存为订单 `pay_url`。
- 退款通过 `POST` 表单调用网关：公共参数 `method=alipay.trade.refund` 等 + `biz_content`（`out_trade_no=订单 ID`、`refund_amount` 元字符串、`out_request_no=退款 ID（rf_...）`、`refund_reason`（空则 `退款`））。响应 `alipay_trade_refund_response.code=10000` → 本地退款立即 `success`，`provider_refund_no=trade_no`（`fund_change=N` 视为同请求幂等已退，仍成功）；其他 `code` 或非 2xx → 退款 `failed`（`failure_reason` 含 `code`/`sub_msg` 或 HTTP 状态摘要），API 返回 502 `provider_error`；网络/解析错误同样失败并返回 502。**同步响应验签**：HTTP 2xx 后取根 JSON 中 `alipay_trade_refund_response` 节点的原始字节（`json.RawMessage`，保留字段顺序/空白/转义，不重新序列化），用支付宝公钥对该原始字节做 RSA-SHA256（PKCS#1 v1.5）验证 `sign`（Base64；必填）；缺签名/缺节点/签名篡改/不匹配都按校验失败处理 → 退款 `failed` 且 API 502 `provider_error`。

### 异步通知与验签

公开端点：`POST /v1/callbacks/alipay/{appID}/notify`，`application/x-www-form-urlencoded`，请求体大小上限 1MiB（不需要业务 API Key）。

1. 按 `appID` 取该 app 的支付宝配置，构造适配器；未配置/不可解密 → HTTP 503，纯文本 `failure`。
2. 验签：取表单中非空参数，按参数名 ASCII 升序、`k=v` 以 `&` 连接（排除 `sign` 与 `sign_type`），用支付宝公钥（`public_key_pem`）对 RSA-SHA256 签名验签；缺 `sign`/编码错误/签名不符均拒绝。
3. 校验表单 `app_id` 等于本渠道配置的支付宝应用 ID，否则拒绝（400 `failure`）。
4. 退款分支：表单含 `refund_fee` 或 `out_biz_no` 时走退款通知：用 `out_biz_no`（缺省回退 `out_request_no`）作为退款 ID 在本 app 内查退款；`out_trade_no` 若提供必须等于原订单 ID；原订单必须为 `provider=alipay`；`refund_fee` 精确解析为分后必须等于退款金额；`trade_no` 非空并作为 `provider_refund_no` 幂等调用 `CompleteRefund`（已结算需一致）；重复通知不重复计入 `refunded_fen`。
5. 支付分支：`trade_status` 必须为 `TRADE_SUCCESS` 或 `TRADE_FINISHED`；`trade_no` 非空；按 `out_trade_no`（支付中心订单 ID）取订单，校验 `order.app_id` 归属、`order.provider=alipay`、`total_amount` 精确解析为分等于 `order.amount_fen`；调用 `MarkOrderPaid` 幂等置 paid（已支付订单 `trade_no` 不一致则拒绝）。
6. 应答：成功 HTTP 200 纯文本 `success`；验签/字段/归属/金额/状态校验失败 HTTP 400 纯文本 `failure`（支付宝会重试）；渠道未配置 503 `failure`。失败不得改变订单/退款状态；日志不记录原始表单、签名或密钥。

当前限制：仅 mock 网关 + 测试 RSA 密钥验证、未实盘联调；未校验通知时间窗；无退款查询/重试补偿与对账；不支持 APP/PC/小程序支付。回调通知审计已落库（见管理 API），无自动清理/归档策略。

## 数据模型

- `apps(app_id PK, name, status, created_at)`
- `app_api_keys(key_id PK, app_id, secret_hash, created_at, revoked_at)`：只保存 `SHA-256(secret)`，不保存明文。
- `payment_orders(id PK, app_id, out_trade_no, account_ref, provider, amount_fen, currency, description, status, provider_trade_no, pay_url, expires_at, paid_at, closed_at, refunded_fen, metadata jsonb, created_at, updated_at)`；唯一 `(app_id, out_trade_no)`；渠道流水号部分唯一（真实多商户接入时需按商户配置调整）。
- `refunds(id PK, app_id, order_id, app_refund_no, amount_fen, status, provider_refund_no, reason, failure_reason, created_at, updated_at, finished_at)`；唯一 `(app_id, app_refund_no)`；`refunded_fen <= amount_fen` 由 CHECK 与行锁保证。
- `app_webhooks(app_id PK, url, secret_ciphertext, enabled, created_at, updated_at)`：每 app 唯一 Webhook 端点与加密签名密钥。
- `app_channel_configs(app_id, provider, config_ciphertext, enabled, created_at, updated_at)`：每 app 每渠道一条商户配置，主键 `(app_id, provider)`；凭据整包 AES-256-GCM 加密。
- `outbox_events(id bigserial PK, event_id unique, app_id, event_type, aggregate_id, payload jsonb, status pending/delivered/dead, attempts, next_attempt_at, last_error, created_at, delivered_at, replay_count, last_replayed_at)`：部分索引 `(next_attempt_at, id) WHERE status='pending'` 支持到期领取；`(app_id, created_at, id)` 便于审计。
- `callback_notifications(id bigserial PK, app_id, provider, kind, outcome, error_code, error_message, order_id, provider_trade_no, raw_body, headers jsonb, created_at)`：仅保存验签/商户校验通过的通知投递；`raw_body` 原始报文、`headers` 微信验签头；索引 `(id DESC)`、`(app_id, id DESC)`、`(app_id, order_id, id DESC)`。
- 迁移由 `schema_migrations` 记录，PostgreSQL 会话级 advisory lock 防止多实例并发迁移。

## 测试与检查

```bash
gofmt -l .
go vet ./...
# 无数据库时数据库集成测试自动 skip
TEST_DATABASE_URL="postgres://payment_center:payment_center@127.0.0.1:5432/payment_center_test?sslmode=disable" \
  go test -v ./...
```

CI（`.github/workflows/ci.yml`）在 Postgres 18.4 service 上执行 gofmt、go vet、`go test -race -v ./...` 和 Docker 构建验证。

测试覆盖：
- API：管理鉴权、app/API Key 签发（校验数据库仅存哈希）、订单字段/校验/幂等/冲突/租户隔离、关闭/过期、Mock 支付幂等、部分/全额退款、退款幂等冲突/超额拦截/跨租户隔离、Mock 关闭 404；
- 租户生命周期：app 列表（升序）/单项查询/PATCH 状态（禁用、幂等、非法 400、未知 404）；API Key 列表不泄漏 secret 明文/哈希（仅元数据）；吊销后旧 key 401 且幂等保留首次 `revoked_at`；跨 app 吊销 404 `key_not_found` 且不影响他 app key；禁用 app 后有效 key 全部 401、签发新 key/配置 Webhook 返回 409 `app_disabled`；重新启用后未吊销 key 恢复、已吊销 key 仍无效、可签发新 key。
- Store：并发支付确认、过期落库、并发退款申请防并发处理中、并发结算只生效一次、超额拒绝；
- Webhook：配置鉴权/URL 策略/未知 app；secret 加密存储且不出现在密文；加密/解密往返与篡改/错密钥拒绝；`payment.succeeded`、`order.closed`（手动与过期）、`refund.succeeded`、`refund.failed` 事件内容与 HMAC 签名校验；重复支付/重复关闭不发额外事件；首次 500 后重试成功使用相同 `event_id` 与请求体且 `attempts=2`；持续 500 达上限置 `dead` 后不再投递；secret 轮换、删除端点后不再入队事件。
- Outbox 管理：列表/过滤（status、event_type、aggregate_id、app_id 空结果 `events:[]`）/limit+before_id 游标分页、无 Admin Token 401；非法过滤/分页参数 400；未知/非法 eventID、已 delivered 事件重放 404/400/409；并发重放 5 个请求仅 1 个 200、其余 409；重放后 `status=pending, attempts=0, replay_count=1, last_replayed_at` 非空、payload/event_id 保持不变；worker 按当前端点 secret 重新签名投递后 `status=delivered, attempts=1`，再次重放被拒且不再投递。
- 微信渠道（mock 上游 + 测试 RSA 密钥）：provider 单测覆盖 H5 下单/退款的 APIv3 Authorization 五段签名、商户 RSA 签名验证、请求字段（appid/mchid/out_trade_no/time_expire/amount/scene_info/notify_url/refund 金额与 out_refund_no）、回调 RSA 验签 + AES-256-GCM 解密、错误签名/篡改/错误 appid/mchid；API 集成覆盖渠道配置鉴权/未知 app/非法 provider/非法 PEM 400 且不回显密钥、响应与 DB 密文无 secret、下单前未配置 503 不落单、配置后微信订单 pay_url=h5_url、HTTP Auth 签名验证、幂等重放不重复调上游、支付回调成功/重复幂等/篡改/缺头/金额不符/商户不符拒绝、未知 app 回调 503、退款 PROCESSING→异步 SUCCESS 幂等结算/CLOSED 失败不改 refunded_fen、删除渠道幂等 204 后新订单 503。
- 支付宝渠道（mock 网关 + 测试 RSA 密钥）：provider 单测覆盖 WAP URL RSA2 签名验证/字段与 `time_expire`/默认 subject、`alipay.trade.refund` 表单签名/字段、同步响应节点 RSA2 验签（含带空白原始节点）、缺签/缺节点/篡改拒绝、`code=10000`（含 `fund_change=N` 幂等成功）/业务失败/HTTP 非 2xx 映射、回调验签/篡改/缺签/错误 app_id、`ParseYuanToFen` 严格解析；API 集成覆盖渠道配置鉴权/未知 app/非法 provider/非法私钥 400 且不回显输入、响应/列表/DB 密文不含 PEM、未配置下单 503 且不落单、WAP pay_url 签名与 biz_content、幂等重放不调上游、支付通知成功/重复幂等/篡改/缺签/app_id 不符/金额不符/未知 app 503/正确后 paid/trade_no 不一致拒绝、同步退款成功与幂等重放、同步退款业务失败 502 且退款 failed/refunded_fen 不变、同步退款响应篡改 502/退款 failed/订单不变、异步退款通知幂等结算、删除渠道幂等 204 后新订单 503。
- 回调通知审计（迁移 0005）：双渠道真实 Postgres 集成覆盖微信支付 accepted/金额不符 rejected/篡改 body 与未知 app 不落库、微信退款缺 refund_id rejected 与正确 accepted、支付宝支付篡改签名不落库/金额不符 rejected/正确 accepted、支付宝退款异步通知 accepted；验证列表摘要不含原文与 headers、详情返回原始 body/微信头、计数/过滤（provider/kind/outcome/order_id/app_id 空数组）/limit+before_id 游标全量倒序无重复/非法过滤与分页 400/无 Admin Token 401/详情 400/404；重跑微信与支付宝既有全流程测试通过（审计插入不影响状态机与幂等）。

## 路线图

1. **真实渠道与多商户**：微信支付 H5 与支付宝 WAP 渠道适配器、每 app 加密渠道配置已实现（待真实商户号实盘联调）；接下来：真实商户沙箱/实盘联调、微信平台证书自动轮换与更细的商户/应用配置校验。
2. **异步退款与对账**：微信退款回调 `PROCESSING → success/failed` 与支付宝同步退款/退款通知已支持；接下来：支付宝退款失败/查询补偿、渠道退款查询/重试、下载渠道账单与订单/退款对账、差异告警。
3. **管理与运维**：渠道回调审计原文查询已落库；继续订单/退款补查、管理后台、操作审计、API Key 轮换编排与过期策略；Prometheus 指标、限流、请求追踪。
4. **安全加固**：Webhook 出站 IP allowlist/私网拦截、主密钥轮换与重加密迁移、密钥管理集成、备份与恢复演练。
5. **SDK 与集成**：Go 客户端、OpenAPI、Webhook 验签辅助库；persona_ar 消费签名事件按 `event_id` 幂等更新业务账。
6. **平台边界**：Apple IAP/Google Play Billing 遵循各自平台规则，不纳入通用支付网关范围。

## License

[MIT](LICENSE)
