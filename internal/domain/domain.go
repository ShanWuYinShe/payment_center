package domain

import (
	"encoding/json"
	"time"
)

const (
	OrderPending = "pending"
	OrderPaid    = "paid"
	OrderClosed  = "closed"
	OrderFailed  = "failed"

	RefundProcessing = "processing"
	RefundSuccess    = "success"
	RefundFailed     = "failed"

	ProviderMock   = "mock"
	ProviderWechat = "wechat"
	ProviderAlipay = "alipay"
	CurrencyCNY    = "CNY"

	AppStatusActive   = "active"
	AppStatusDisabled = "disabled"

	CallbackKindPayment = "payment"
	CallbackKindRefund  = "refund"

	CallbackOutcomeAccepted = "accepted"
	CallbackOutcomeRejected = "rejected"
)

// App 是一个接入 payment_center 的业务项目（租户）。
type App struct {
	ID        string    `json:"app_id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// APIKey 是 app 的服务端凭据元数据（只保存 secret 哈希，不保存/不回显明文）。
type APIKey struct {
	KeyID      string     `json:"key_id"`
	AppID      string     `json:"app_id"`
	SecretHash string     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

// Order 是一张支付订单。ID 是支付中心订单号；out_trade_no 是业务项目订单号（app 内唯一）。
type Order struct {
	ID              string          `json:"id"`
	AppID           string          `json:"app_id"`
	OutTradeNo      string          `json:"out_trade_no"`
	AccountRef      string          `json:"account_ref,omitempty"`
	Provider        string          `json:"provider"`
	AmountFen       int64           `json:"amount_fen"`
	Currency        string          `json:"currency"`
	Description     string          `json:"description,omitempty"`
	Status          string          `json:"status"`
	ProviderTradeNo string          `json:"provider_trade_no,omitempty"`
	PayURL          string          `json:"pay_url,omitempty"`
	ExpiresAt       time.Time       `json:"expires_at"`
	PaidAt          *time.Time      `json:"paid_at,omitempty"`
	ClosedAt        *time.Time      `json:"closed_at,omitempty"`
	RefundedFen     int64           `json:"refunded_fen"`
	Metadata        json.RawMessage `json:"metadata,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

// Refund 是一笔退款（全额或部分）。同一订单同一时刻只允许一笔 processing 退款。
type Refund struct {
	ID               string     `json:"id"`
	AppID            string     `json:"app_id"`
	OrderID          string     `json:"order_id"`
	AppRefundNo      string     `json:"app_refund_no"`
	AmountFen        int64      `json:"amount_fen"`
	Status           string     `json:"status"`
	ProviderRefundNo string     `json:"provider_refund_no,omitempty"`
	Reason           string     `json:"reason,omitempty"`
	FailureReason    string     `json:"failure_reason,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
}

const (
	EventPaymentSucceeded = "payment.succeeded"
	EventOrderClosed      = "order.closed"
	EventRefundSucceeded  = "refund.succeeded"
	EventRefundFailed     = "refund.failed"

	OutboxStatusPending   = "pending"
	OutboxStatusDelivered = "delivered"
	OutboxStatusDead      = "dead"
)

// WebhookEndpoint 是 app 的 Webhook 订阅配置；secret 密文只在服务端解密用于签名，绝不回显。
type WebhookEndpoint struct {
	AppID            string
	URL              string
	SecretCiphertext string
	Enabled          bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// OutboxEvent 是 Webhook worker 领取后投递所需的事件字段。
type OutboxEvent struct {
	ID        int64
	EventID   string
	AppID     string
	EventType string
	Payload   []byte
	Attempts  int
}

// OutboxEventEnvelope 是写入 outbox payload 的完整 Webhook 事件信封。
type OutboxEventEnvelope struct {
	EventID    string         `json:"event_id"`
	Type       string         `json:"type"`
	OccurredAt time.Time      `json:"occurred_at"`
	AppID      string         `json:"app_id"`
	Data       map[string]any `json:"data"`
}

// OutboxEventRecord 是 outbox 管理查询/重放返回的完整事件记录（不含任何 secret）。
type OutboxEventRecord struct {
	ID             int64           `json:"id"`
	EventID        string          `json:"event_id"`
	AppID          string          `json:"app_id"`
	EventType      string          `json:"event_type"`
	AggregateID    string          `json:"aggregate_id"`
	Payload        json.RawMessage `json:"payload"`
	Status         string          `json:"status"`
	Attempts       int             `json:"attempts"`
	NextAttemptAt  time.Time       `json:"next_attempt_at"`
	LastError      string          `json:"last_error"`
	CreatedAt      time.Time       `json:"created_at"`
	DeliveredAt    *time.Time      `json:"delivered_at"`
	ReplayCount    int             `json:"replay_count"`
	LastReplayedAt *time.Time      `json:"last_replayed_at"`
}

// CallbackNotification 是一条渠道回调通知审计记录。只有签名验证通过且商户标识匹配渠道配置的通知才会落库；
// 列表查询不返回 RawBody/Headers（omitempty 省略），详情查询返回完整原文与请求头。每次通知投递一条记录。
type CallbackNotification struct {
	ID              int64           `json:"id"`
	AppID           string          `json:"app_id"`
	Provider        string          `json:"provider"`
	Kind            string          `json:"kind"`
	Outcome         string          `json:"outcome"`
	ErrorCode       string          `json:"error_code,omitempty"`
	ErrorMessage    string          `json:"error_message,omitempty"`
	OrderID         string          `json:"order_id,omitempty"`
	ProviderTradeNo string          `json:"provider_trade_no,omitempty"`
	RawBody         string          `json:"raw_body,omitempty"`
	Headers         json.RawMessage `json:"headers,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
}

// AppChannelConfig 是 app 在某个渠道的商户配置记录；config_ciphertext 为加密后的凭据，仅服务端解密使用。
type AppChannelConfig struct {
	AppID            string
	Provider         string
	ConfigCiphertext string
	Enabled          bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
}
