package service

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
)

// HandleAlipayNotify 验签支付宝异步通知；验签/商户校验通过后记录审计（accepted/rejected），再按字段选择退款或支付分支。
// 同一通知端点承载退款通知：表单含 refund_fee 或 out_biz_no 时走退款结算分支，否则按支付通知处理。
// 返回 nil 才应答应渠道 success；任何校验/状态错误返回非 nil，由渠道重试。
func (s *Service) HandleAlipayNotify(ctx context.Context, appID string, form url.Values, rawBody []byte) error {
	p, err := s.alipayProviderForApp(ctx, appID)
	if err != nil {
		return err
	}
	n, err := p.VerifyNotify(form)
	if err != nil {
		return err
	}
	kind := domain.CallbackKindPayment
	var innerErr error
	if form.Get("refund_fee") != "" || form.Get("out_biz_no") != "" {
		kind = domain.CallbackKindRefund
		innerErr = s.handleAlipayRefundNotify(ctx, appID, form, n)
	} else {
		innerErr = s.handleAlipayPaymentNotify(ctx, appID, n)
	}
	return s.recordCallbackAudit(ctx, appID, domain.ProviderAlipay, kind,
		n.OutTradeNo, n.TradeNo, rawBody, nil, innerErr)
}

func (s *Service) handleAlipayPaymentNotify(ctx context.Context, appID string, n *provider.AlipayNotification) error {
	if n.TradeStatus != "TRADE_SUCCESS" && n.TradeStatus != "TRADE_FINISHED" {
		return fmt.Errorf("%w: alipay trade_status=%s", domain.ErrNotifyValidation, n.TradeStatus)
	}
	if n.TradeNo == "" {
		return fmt.Errorf("%w: alipay notification missing trade_no", domain.ErrNotifyValidation)
	}
	order, err := s.store.GetOrderAny(ctx, n.OutTradeNo)
	if err != nil {
		return err
	}
	if order.AppID != appID || order.Provider != domain.ProviderAlipay {
		return fmt.Errorf("%w: order does not belong to this alipay channel", domain.ErrNotifyValidation)
	}
	fen, perr := provider.ParseYuanToFen(n.TotalAmount)
	if perr != nil || fen != order.AmountFen {
		return fmt.Errorf("%w: alipay payment amount mismatch", domain.ErrAmountMismatch)
	}
	paid, _, err := s.store.MarkOrderPaid(ctx, order.ID, n.TradeNo)
	if err != nil {
		return err
	}
	if paid.ProviderTradeNo != n.TradeNo {
		return fmt.Errorf("%w: alipay trade_no does not match paid order", domain.ErrNotifyValidation)
	}
	return nil
}

// handleAlipayRefundNotify 处理支付宝退款异步通知：按 out_biz_no/out_request_no（我方退款 ID）定位退款，
// 校验原订单归属与退款金额后幂等结算；trade_no 作为渠道退款流水记录（与同步退款响应一致）。
func (s *Service) handleAlipayRefundNotify(ctx context.Context, appID string, form url.Values, n *provider.AlipayNotification) error {
	refundID := strings.TrimSpace(n.OutBizNo)
	if refundID == "" {
		refundID = strings.TrimSpace(n.OutRequestNo)
	}
	if refundID == "" {
		return fmt.Errorf("%w: alipay refund notification missing out_biz_no/out_request_no", domain.ErrNotifyValidation)
	}
	refund, err := s.store.GetRefundByID(ctx, appID, refundID)
	if err != nil {
		return err
	}
	order, err := s.store.GetOrderByID(ctx, appID, refund.OrderID)
	if err != nil {
		return err
	}
	if order.Provider != domain.ProviderAlipay {
		return fmt.Errorf("%w: refund does not belong to an alipay order", domain.ErrNotifyValidation)
	}
	if n.OutTradeNo != "" && n.OutTradeNo != order.ID {
		return fmt.Errorf("%w: alipay refund notification order mismatch", domain.ErrNotifyValidation)
	}
	fen, perr := provider.ParseYuanToFen(n.RefundFee)
	if perr != nil || fen != refund.AmountFen {
		return fmt.Errorf("%w: alipay refund amount mismatch", domain.ErrAmountMismatch)
	}
	if n.TradeNo == "" {
		return fmt.Errorf("%w: alipay refund notification missing trade_no", domain.ErrNotifyValidation)
	}
	settled, _, err := s.store.CompleteRefund(ctx, appID, refund.ID, n.TradeNo)
	if err != nil {
		return err
	}
	if settled.ProviderRefundNo != n.TradeNo {
		return fmt.Errorf("%w: alipay trade_no does not match settled refund", domain.ErrNotifyValidation)
	}
	return nil
}
