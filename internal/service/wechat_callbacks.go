package service

import (
	"context"
	"fmt"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// HandleWechatPaymentNotify 验签/解密微信支付回调，校验商户、订单归属与金额后幂等确认支付。
// 返回 nil 才应应答渠道成功；任何校验/状态错误返回非 nil，由渠道按失败重试。
func (s *Service) HandleWechatPaymentNotify(ctx context.Context, appID string, headers map[string]string, body []byte) error {
	p, err := s.wechatProviderForApp(ctx, appID)
	if err != nil {
		return err
	}
	n, err := p.VerifyPaymentNotify(headers, body)
	if err != nil {
		return err
	}
	if n.TradeState != "SUCCESS" {
		return fmt.Errorf("%w: wechat trade_state=%s", domain.ErrNotifyValidation, n.TradeState)
	}
	if n.TransactionID == "" {
		return fmt.Errorf("%w: wechat notification missing transaction_id", domain.ErrNotifyValidation)
	}
	order, err := s.store.GetOrderAny(ctx, n.OutTradeNo)
	if err != nil {
		return err
	}
	if order.AppID != appID || order.Provider != domain.ProviderWechat {
		return fmt.Errorf("%w: order does not belong to this wechat channel", domain.ErrNotifyValidation)
	}
	if n.AmountFen != order.AmountFen {
		return fmt.Errorf("%w: wechat payment amount mismatch", domain.ErrAmountMismatch)
	}
	paid, _, err := s.store.MarkOrderPaid(ctx, order.ID, n.TransactionID)
	if err != nil {
		return err
	}
	if paid.ProviderTradeNo != n.TransactionID {
		return fmt.Errorf("%w: wechat transaction_id does not match paid order", domain.ErrNotifyValidation)
	}
	return nil
}

// HandleWechatRefundNotify 验签/解密微信退款回调，校验商户、订单/退款归属与金额后幂等结算或标记失败。
func (s *Service) HandleWechatRefundNotify(ctx context.Context, appID string, headers map[string]string, body []byte) error {
	p, err := s.wechatProviderForApp(ctx, appID)
	if err != nil {
		return err
	}
	n, err := p.VerifyRefundNotify(headers, body)
	if err != nil {
		return err
	}
	if n.OutRefundNo == "" {
		return fmt.Errorf("%w: wechat refund notification missing out_refund_no", domain.ErrNotifyValidation)
	}
	refund, err := s.store.GetRefundByID(ctx, appID, n.OutRefundNo)
	if err != nil {
		return err
	}
	order, err := s.store.GetOrderByID(ctx, appID, refund.OrderID)
	if err != nil {
		return err
	}
	if order.Provider != domain.ProviderWechat || order.ID != n.OutTradeNo {
		return fmt.Errorf("%w: refund notification does not belong to this wechat order", domain.ErrNotifyValidation)
	}
	if n.AmountTotalFen != order.AmountFen || n.AmountRefundFen != refund.AmountFen {
		return fmt.Errorf("%w: wechat refund amount mismatch", domain.ErrAmountMismatch)
	}
	switch n.RefundStatus {
	case "SUCCESS":
		if n.RefundID == "" {
			return fmt.Errorf("%w: wechat refund notification missing refund_id", domain.ErrNotifyValidation)
		}
		settled, _, err := s.store.CompleteRefund(ctx, appID, refund.ID, n.RefundID)
		if err != nil {
			return err
		}
		if settled.ProviderRefundNo != n.RefundID {
			return fmt.Errorf("%w: wechat refund_id does not match settled refund", domain.ErrNotifyValidation)
		}
		return nil
	case "CLOSED", "ABNORMAL":
		_, err := s.store.FailRefund(ctx, appID, refund.ID, "wechat refund status "+n.RefundStatus)
		return err
	default:
		// PROCESSING 等中间状态：应答成功等待后续通知，不改本地状态。
		return nil
	}
}
