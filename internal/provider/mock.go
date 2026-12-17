package provider

import (
	"context"
	"net/url"
	"strings"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// Mock 仅用于本地/CI 联调：不调用任何真实渠道，pay_url 指向 mock 确认端点。
// Enabled=false 时拒绝下单/退款，生产必须关闭（MOCK_PAY_ENABLED=false）。
type Mock struct {
	Enabled       bool
	PublicBaseURL string
}

func (m *Mock) Name() string { return domain.ProviderMock }

func (m *Mock) CreatePayment(_ context.Context, req ChargeRequest) (*ChargeResult, error) {
	if !m.Enabled {
		return nil, domain.ErrProviderUnavailable
	}
	base := strings.TrimRight(m.PublicBaseURL, "/")
	return &ChargeResult{PayURL: base + "/v1/mock/pay/" + url.PathEscape(req.OrderID)}, nil
}

func (m *Mock) Refund(_ context.Context, req RefundRequest) (*RefundResult, error) {
	if !m.Enabled {
		return nil, domain.ErrProviderUnavailable
	}
	return &RefundResult{Status: domain.RefundSuccess, ProviderRefundNo: "MOCKR-" + req.RefundID}, nil
}
