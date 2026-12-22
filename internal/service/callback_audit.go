package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
	"github.com/ShanWuYinShe/payment_center/internal/store"
)

// CallbackAuditFilter 是回调审计管理查询参数（空字符串表示不过滤）。
type CallbackAuditFilter struct {
	AppID    string
	Provider string
	Kind     string
	Outcome  string
	OrderID  string
	BeforeID int64
	Limit    int
}

// callbackAuditErrorCode 将业务校验错误映射为稳定的审计错误码（不包含密钥/请求内容）。
func callbackAuditErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, domain.ErrOrderNotFound):
		return "order_not_found"
	case errors.Is(err, domain.ErrRefundNotFound):
		return "refund_not_found"
	case errors.Is(err, domain.ErrAmountMismatch):
		return "amount_mismatch"
	case errors.Is(err, domain.ErrMerchantMismatch):
		return "merchant_mismatch"
	case errors.Is(err, domain.ErrNotifyValidation):
		return "notify_validation_failed"
	case errors.Is(err, domain.ErrOrderNotPending):
		return "order_not_pending"
	case errors.Is(err, domain.ErrOrderExpired):
		return "order_expired"
	case errors.Is(err, domain.ErrRefundNotProcessing):
		return "refund_not_processing"
	case errors.Is(err, domain.ErrIdempotencyConflict):
		return "idempotency_conflict"
	case errors.Is(err, domain.ErrProviderUnavailable):
		return "provider_unavailable"
	default:
		return "callback_rejected"
	}
}

func truncateAuditMessage(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 500 {
		return string(r[:500]) + "..."
	}
	return string(r)
}

// recordCallbackAudit 在验签通过后记录一次通知投递的审计记录（accepted/rejected 均记录）。
// 审计写入失败时返回非 nil（即使业务逻辑已幂等成功），让渠道重试；重试时业务幂等且会再次尝试写入审计。
func (s *Service) recordCallbackAudit(ctx context.Context, appID, providerName, kind, orderID, providerTradeNo string, rawBody []byte, headers map[string]string, innerErr error) error {
	rec := &domain.CallbackNotification{
		AppID: appID, Provider: providerName, Kind: kind, Outcome: domain.CallbackOutcomeAccepted,
		OrderID: orderID, ProviderTradeNo: providerTradeNo, RawBody: string(rawBody), CreatedAt: s.now(),
	}
	if innerErr != nil {
		rec.Outcome = domain.CallbackOutcomeRejected
		rec.ErrorCode = callbackAuditErrorCode(innerErr)
		rec.ErrorMessage = truncateAuditMessage(innerErr.Error())
	}
	if len(headers) > 0 {
		b, err := json.Marshal(headers)
		if err == nil {
			rec.Headers = b
		}
	}
	if err := s.store.InsertCallbackNotification(ctx, rec); err != nil {
		if innerErr != nil {
			return fmt.Errorf("%w (callback audit insert failed: %v)", innerErr, err)
		}
		return fmt.Errorf("callback audit insert failed: %w", err)
	}
	return innerErr
}

// ListCallbackNotifications 校验过滤条件并按 id 倒序返回通知审计摘要页；nextBeforeID 非 nil 表示还有更旧记录。
func (s *Service) ListCallbackNotifications(ctx context.Context, f CallbackAuditFilter) ([]domain.CallbackNotification, *int64, error) {
	appID := strings.TrimSpace(f.AppID)
	if appID != "" && !appPattern.MatchString(appID) {
		return nil, nil, fmt.Errorf("%w: app_id filter is invalid", domain.ErrInvalidRequest)
	}
	providerName := strings.TrimSpace(f.Provider)
	switch providerName {
	case "", domain.ProviderWechat, domain.ProviderAlipay:
	default:
		return nil, nil, fmt.Errorf("%w: provider filter must be wechat or alipay", domain.ErrInvalidRequest)
	}
	kind := strings.TrimSpace(f.Kind)
	switch kind {
	case "", domain.CallbackKindPayment, domain.CallbackKindRefund:
	default:
		return nil, nil, fmt.Errorf("%w: kind filter must be payment or refund", domain.ErrInvalidRequest)
	}
	outcome := strings.TrimSpace(f.Outcome)
	switch outcome {
	case "", domain.CallbackOutcomeAccepted, domain.CallbackOutcomeRejected:
	default:
		return nil, nil, fmt.Errorf("%w: outcome filter must be accepted or rejected", domain.ErrInvalidRequest)
	}
	orderID := strings.TrimSpace(f.OrderID)
	if orderID != "" && !refPattern.MatchString(orderID) {
		return nil, nil, fmt.Errorf("%w: order_id filter is invalid", domain.ErrInvalidRequest)
	}
	if f.BeforeID < 0 {
		return nil, nil, fmt.Errorf("%w: before_id must be positive", domain.ErrInvalidRequest)
	}
	limit := f.Limit
	if limit == 0 {
		limit = 20
	}
	if limit < 1 || limit > 100 {
		return nil, nil, fmt.Errorf("%w: limit must be between 1 and 100", domain.ErrInvalidRequest)
	}
	records, hasMore, err := s.store.ListCallbackNotifications(ctx, store.CallbackAuditFilter{
		AppID: appID, Provider: providerName, Kind: kind, Outcome: outcome, OrderID: orderID,
		BeforeID: f.BeforeID, Limit: limit,
	})
	if err != nil {
		return nil, nil, err
	}
	var nextBeforeID *int64
	if hasMore && len(records) > 0 {
		id := records[len(records)-1].ID
		nextBeforeID = &id
	}
	return records, nextBeforeID, nil
}

// GetCallbackNotification 返回单条回调审计详情（含原始请求体与请求头）。
func (s *Service) GetCallbackNotification(ctx context.Context, id int64) (*domain.CallbackNotification, error) {
	if id <= 0 {
		return nil, fmt.Errorf("%w: callback notification id must be positive", domain.ErrInvalidRequest)
	}
	return s.store.GetCallbackNotification(ctx, id)
}
