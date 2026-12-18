package domain

import "errors"

// 领域错误由 API 层映射为稳定的错误码与 HTTP 状态。
var (
	ErrInvalidRequest      = errors.New("invalid request")
	ErrInvalidAmount       = errors.New("invalid amount")
	ErrInvalidCurrency     = errors.New("invalid currency")
	ErrInvalidProvider     = errors.New("invalid provider")
	ErrProviderUnavailable = errors.New("provider unavailable")
	ErrProviderError       = errors.New("provider error")
	ErrUnauthorized        = errors.New("unauthorized")
	ErrForbidden           = errors.New("forbidden")
	ErrAdminDisabled       = errors.New("admin disabled")
	ErrAppNotFound         = errors.New("app not found")
	ErrAppExists           = errors.New("app already exists")
	ErrKeyExists           = errors.New("api key already exists")
	ErrOrderNotFound       = errors.New("order not found")
	ErrOrderNotPending     = errors.New("order not pending")
	ErrOrderExpired        = errors.New("order expired")
	ErrOrderNotPaid        = errors.New("order not paid")
	ErrRefundNotFound      = errors.New("refund not found")
	ErrRefundInProgress    = errors.New("refund in progress")
	ErrRefundExceedsAmount = errors.New("refund exceeds amount")
	ErrRefundNotProcessing = errors.New("refund not processing")
	ErrIdempotencyConflict = errors.New("idempotency conflict")
	ErrWebhookUnavailable  = errors.New("webhook unavailable")
	ErrWebhookNotFound     = errors.New("webhook endpoint not found")
	ErrOutboxEventNotFound = errors.New("outbox event not found")
	ErrOutboxNotReplayable = errors.New("outbox event not replayable")
	ErrAppDisabled         = errors.New("app is disabled")
	ErrKeyNotFound         = errors.New("api key not found")
)
