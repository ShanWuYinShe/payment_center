package provider

import (
	"context"
	"time"
)

// ChargeRequest 是向渠道发起支付的请求（支付中心已落单/预分配订单号后调用）。
type ChargeRequest struct {
	OrderID     string
	AppID       string
	AmountFen   int64
	Currency    string
	Description string
	ExpiresAt   time.Time
	PayerIP     string
}

// ChargeResult 是渠道下单结果；PayURL 给终端用户打开/调用完成支付。
type ChargeResult struct {
	PayURL string
}

// RefundRequest 是渠道退款请求。
type RefundRequest struct {
	OrderID         string
	RefundID        string
	AppID           string
	ProviderTradeNo string
	AmountFen       int64
	OrderAmountFen  int64
	Reason          string
}

// RefundResult 是渠道退款结果。Status 取 processing/success/failed。
type RefundResult struct {
	Status           string
	ProviderRefundNo string
	FailureReason    string
}

// Provider 是支付渠道适配器契约。真实渠道异步回调的验签方法由具体适配器提供，
// 由 service 统一校验商户/金额/归属并推进订单/退款状态机；mock 仅用于本地与测试。
type Provider interface {
	Name() string
	CreatePayment(ctx context.Context, req ChargeRequest) (*ChargeResult, error)
	Refund(ctx context.Context, req RefundRequest) (*RefundResult, error)
}
