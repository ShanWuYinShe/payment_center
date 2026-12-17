package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// UpsertWebhookEndpoint 为 app 配置（或替换）唯一的 Webhook 端点与加密后的签名密钥。
func (s *Store) UpsertWebhookEndpoint(ctx context.Context, appID, rawURL, secretCiphertext string) (*domain.WebhookEndpoint, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.GetApp(ctx, appID); err != nil {
		return nil, err
	}
	now := s.now()
	var e domain.WebhookEndpoint
	err := s.pool.QueryRow(ctx, `INSERT INTO app_webhooks (app_id, url, secret_ciphertext, enabled, created_at, updated_at)
		VALUES ($1,$2,$3,true,$4,$4)
		ON CONFLICT (app_id) DO UPDATE SET url=EXCLUDED.url, secret_ciphertext=EXCLUDED.secret_ciphertext,
			enabled=true, updated_at=EXCLUDED.updated_at
		RETURNING app_id, url, secret_ciphertext, enabled, created_at, updated_at`,
		appID, rawURL, secretCiphertext, now).
		Scan(&e.AppID, &e.URL, &e.SecretCiphertext, &e.Enabled, &e.CreatedAt, &e.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// GetWebhookEndpoint 读取 app 的 Webhook 配置（含签名密钥密文，仅供服务端/worker 使用）。
func (s *Store) GetWebhookEndpoint(ctx context.Context, appID string) (*domain.WebhookEndpoint, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	var e domain.WebhookEndpoint
	err := s.pool.QueryRow(ctx, `SELECT app_id, url, secret_ciphertext, enabled, created_at, updated_at FROM app_webhooks WHERE app_id=$1`, appID).
		Scan(&e.AppID, &e.URL, &e.SecretCiphertext, &e.Enabled, &e.CreatedAt, &e.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrWebhookNotFound
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// DeleteWebhookEndpoint 删除 app 的 Webhook 配置；未配置时幂等返回 nil，app 不存在返回 ErrAppNotFound。
func (s *Store) DeleteWebhookEndpoint(ctx context.Context, appID string) error {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.GetApp(ctx, appID); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM app_webhooks WHERE app_id=$1`, appID)
	return err
}

func newEventID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "evt_" + hex.EncodeToString(b), nil
}

func orderEventData(o *domain.Order) map[string]any {
	meta := any(o.Metadata)
	if len(o.Metadata) == 0 {
		meta = map[string]any{}
	}
	return map[string]any{
		"order_id": o.ID, "out_trade_no": o.OutTradeNo, "account_ref": o.AccountRef,
		"provider": o.Provider, "amount_fen": o.AmountFen, "currency": o.Currency,
		"description": o.Description, "status": o.Status, "provider_trade_no": o.ProviderTradeNo,
		"paid_at": o.PaidAt, "closed_at": o.ClosedAt, "refunded_fen": o.RefundedFen, "metadata": meta,
	}
}

func refundEventData(o *domain.Order, r *domain.Refund) map[string]any {
	return map[string]any{
		"refund_id": r.ID, "order_id": o.ID, "out_trade_no": o.OutTradeNo, "account_ref": o.AccountRef,
		"provider": o.Provider, "app_refund_no": r.AppRefundNo, "amount_fen": r.AmountFen, "status": r.Status,
		"provider_refund_no": r.ProviderRefundNo, "reason": r.Reason, "failure_reason": r.FailureReason,
		"created_at": r.CreatedAt, "finished_at": r.FinishedAt,
	}
}

// enqueueEventTx 只在 app 已配置且启用 Webhook 时写入 outbox 事件（与状态迁移同一事务）。
func (s *Store) enqueueEventTx(ctx context.Context, tx pgx.Tx, appID, eventType, aggregateID string, data map[string]any, now time.Time) error {
	var enabled bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_webhooks WHERE app_id=$1 AND enabled)`, appID).Scan(&enabled); err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	eventID, err := newEventID()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(domain.OutboxEventEnvelope{
		EventID: eventID, Type: eventType, OccurredAt: now, AppID: appID, Data: data,
	})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO outbox_events (event_id, app_id, event_type, aggregate_id, payload, status, attempts, next_attempt_at, last_error, created_at)
		VALUES ($1,$2,$3,$4,$5::jsonb,$6,0,$7,'',$8)`,
		eventID, appID, eventType, aggregateID, string(payload), domain.OutboxStatusPending, now, now)
	return err
}

func (s *Store) enqueueOrderEventTx(ctx context.Context, tx pgx.Tx, eventType string, o *domain.Order, now time.Time) error {
	return s.enqueueEventTx(ctx, tx, o.AppID, eventType, o.ID, orderEventData(o), now)
}

func (s *Store) enqueueRefundEventTx(ctx context.Context, tx pgx.Tx, eventType string, o *domain.Order, r *domain.Refund, now time.Time) error {
	return s.enqueueEventTx(ctx, tx, r.AppID, eventType, r.ID, refundEventData(o, r), now)
}

// ClaimDueWebhookEvents 用 FOR UPDATE SKIP LOCKED 领取到期 pending 事件并租约化 next_attempt_at，
// 便于多实例 worker 安全并发领取；返回按 id 升序排列。
func (s *Store) ClaimDueWebhookEvents(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]domain.OutboxEvent, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if lease <= 0 {
		lease = 30 * time.Second
	}
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	rows, err := s.pool.Query(ctx, `WITH due AS (
		SELECT id FROM outbox_events
		WHERE status=$3 AND next_attempt_at <= $1
		ORDER BY id
		FOR UPDATE SKIP LOCKED
		LIMIT $4
	)
	UPDATE outbox_events e
	SET next_attempt_at = $2
	FROM due WHERE e.id = due.id
	RETURNING e.id, e.event_id, e.app_id, e.event_type, e.payload::text, e.attempts`,
		now, now.Add(lease), domain.OutboxStatusPending, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.OutboxEvent, 0)
	for rows.Next() {
		var ev domain.OutboxEvent
		var payload string
		if err := rows.Scan(&ev.ID, &ev.EventID, &ev.AppID, &ev.EventType, &payload, &ev.Attempts); err != nil {
			return nil, err
		}
		ev.Payload = []byte(payload)
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// MarkWebhookDelivered 记录一次成功投递（2xx）；事件已非 pending 时不处理。
func (s *Store) MarkWebhookDelivered(ctx context.Context, eventID string, deliveredAt time.Time) error {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	_, err := s.pool.Exec(ctx, `UPDATE outbox_events SET status=$2, attempts=attempts+1, delivered_at=$3, last_error='' WHERE event_id=$1 AND status=$4`,
		eventID, domain.OutboxStatusDelivered, deliveredAt, domain.OutboxStatusPending)
	return err
}

// MarkWebhookRetry 记录一次失败：递增 attempts，达到 maxAttempts 置 dead，否则按 nextAttemptAt 安排重试。
// 返回新的 attempts 与是否 dead；事件已不在 pending 时返回 (0,false,nil)。
func (s *Store) MarkWebhookRetry(ctx context.Context, eventID, errMsg string, nextAttemptAt time.Time, maxAttempts int) (attempts int, dead bool, err error) {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	var status string
	err = s.pool.QueryRow(ctx, `UPDATE outbox_events
		SET attempts=attempts+1,
			last_error=$2,
			status=CASE WHEN attempts+1 >= $3 THEN $4 ELSE $5 END,
			next_attempt_at=CASE WHEN attempts+1 >= $3 THEN next_attempt_at ELSE $6 END
		WHERE event_id=$1 AND status=$7
		RETURNING attempts, status`,
		eventID, errMsg, maxAttempts, domain.OutboxStatusDead, domain.OutboxStatusPending, nextAttemptAt, domain.OutboxStatusPending).
		Scan(&attempts, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return attempts, status == domain.OutboxStatusDead, nil
}

// MarkWebhookDead 将事件直接置 dead（端点缺失/禁用、密钥无法解密等永久失败）。
func (s *Store) MarkWebhookDead(ctx context.Context, eventID, reason string) error {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	_, err := s.pool.Exec(ctx, `UPDATE outbox_events SET status=$2, attempts=attempts+1, last_error=$3 WHERE event_id=$1 AND status=$4`,
		eventID, domain.OutboxStatusDead, reason, domain.OutboxStatusPending)
	return err
}
