package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
)

// HandleWechatPaymentNotify 验签/解密微信支付回调；验签/商户校验通过后记录审计，再校验订单归属与金额并幂等确认支付。
// 验签或渠道配置失败不落审计；签名有效但业务拒绝会记录 outcome=rejected。返回 nil 才应答应渠道成功。
func (s *Service) HandleWechatPaymentNotify(ctx context.Context, appID string, headers map[string]string, body []byte) error {
	p, err := s.wechatProviderForApp(ctx, appID)
	if err != nil {
		return err
	}
	n, err := p.VerifyPaymentNotify(headers, body)
	if err != nil {
		return err
	}
	innerErr := s.handleWechatPaymentNotify(ctx, appID, n)
	return s.recordCallbackAudit(ctx, appID, domain.ProviderWechat, domain.CallbackKindPayment,
		n.OutTradeNo, n.TransactionID, body, wechatAuditHeaders(headers), innerErr)
}

func (s *Service) handleWechatPaymentNotify(ctx context.Context, appID string, n *provider.WechatPaymentNotification) error {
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

// HandleWechatRefundNotify 验签/解密微信退款回调；验签/商户校验通过后记录审计，再校验订单/退款归属与金额。
func (s *Service) HandleWechatRefundNotify(ctx context.Context, appID string, headers map[string]string, body []byte) error {
	p, err := s.wechatProviderForApp(ctx, appID)
	if err != nil {
		return err
	}
	n, err := p.VerifyRefundNotify(headers, body)
	if err != nil {
		return err
	}
	innerErr := s.handleWechatRefundNotify(ctx, appID, n)
	return s.recordCallbackAudit(ctx, appID, domain.ProviderWechat, domain.CallbackKindRefund,
		n.OutTradeNo, n.RefundID, body, wechatAuditHeaders(headers), innerErr)
}

func (s *Service) handleWechatRefundNotify(ctx context.Context, appID string, n *provider.WechatRefundNotification) error {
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

func wechatAuditHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string, 4)
	for _, name := range []string{"Wechatpay-Timestamp", "Wechatpay-Nonce", "Wechatpay-Signature", "Wechatpay-Serial"} {
		if v := strings.TrimSpace(headers[name]); v != "" {
			out[name] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
