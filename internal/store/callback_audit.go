package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// CallbackAuditFilter 是回调通知审计查询的过滤条件（空字符串表示不过滤）。
type CallbackAuditFilter struct {
	AppID    string
	Provider string
	Kind     string
	Outcome  string
	OrderID  string
	BeforeID int64
	Limit    int
}

const callbackSummaryCols = `id, app_id, provider, kind, outcome, error_code, error_message, order_id, provider_trade_no, created_at`

func scanCallbackNotification(row pgx.Row, withDetail bool) (*domain.CallbackNotification, error) {
	var rec domain.CallbackNotification
	if withDetail {
		var rawBody, headers string
		err := row.Scan(&rec.ID, &rec.AppID, &rec.Provider, &rec.Kind, &rec.Outcome, &rec.ErrorCode, &rec.ErrorMessage,
			&rec.OrderID, &rec.ProviderTradeNo, &rec.CreatedAt, &rawBody, &headers)
		if err != nil {
			return nil, err
		}
		rec.RawBody = rawBody
		rec.Headers = json.RawMessage(headers)
		return &rec, nil
	}
	err := row.Scan(&rec.ID, &rec.AppID, &rec.Provider, &rec.Kind, &rec.Outcome, &rec.ErrorCode, &rec.ErrorMessage,
		&rec.OrderID, &rec.ProviderTradeNo, &rec.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// InsertCallbackNotification 插入一条回调审计记录（调用方已完成签名验证并判定 outcome）。
// 同一通知的重复投递会插入多条记录（按投递次数审计）；本函数不修改订单/退款状态。
func (s *Store) InsertCallbackNotification(ctx context.Context, rec *domain.CallbackNotification) error {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	headers := strings.TrimSpace(string(rec.Headers))
	if headers == "" {
		headers = "{}"
	}
	return s.pool.QueryRow(ctx, `INSERT INTO callback_notifications
		(app_id, provider, kind, outcome, error_code, error_message, order_id, provider_trade_no, raw_body, headers, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11) RETURNING id`,
		rec.AppID, rec.Provider, rec.Kind, rec.Outcome, rec.ErrorCode, rec.ErrorMessage, rec.OrderID, rec.ProviderTradeNo,
		rec.RawBody, headers, rec.CreatedAt).Scan(&rec.ID)
}

// ListCallbackNotifications 按 id 倒序返回审计摘要页（不包含 raw_body 与 headers）；多取一行用于计算 hasMore。
func (s *Store) ListCallbackNotifications(ctx context.Context, f CallbackAuditFilter) ([]domain.CallbackNotification, bool, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	args := make([]any, 0, 7)
	where := make([]string, 0, 6)
	add := func(clause string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(clause, len(args)))
	}
	if f.AppID != "" {
		add("app_id=$%d", f.AppID)
	}
	if f.Provider != "" {
		add("provider=$%d", f.Provider)
	}
	if f.Kind != "" {
		add("kind=$%d", f.Kind)
	}
	if f.Outcome != "" {
		add("outcome=$%d", f.Outcome)
	}
	if f.OrderID != "" {
		add("order_id=$%d", f.OrderID)
	}
	if f.BeforeID > 0 {
		add("id<$%d", f.BeforeID)
	}
	query := "SELECT " + callbackSummaryCols + " FROM callback_notifications"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY id DESC LIMIT $%d", len(args)+1)
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	records := make([]domain.CallbackNotification, 0, limit+1)
	for rows.Next() {
		rec, err := scanCallbackNotification(rows, false)
		if err != nil {
			return nil, false, err
		}
		records = append(records, *rec)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(records) > limit
	if hasMore {
		records = records[:limit]
	}
	return records, hasMore, nil
}

// GetCallbackNotification 返回单条审计详情（含 raw_body 与 headers）；不存在返回 ErrCallbackNotificationNotFound。
func (s *Store) GetCallbackNotification(ctx context.Context, id int64) (*domain.CallbackNotification, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	rec, err := scanCallbackNotification(s.pool.QueryRow(ctx, `SELECT `+callbackSummaryCols+`, raw_body, headers::text FROM callback_notifications WHERE id=$1`, id), true)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrCallbackNotificationNotFound
	}
	if err != nil {
		return nil, err
	}
	return rec, nil
}
