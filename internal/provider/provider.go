package provider

import "context"

// ChargeRequest 是向渠道发起支付的请求（支付中心已落单/预分配订单号后调用）。
type ChargeRequest struct {
	OrderID     string
	AppID       string
	AmountFen   int64
	Currency    string
	Description string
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
	Reason          string
}

// RefundResult 是渠道退款结果。Status 取 processing/success/failed。
type RefundResult struct {
	Status           string
	ProviderRefundNo string
	FailureReason    string
}

// Provider 是支付渠道适配器契约。真实渠道（微信/支付宝等）的异步回调接收、验签与
// 商户配置属于后续迭代；当前只实现本地/测试用 mock 渠道。
type Provider interface {
	Name() string
	CreatePayment(ctx context.Context, req ChargeRequest) (*ChargeResult, error)
	Refund(ctx context.Context, req RefundRequest) (*RefundResult, error)
}
