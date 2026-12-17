# payment_center

[![CI](https://github.com/ShanWuYinShe/payment_center/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/ShanWuYinShe/payment_center/actions/workflows/ci.yml)

跨项目多租户支付中心（Go + PostgreSQL）。面向多个业务项目复用支付能力：统一支付订单、退款、渠道适配、回调与事件、对账。

> **当前状态：MVP / Mock 渠道联调阶段。尚未接入微信支付、支付宝等真实渠道，不具备真实收款能力；`mock` 渠道仅用于本地与 CI 联调。**

## 目标与边界

支付中心负责：

- 多租户应用注册（`app_id`）与服务端 API Key 鉴权；
- 支付订单创建、幂等、过期关闭、支付确认状态机；
- 退款申请、幂等、防超退/重复结算状态机；
- 后续：真实渠道适配器（微信/支付宝）、渠道回调验签、多商户配置、签名 Webhook/outbox、渠道对账、管理后台。

支付中心不负责：业务项目的用户登录、余额钱包、会员/权益、积分/优惠券、LLM 计费等业务账。业务项目通过支付中心 API 创建订单，并在收到支付成功/退款事件后幂等更新自己的业务账。

设计与边界背景可参考 persona_ar 仓库的 [支付中心设计评估](https://github.com/ShanWuYinShe/persona_ar/blob/main/docs/architecture/payment-center.md)。

## 当前已实现（MVP）

| 能力 | 状态 |
| --- | --- |
| PostgreSQL 版本化迁移（`internal/store/migrations`） | 已实现 |
| 多租户 `app` 创建、API Key 签发（仅存 secret 哈希） | 已实现 |
| 支付订单：创建（按 `out_trade_no` 幂等）、按订单号/业务单号查询、关闭、过期惰性关闭、Mock 支付确认（幂等） | 已实现 |
| 退款：按 `app_refund_no` 幂等、部分/全额退款、超退拦截、处理中拦截、即时成功结算 | 已实现（Mock 同步） |
| 事务/行锁：同一订单并发支付确认、并发退款申请、并发结算 | 已实现并有集成测试 |
| Mock 渠道 | 已实现（仅本地/测试） |
| 真实微信/支付宝下单、回调验签、商户配置 | 未实现（路线图） |
| Outbox + 签名 Webhook 投递/重试、渠道对账、管理后台、限流指标 | 未实现（路线图） |

## 目录结构

```
cmd/paymentd/           HTTP 服务入口
internal/config/        环境变量配置
internal/domain/        领域模型、状态常量与错误
internal/provider/      渠道接口与 Mock 渠道
internal/store/         PostgreSQL 持久层、迁移 SQL、并发测试
internal/service/       业务编排、幂等/校验、渠道调用、API Key 鉴权
internal/api/           HTTP 路由、鉴权中间件、错误映射与端到端测试
```

## 快速开始

需要 Go 1.26+（CI 固定使用 Go 1.27.5）与 PostgreSQL 18。

```bash
# 1. 启动本地 Postgres（或使用已有实例）
docker compose up -d postgres

# 2. 准备环境变量（示例文件含本地占位值，禁止提交真实密钥）
cp .env.example .env
set -a; source .env; set +a

# 3. 启动（迁移自动执行）
go run ./cmd/paymentd

# 4. 健康检查
curl -sS http://127.0.0.1:8080/healthz
```

也可以直接 `docker compose up --build`（默认 `MOCK_PAY_ENABLED=false`、`ADMIN_TOKEN` 为空，需通过环境或 `.env` 设置）。

环境变量：

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `DATABASE_URL` | 必填 | PostgreSQL DSN，启动时自动迁移 |
| `PAYMENT_CENTER_ADDR` | `:8080` | HTTP 监听地址 |
| `PUBLIC_BASE_URL` | 由监听地址推导 | 生成 Mock `pay_url` 使用的对外基址 |
| `ADMIN_TOKEN` | 空（禁用 Admin API） | 创建 app/签发 API Key 的管理凭据；生产必须设置高强度随机值 |
| `MOCK_PAY_ENABLED` | `false` | 是否启用 mock 渠道与公开 mock 支付端点；生产必须为 `false` |
| `ORDER_MIN_AMOUNT_FEN` / `ORDER_MAX_AMOUNT_FEN` | `1` / `100000000` | 单笔订单金额上下限（分） |
| `ORDER_TTL_SECONDS` | `900` | 默认订单有效期（60–86400） |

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
```

### 业务 API（`Authorization: Bearer pc_<key_id>.<secret>`）

| 方法与路径 | 说明 |
| --- | --- |
| `POST /v1/payment-orders` | 创建支付订单（幂等）；首次 201，重放 200 |
| `GET /v1/payment-orders/{id}` | 按支付中心订单号查询 |
| `GET /v1/payment-orders?out_trade_no=...` | 按业务订单号查询 |
| `POST /v1/payment-orders/{id}/close` | 关闭待支付订单；已关闭重复调用幂等返回 200 |
| `POST /v1/refunds` | 发起退款（幂等）；首次 201，重放 200 |
| `GET /v1/refunds/{id}` | 查询退款单 |

```bash
# 1) 创建订单
curl -sS -X POST http://127.0.0.1:8080/v1/payment-orders \
  -H "Authorization: Bearer $PAY_API_KEY" -H "Content-Type: application/json" \
  -d '{"out_trade_no":"recharge_20261218_001","account_ref":"acct_demo","provider":"mock","amount_fen":500,"currency":"CNY","description":"充值","expires_in_seconds":900,"metadata":{"plan":"vip30"}}'
# 响应包含 id（pay_...）、status=pending、pay_url（mock 时为 PUBLIC_BASE_URL/v1/mock/pay/<id>）

# 2) 模拟支付成功（无 app 凭据的联调端点；仅 MOCK_PAY_ENABLED=true 时可用）
curl -sS -X POST "http://127.0.0.1:8080/v1/mock/pay/$ORDER_ID"
# 再次调用幂等返回 paid，不改变 paid_at / provider_trade_no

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
- **支付确认**：重复 mock 支付返回 200 与原支付数据；已关闭或已过期订单返回 409 `order_not_pending` / `order_expired`。
- 渠道下单失败时订单置 `failed` 并返回错误；业务重试应使用新的 `out_trade_no`。

### 常见错误码

| HTTP | code | 含义 |
| --- | --- | --- |
| 400 | `invalid_request` / `invalid_amount` / `invalid_currency` / `invalid_provider` | 请求参数或渠道名不合法 |
| 401 | `unauthorized` | 缺少/错误 API Key 或 Admin Token |
| 403 | `admin_disabled` | 未配置 `ADMIN_TOKEN` |
| 404 | `order_not_found` / `refund_not_found` / `app_not_found` | 资源不存在，或订单/退款不属于当前 app |
| 409 | `app_exists` / `key_exists` / `idempotency_conflict` / `order_not_pending` / `order_expired` / `order_not_paid` / `refund_in_progress` / `refund_exceeds_amount` / `refund_not_processing` | 状态冲突或幂等参数冲突 |
| 502 | `provider_error` | 渠道调用失败（当前 Mock 不会触发） |
| 503 | `provider_unavailable` | 渠道未启用（例如 `MOCK_PAY_ENABLED=false`） |

## 数据模型（`0001_init.sql`）

- `apps(app_id PK, name, status, created_at)`
- `app_api_keys(key_id PK, app_id, secret_hash, created_at, revoked_at)`：只保存 `SHA-256(secret)`，不保存明文。
- `payment_orders(id PK, app_id, out_trade_no, account_ref, provider, amount_fen, currency, description, status, provider_trade_no, pay_url, expires_at, paid_at, closed_at, refunded_fen, metadata jsonb, created_at, updated_at)`；唯一 `(app_id, out_trade_no)`；渠道流水号部分唯一。
- `refunds(id PK, app_id, order_id, app_refund_no, amount_fen, status, provider_refund_no, reason, failure_reason, created_at, updated_at, finished_at)`；唯一 `(app_id, app_refund_no)`；`refunded_fen <= amount_fen` 由 CHECK 与行锁双重保证。
- 迁移由 `schema_migrations` 记录，使用 PostgreSQL 会话级 advisory lock 防止多实例并发迁移。

## 安全说明

- 业务 API Key 仅在签发响应出现一次；内存/日志/数据库不保存明文 secret。
- 所有业务查询都带 `app_id` 过滤；跨租户访问订单/退款按不存在（404）处理。
- Mock 支付端点不需要业务凭据（用于模拟用户付款），因此 `MOCK_PAY_ENABLED` 默认关闭，**生产严禁开启**。
- `ADMIN_TOKEN` 为空时管理 API 禁用；生产应使用长随机值并通过密钥管理/环境变量注入。
- 仓库不包含真实商户证书/密钥；`.env` 已忽略。
- 资金合规：真实接入时每个经营主体应使用自己的商户号，避免资金池/二清风险；详见 persona_ar 的设计评估文档。

## 测试与检查

```bash
gofmt -l .
go vet ./...
# 无数据库时数据库集成测试自动 skip
TEST_DATABASE_URL="postgres://payment_center:payment_center@127.0.0.1:5432/payment_center_test?sslmode=disable" \
  go test -v ./...
```

CI（`.github/workflows/ci.yml`）在 Postgres 18.4 service 上执行 gofmt、go vet、`go test -race -v ./...` 和 Docker 构建验证。

测试覆盖：管理鉴权与签发 API Key（校验数据库仅存哈希）；下单字段/校验/幂等/冲突/租户隔离；关闭与过期；Mock 支付幂等；部分与全额退款、退款幂等与冲突、超额拦截、跨租户隔离；Postgres store 层并发支付确认、并发退款申请与并发结算；Mock 关闭时端点返回 404。

## 路线图

1. **真实渠道**：新增 `app_channel_configs`（每 app 商户配置/密钥引用），接入微信支付、支付宝下单与回调验签；真实渠道的 `pay_url` 与支付确认由回调驱动。
2. **事件投递**：同事务 outbox + 签名 Webhook（`payment.succeeded`、`order.closed`、`refund.succeeded`、`refund.failed`），指数退避重试与死信重放。
3. **异步退款与对账**：渠道退款回调、processing 状态推进、下载渠道账单与订单/退款对账、差异告警。
4. **管理能力**：订单/退款查询与补单 API、管理界面、API Key 吊销与轮换、操作审计。
5. **运维**：Prometheus 指标、限流、请求追踪、备份与恢复演练、多副本部署。
6. **SDK**：提供 Go 客户端及 OpenAPI 描述，方便 persona_ar 等项目接入。

## License

[MIT](LICENSE)
