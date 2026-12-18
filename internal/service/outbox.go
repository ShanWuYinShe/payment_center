package service

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
	"github.com/ShanWuYinShe/payment_center/internal/store"
)

var eventIDPattern = regexp.MustCompile(`^evt_[0-9a-f]{24}$`)

// OutboxFilter 是 outbox 管理查询参数（空字符串表示不过滤）。
type OutboxFilter struct {
	AppID       string
	Status      string
	EventType   string
	AggregateID string
	BeforeID    int64
	Limit       int
}

// ListOutboxEvents 校验过滤条件并按 id 倒序返回 outbox 事件页；nextBeforeID 非 nil 表示还有更旧的事件。
func (s *Service) ListOutboxEvents(ctx context.Context, f OutboxFilter) ([]domain.OutboxEventRecord, *int64, error) {
	appID := strings.TrimSpace(f.AppID)
	if appID != "" && !appPattern.MatchString(appID) {
		return nil, nil, fmt.Errorf("%w: app_id filter is invalid", domain.ErrInvalidRequest)
	}
	status := strings.TrimSpace(f.Status)
	switch status {
	case "", domain.OutboxStatusPending, domain.OutboxStatusDelivered, domain.OutboxStatusDead:
	default:
		return nil, nil, fmt.Errorf("%w: status filter must be pending, delivered or dead", domain.ErrInvalidRequest)
	}
	eventType := strings.TrimSpace(f.EventType)
	switch eventType {
	case "", domain.EventPaymentSucceeded, domain.EventOrderClosed, domain.EventRefundSucceeded, domain.EventRefundFailed:
	default:
		return nil, nil, fmt.Errorf("%w: event_type filter is not supported", domain.ErrInvalidRequest)
	}
	aggregateID := strings.TrimSpace(f.AggregateID)
	if aggregateID != "" && !refPattern.MatchString(aggregateID) {
		return nil, nil, fmt.Errorf("%w: aggregate_id filter is invalid", domain.ErrInvalidRequest)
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
	records, hasMore, err := s.store.ListOutboxEvents(ctx, store.OutboxFilter{
		AppID: appID, Status: status, EventType: eventType, AggregateID: aggregateID,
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

// ReplayOutboxEvent 人工重放 dead 的 outbox 事件；需 Webhook 加密器/worker 已启用。
// 事件保留原 event_id 与 payload，消费方应按 event_id 幂等去重；非 dead 返回 ErrOutboxNotReplayable。
func (s *Service) ReplayOutboxEvent(ctx context.Context, eventID string) (*domain.OutboxEventRecord, error) {
	if s.webhookCipher == nil {
		return nil, domain.ErrWebhookUnavailable
	}
	eventID = strings.TrimSpace(eventID)
	if !eventIDPattern.MatchString(eventID) {
		return nil, fmt.Errorf("%w: event_id is invalid", domain.ErrInvalidRequest)
	}
	return s.store.ReplayOutboxEvent(ctx, eventID, s.now())
}
