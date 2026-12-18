package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
	"github.com/ShanWuYinShe/payment_center/internal/store"
)

const (
	maxAccountRefBytes  = 128
	maxDescriptionRunes = 256
	maxReasonRunes      = 500
	maxMetadataBytes    = 4096
	minExpiresInSec     = 60
	maxExpiresInSec     = 86400
)

var (
	refPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)
	appPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{1,31}$`)
)

// Options 是支付核心服务参数。
type Options struct {
	MinAmountFen   int64
	MaxAmountFen   int64
	DefaultTTL     time.Duration
	MockPayEnabled bool
	// WebhookCipher 用于加密保存每个 app 的 Webhook 签名密钥；为 nil 时配置 Webhook 返回 ErrWebhookUnavailable。
	WebhookCipher *WebhookCipher
	// WebhookMaxAttempts 是单事件最大投递尝试次数，达到后事件置 dead；<=0 时默认 7。
	WebhookMaxAttempts int
	// WebhookLease 是 worker 领取事件后的租约时长，崩溃后租约到期可被重新领取；<=0 时默认 30s。
	WebhookLease time.Duration
	// WebhookDeliveryTimeout 是单次 Webhook HTTP 请求超时；<=0 时默认 10s。
	WebhookDeliveryTimeout time.Duration
	// WebhookBackoff 根据新的尝试序号（从 1 开始）返回重试延迟；为 nil 时使用默认退避表。
	WebhookBackoff func(attempt int) time.Duration
	// PublicBaseURL 用于生成渠道异步通知地址（微信回调 /v1/callbacks/wechat/{appID}/...）；生产应为 https。
	PublicBaseURL string
	// WechatAPIBase 是微信支付 API 基址；为空默认 https://api.mch.weixin.qq.com。
	WechatAPIBase string
	// AlipayGateway 是支付宝开放平台网关；为空默认 https://openapi.alipay.com/gateway.do。
	AlipayGateway string
}

// Service 编排支付订单/退款状态机与渠道调用。
type Service struct {
	store              *store.Store
	providers          map[string]provider.Provider
	minAmountFen       int64
	maxAmountFen       int64
	defaultTTL         time.Duration
	mockPayEnabled     bool
	now                func() time.Time
	webhookCipher      *WebhookCipher
	webhookMaxAttempts int
	webhookLease       time.Duration
	webhookBackoff     func(attempt int) time.Duration
	webhookClient      *http.Client
	publicBaseURL      string
	wechatAPIBase      string
	alipayGateway      string
}

// New 创建 Service；providers 按 Name 注册。
func New(st *store.Store, providers []provider.Provider, opts Options) *Service {
	if opts.MinAmountFen <= 0 {
		opts.MinAmountFen = 1
	}
	if opts.MaxAmountFen < opts.MinAmountFen {
		opts.MaxAmountFen = opts.MinAmountFen
	}
	if opts.DefaultTTL <= 0 {
		opts.DefaultTTL = 15 * time.Minute
	}
	if opts.WebhookMaxAttempts <= 0 {
		opts.WebhookMaxAttempts = 7
	}
	if opts.WebhookLease <= 0 {
		opts.WebhookLease = 30 * time.Second
	}
	if opts.WebhookDeliveryTimeout <= 0 {
		opts.WebhookDeliveryTimeout = 10 * time.Second
	}
	if opts.WebhookBackoff == nil {
		opts.WebhookBackoff = defaultWebhookBackoff
	}
	if strings.TrimSpace(opts.PublicBaseURL) == "" {
		opts.PublicBaseURL = "http://127.0.0.1:8080"
	}
	if strings.TrimSpace(opts.WechatAPIBase) == "" {
		opts.WechatAPIBase = "https://api.mch.weixin.qq.com"
	}
	if strings.TrimSpace(opts.AlipayGateway) == "" {
		opts.AlipayGateway = "https://openapi.alipay.com/gateway.do"
	}
	client := &http.Client{
		Timeout: opts.WebhookDeliveryTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	s := &Service{
		store: st, providers: make(map[string]provider.Provider),
		minAmountFen: opts.MinAmountFen, maxAmountFen: opts.MaxAmountFen,
		defaultTTL: opts.DefaultTTL, mockPayEnabled: opts.MockPayEnabled, now: time.Now,
		webhookCipher: opts.WebhookCipher, webhookMaxAttempts: opts.WebhookMaxAttempts,
		webhookLease: opts.WebhookLease, webhookBackoff: opts.WebhookBackoff, webhookClient: client,
		publicBaseURL: strings.TrimRight(strings.TrimSpace(opts.PublicBaseURL), "/"),
		wechatAPIBase: strings.TrimRight(strings.TrimSpace(opts.WechatAPIBase), "/"),
		alipayGateway: strings.TrimSpace(opts.AlipayGateway),
	}
	for _, p := range providers {
		if p != nil {
			s.providers[p.Name()] = p
		}
	}
	return s
}

// IssuedAPIKey 是签发 API Key 的一次性响应（api_key 明文只在这里出现一次）。
type IssuedAPIKey struct {
	KeyID     string    `json:"key_id"`
	AppID     string    `json:"app_id"`
	APIKey    string    `json:"api_key"`
	CreatedAt time.Time `json:"created_at"`
}

// CreateApp 创建租户 app（app_id 只能小写字母/数字/下划线，2-32 位）。
func (s *Service) CreateApp(ctx context.Context, appID, name string) (*domain.App, error) {
	appID = strings.TrimSpace(appID)
	if !appPattern.MatchString(appID) {
		return nil, fmt.Errorf("%w: app_id must be 2-32 lowercase letters, digits or underscore", domain.ErrInvalidRequest)
	}
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > 80 || !utf8.ValidString(name) {
		return nil, fmt.Errorf("%w: name must be 1-80 characters", domain.ErrInvalidRequest)
	}
	return s.store.CreateApp(ctx, appID, name)
}

// IssueAPIKey 为 app 签发 API Key；secret 明文只在返回值出现一次，数据库只存哈希。
func (s *Service) IssueAPIKey(ctx context.Context, appID string) (*IssuedAPIKey, error) {
	app, err := s.store.GetApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if app.Status != domain.AppStatusActive {
		return nil, domain.ErrAppDisabled
	}
	keyID := "key_" + randomHex(8)
	secret := randomHex(32)
	sum := sha256.Sum256([]byte(secret))
	key, err := s.store.CreateAPIKey(ctx, appID, keyID, hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, err
	}
	return &IssuedAPIKey{KeyID: key.KeyID, AppID: key.AppID, APIKey: "pc_" + key.KeyID + "." + secret, CreatedAt: key.CreatedAt}, nil
}

// CreateOrderInput 是创建支付订单的业务输入。
type CreateOrderInput struct {
	OutTradeNo       string
	AccountRef       string
	Provider         string
	AmountFen        int64
	Currency         string
	Description      string
	ExpiresInSeconds int
	Metadata         json.RawMessage
	// PayerIP 由 HTTP 层从请求连接取得（不作为 JSON 字段信任客户端）；供微信 H5 下单 scene_info 使用。
	PayerIP string
}

func normalizeRefNo(field, value string) (string, error) {
	v := strings.TrimSpace(value)
	if !refPattern.MatchString(v) {
		return "", fmt.Errorf("%w: %s must be 1-64 chars of [A-Za-z0-9._:-]", domain.ErrInvalidRequest, field)
	}
	return v, nil
}

func validateDescription(field, value string, maxRunes int) (string, error) {
	v := strings.TrimSpace(value)
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > maxRunes {
		return "", fmt.Errorf("%w: %s must be valid UTF-8 and at most %d characters", domain.ErrInvalidRequest, field, maxRunes)
	}
	return v, nil
}

func (s *Service) validateOrderInput(req CreateOrderInput) (CreateOrderInput, string, time.Duration, json.RawMessage, error) {
	outNo, err := normalizeRefNo("out_trade_no", req.OutTradeNo)
	if err != nil {
		return req, "", 0, nil, err
	}
	prov := strings.ToLower(strings.TrimSpace(req.Provider))
	if prov == "" {
		return req, "", 0, nil, fmt.Errorf("%w: provider is required", domain.ErrInvalidProvider)
	}
	if !s.supportsProvider(prov) {
		return req, "", 0, nil, fmt.Errorf("%w: provider %q is not supported", domain.ErrInvalidProvider, prov)
	}
	if req.AmountFen < s.minAmountFen || req.AmountFen > s.maxAmountFen {
		return req, "", 0, nil, fmt.Errorf("%w: amount_fen must be between %d and %d", domain.ErrInvalidAmount, s.minAmountFen, s.maxAmountFen)
	}
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = domain.CurrencyCNY
	}
	if currency != domain.CurrencyCNY {
		return req, "", 0, nil, fmt.Errorf("%w: only CNY is supported", domain.ErrInvalidCurrency)
	}
	accountRef := strings.TrimSpace(req.AccountRef)
	if !utf8.ValidString(accountRef) || len(accountRef) > maxAccountRefBytes {
		return req, "", 0, nil, fmt.Errorf("%w: account_ref must be valid UTF-8 and at most %d bytes", domain.ErrInvalidRequest, maxAccountRefBytes)
	}
	desc, err := validateDescription("description", req.Description, maxDescriptionRunes)
	if err != nil {
		return req, "", 0, nil, err
	}
	ttl := s.defaultTTL
	if req.ExpiresInSeconds != 0 {
		if req.ExpiresInSeconds < minExpiresInSec || req.ExpiresInSeconds > maxExpiresInSec {
			return req, "", 0, nil, fmt.Errorf("%w: expires_in_seconds must be between %d and %d", domain.ErrInvalidRequest, minExpiresInSec, maxExpiresInSec)
		}
		ttl = time.Duration(req.ExpiresInSeconds) * time.Second
	}
	meta := json.RawMessage("{}")
	if len(req.Metadata) > 0 {
		if len(req.Metadata) > maxMetadataBytes || !json.Valid(req.Metadata) {
			return req, "", 0, nil, fmt.Errorf("%w: metadata must be valid JSON and at most %d bytes", domain.ErrInvalidRequest, maxMetadataBytes)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(req.Metadata, &obj); err != nil || obj == nil {
			return req, "", 0, nil, fmt.Errorf("%w: metadata must be a JSON object", domain.ErrInvalidRequest)
		}
		meta = req.Metadata
	}
	return CreateOrderInput{
		OutTradeNo: outNo, AccountRef: accountRef, Provider: prov, AmountFen: req.AmountFen,
		Currency: currency, Description: desc, ExpiresInSeconds: req.ExpiresInSeconds, Metadata: meta,
		PayerIP: strings.TrimSpace(req.PayerIP),
	}, prov, ttl, meta, nil
}

func sameOrderRequest(o *domain.Order, accountRef, prov string, amountFen int64, currency, description string) bool {
	return o.AccountRef == accountRef && o.Provider == prov && o.AmountFen == amountFen &&
		o.Currency == currency && o.Description == description
}

// CreateOrder 幂等创建支付订单：
// 同一 (app, out_trade_no) 且关键参数一致返回 created=false 的原订单；参数不一致返回 ErrIdempotencyConflict。
// 首次落库为 pending 后调用渠道下单写入 pay_url；渠道失败订单置 failed 并返回错误（失败后的业务重试应使用新 out_trade_no）。
func (s *Service) CreateOrder(ctx context.Context, appID string, req CreateOrderInput) (*domain.Order, bool, error) {
	clean, prov, ttl, meta, err := s.validateOrderInput(req)
	if err != nil {
		return nil, false, err
	}
	existing, err := s.store.GetOrderByOutTradeNo(ctx, appID, clean.OutTradeNo)
	if err == nil {
		if !sameOrderRequest(existing, clean.AccountRef, prov, clean.AmountFen, clean.Currency, clean.Description) {
			return nil, false, fmt.Errorf("%w: out_trade_no already exists with different parameters", domain.ErrIdempotencyConflict)
		}
		return existing, false, nil
	}
	if !errors.Is(err, domain.ErrOrderNotFound) {
		return nil, false, err
	}
	p, err := s.providerForApp(ctx, appID, prov)
	if err != nil {
		return nil, false, err
	}
	now := s.now()
	o := &domain.Order{
		ID: "pay_" + randomHex(12), AppID: appID, OutTradeNo: clean.OutTradeNo, AccountRef: clean.AccountRef,
		Provider: prov, AmountFen: clean.AmountFen, Currency: clean.Currency, Description: clean.Description,
		Status: domain.OrderPending, ExpiresAt: now.Add(ttl), Metadata: meta, CreatedAt: now, UpdatedAt: now,
	}
	created, err := s.store.ReserveOrder(ctx, o)
	if err != nil {
		return nil, false, err
	}
	if !created {
		existing, err := s.store.GetOrderByOutTradeNo(ctx, appID, clean.OutTradeNo)
		if err != nil {
			return nil, false, err
		}
		if !sameOrderRequest(existing, clean.AccountRef, prov, clean.AmountFen, clean.Currency, clean.Description) {
			return nil, false, fmt.Errorf("%w: out_trade_no already exists with different parameters", domain.ErrIdempotencyConflict)
		}
		return existing, false, nil
	}
	res, err := p.CreatePayment(ctx, provider.ChargeRequest{
		OrderID: o.ID, AppID: appID, AmountFen: o.AmountFen, Currency: o.Currency, Description: o.Description,
		ExpiresAt: o.ExpiresAt, PayerIP: clean.PayerIP,
	})
	if err != nil {
		_ = s.store.MarkOrderFailed(ctx, o.ID)
		if errors.Is(err, domain.ErrProviderUnavailable) {
			return nil, true, err
		}
		return nil, true, fmt.Errorf("%w: %v", domain.ErrProviderError, err)
	}
	updated, err := s.store.SetOrderPayURL(ctx, appID, o.ID, res.PayURL)
	if err != nil {
		return nil, true, err
	}
	return updated, true, nil
}

// GetOrder 取 app 内订单。
func (s *Service) GetOrder(ctx context.Context, appID, orderID string) (*domain.Order, error) {
	return s.store.GetOrderByID(ctx, appID, orderID)
}

// GetOrderByOutTradeNo 按业务单号取 app 内订单。
func (s *Service) GetOrderByOutTradeNo(ctx context.Context, appID, outTradeNo string) (*domain.Order, error) {
	clean, err := normalizeRefNo("out_trade_no", outTradeNo)
	if err != nil {
		return nil, err
	}
	return s.store.GetOrderByOutTradeNo(ctx, appID, clean)
}

// CloseOrder 关闭 app 内待支付订单。
func (s *Service) CloseOrder(ctx context.Context, appID, orderID string) (*domain.Order, error) {
	return s.store.CloseOrder(ctx, appID, orderID)
}

// MockPay 模拟渠道支付成功（仅 MOCK_PAY_ENABLED=true 且订单渠道为 mock 时可用）。
func (s *Service) MockPay(ctx context.Context, orderID string) (*domain.Order, bool, error) {
	if !s.mockPayEnabled {
		return nil, false, domain.ErrProviderUnavailable
	}
	o, err := s.store.GetOrderAny(ctx, orderID)
	if err != nil {
		return nil, false, err
	}
	if o.Provider != domain.ProviderMock {
		return nil, false, fmt.Errorf("%w: order provider is not mock", domain.ErrInvalidProvider)
	}
	return s.store.MarkOrderPaid(ctx, orderID, "MOCK-"+orderID)
}

// CreateRefundInput 是发起退款的输入。
type CreateRefundInput struct {
	OrderID     string
	AppRefundNo string
	AmountFen   int64
	Reason      string
}

// CreateRefund 发起退款：
// 同一 (app, app_refund_no) 且订单/金额一致返回 created=false 的原退款单；参数不一致返回 ErrIdempotencyConflict。
// 首次落 processing 后调用渠道退款；mock 即时成功则同一请求内结算为 success；渠道失败置 failed 并返回 ErrProviderError。
func (s *Service) CreateRefund(ctx context.Context, appID string, req CreateRefundInput) (*domain.Refund, bool, error) {
	orderID := strings.TrimSpace(req.OrderID)
	if orderID == "" || len(orderID) > 64 {
		return nil, false, fmt.Errorf("%w: order_id is required", domain.ErrInvalidRequest)
	}
	appRefundNo, err := normalizeRefNo("app_refund_no", req.AppRefundNo)
	if err != nil {
		return nil, false, err
	}
	if req.AmountFen <= 0 {
		return nil, false, fmt.Errorf("%w: amount_fen must be positive", domain.ErrInvalidAmount)
	}
	reason, err := validateDescription("reason", req.Reason, maxReasonRunes)
	if err != nil {
		return nil, false, err
	}
	refund, order, created, err := s.store.CreateRefundIntent(ctx, store.CreateRefundParams{
		ID: "rf_" + randomHex(12), AppID: appID, OrderID: orderID, AppRefundNo: appRefundNo,
		AmountFen: req.AmountFen, Reason: reason,
	})
	if err != nil {
		return nil, false, err
	}
	if !created {
		return refund, false, nil
	}
	p, err := s.providerForApp(ctx, appID, order.Provider)
	if err != nil {
		_, _ = s.store.FailRefund(ctx, appID, refund.ID, "provider unavailable")
		return nil, true, err
	}
	res, err := p.Refund(ctx, provider.RefundRequest{
		OrderID: order.ID, RefundID: refund.ID, AppID: appID, ProviderTradeNo: order.ProviderTradeNo,
		AmountFen: refund.AmountFen, OrderAmountFen: order.AmountFen, Reason: refund.Reason,
	})
	if err != nil {
		reason := err.Error()
		if len(reason) > maxReasonRunes {
			reason = reason[:maxReasonRunes]
		}
		_, _ = s.store.FailRefund(ctx, appID, refund.ID, reason)
		if errors.Is(err, domain.ErrProviderUnavailable) {
			return nil, true, err
		}
		return nil, true, fmt.Errorf("%w: %v", domain.ErrProviderError, err)
	}
	if res == nil {
		_, _ = s.store.FailRefund(ctx, appID, refund.ID, "empty provider refund result")
		return nil, true, fmt.Errorf("%w: empty provider refund result", domain.ErrProviderError)
	}
	switch res.Status {
	case domain.RefundSuccess:
		settled, _, err := s.store.CompleteRefund(ctx, appID, refund.ID, res.ProviderRefundNo)
		if err != nil {
			return nil, true, err
		}
		return settled, true, nil
	case domain.RefundProcessing:
		return refund, true, nil
	case domain.RefundFailed:
		failReason := strings.TrimSpace(res.FailureReason)
		if failReason == "" {
			failReason = "provider refund failed"
		}
		_, _ = s.store.FailRefund(ctx, appID, refund.ID, failReason)
		return nil, true, fmt.Errorf("%w: %s", domain.ErrProviderError, failReason)
	default:
		_, _ = s.store.FailRefund(ctx, appID, refund.ID, "unknown provider refund status"+res.Status)
		return nil, true, fmt.Errorf("%w: unknown provider refund status %q", domain.ErrProviderError, res.Status)
	}
}

// GetRefund 取 app 内退款单。
func (s *Service) GetRefund(ctx context.Context, appID, refundID string) (*domain.Refund, error) {
	return s.store.GetRefundByID(ctx, appID, refundID)
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return hex.EncodeToString(b)
}
