package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

const orderSelectCols = `id, app_id, out_trade_no, account_ref, provider, amount_fen, currency,
	COALESCE(description, ''), status, COALESCE(provider_trade_no, ''), COALESCE(pay_url, ''),
	expires_at, paid_at, closed_at, refunded_fen, COALESCE(metadata::text, '{}'), created_at, updated_at`

func scanOrder(row pgx.Row) (*domain.Order, error) {
	var o domain.Order
	var meta string
	err := row.Scan(&o.ID, &o.AppID, &o.OutTradeNo, &o.AccountRef, &o.Provider, &o.AmountFen, &o.Currency,
		&o.Description, &o.Status, &o.ProviderTradeNo, &o.PayURL, &o.ExpiresAt, &o.PaidAt, &o.ClosedAt,
		&o.RefundedFen, &meta, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, err
	}
	o.Metadata = json.RawMessage(meta)
	return &o, nil
}

// queryOrderForUpdate 在事务内锁订单行；待支付且已过期时落库 closed。
func (s *Store) queryOrderForUpdate(ctx context.Context, tx pgx.Tx, where string, args ...any) (*domain.Order, error) {
	o, err := scanOrder(tx.QueryRow(ctx, "SELECT "+orderSelectCols+" FROM payment_orders WHERE "+where+" FOR UPDATE", args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrOrderNotFound
	}
	if err != nil {
		return nil, err
	}
	if o.Status == domain.OrderPending && s.now().After(o.ExpiresAt) {
		now := s.now()
		if _, err := tx.Exec(ctx, `UPDATE payment_orders SET status=$2, closed_at=$3, updated_at=$3 WHERE id=$1`,
			o.ID, domain.OrderClosed, now); err != nil {
			return nil, err
		}
		o.Status = domain.OrderClosed
		o.ClosedAt = &now
		o.UpdatedAt = now
		if err := s.enqueueOrderEventTx(ctx, tx, domain.EventOrderClosed, o, now); err != nil {
			return nil, err
		}
	}
	return o, nil
}

// ReserveOrder 尝试插入一张 pending 订单；若 (app_id, out_trade_no) 已存在返回 created=false。
func (s *Store) ReserveOrder(ctx context.Context, o *domain.Order) (bool, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	meta := "{}"
	if len(o.Metadata) > 0 {
		meta = string(o.Metadata)
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO payment_orders
		(id, app_id, out_trade_no, account_ref, provider, amount_fen, currency, description, status,
		 expires_at, refunded_fen, metadata, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,0,$11::jsonb,$12,$13)
		ON CONFLICT (app_id, out_trade_no) DO NOTHING`,
		o.ID, o.AppID, o.OutTradeNo, o.AccountRef, o.Provider, o.AmountFen, o.Currency, o.Description, o.Status,
		o.ExpiresAt, meta, o.CreatedAt, o.UpdatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// MarkOrderFailed 把仍为 pending 的订单标记 failed（渠道下单失败时使用）。
func (s *Store) MarkOrderFailed(ctx context.Context, orderID string) error {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	_, err := s.pool.Exec(ctx, `UPDATE payment_orders SET status=$2, updated_at=$3 WHERE id=$1 AND status=$4`,
		orderID, domain.OrderFailed, s.now(), domain.OrderPending)
	return err
}

// SetOrderPayURL 写入渠道收银台地址（仅 pending 订单），返回更新后的订单。
func (s *Store) SetOrderPayURL(ctx context.Context, appID, orderID, payURL string) (*domain.Order, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	o, err := s.queryOrderForUpdate(ctx, tx, "app_id=$1 AND id=$2", appID, orderID)
	if err != nil {
		return nil, err
	}
	if o.Status != domain.OrderPending {
		return nil, domain.ErrOrderNotPending
	}
	now := s.now()
	if _, err := tx.Exec(ctx, `UPDATE payment_orders SET pay_url=$3, updated_at=$4 WHERE app_id=$1 AND id=$2`,
		appID, orderID, payURL, now); err != nil {
		return nil, err
	}
	o.PayURL = payURL
	o.UpdatedAt = now
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return o, nil
}

// GetOrderByID 取 app 内订单；待支付且过期时惰性关闭。
func (s *Store) GetOrderByID(ctx context.Context, appID, orderID string) (*domain.Order, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	o, err := s.queryOrderForUpdate(ctx, tx, "app_id=$1 AND id=$2", appID, orderID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return o, nil
}

// GetOrderByOutTradeNo 取 app 内指定业务单号的订单；待支付且过期时惰性关闭。
func (s *Store) GetOrderByOutTradeNo(ctx context.Context, appID, outTradeNo string) (*domain.Order, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	o, err := s.queryOrderForUpdate(ctx, tx, "app_id=$1 AND out_trade_no=$2", appID, outTradeNo)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return o, nil
}

// GetOrderAny 按订单号全局取订单（mock 确认端点用；ID 为高熵不可猜测标识）。
func (s *Store) GetOrderAny(ctx context.Context, orderID string) (*domain.Order, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	o, err := s.queryOrderForUpdate(ctx, tx, "id=$1", orderID)
	if err != nil {
		return nil, err
	}
	return o, nil
}

// CloseOrder 关闭 app 内待支付订单；已关闭幂等返回，已支付/失败订单返回 ErrOrderNotPending。
func (s *Store) CloseOrder(ctx context.Context, appID, orderID string) (*domain.Order, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	o, err := s.queryOrderForUpdate(ctx, tx, "app_id=$1 AND id=$2", appID, orderID)
	if err != nil {
		return nil, err
	}
	if o.Status == domain.OrderClosed {
		// queryOrderForUpdate 可能刚刚把过期 pending 置为 closed，需要提交该状态落库。
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return o, nil
	}
	if o.Status != domain.OrderPending {
		return nil, domain.ErrOrderNotPending
	}
	now := s.now()
	if _, err := tx.Exec(ctx, `UPDATE payment_orders SET status=$2, closed_at=$3, updated_at=$3 WHERE app_id=$1 AND id=$4`,
		appID, domain.OrderClosed, now, orderID); err != nil {
		return nil, err
	}
	o.Status = domain.OrderClosed
	o.ClosedAt = &now
	o.UpdatedAt = now
	if err := s.enqueueOrderEventTx(ctx, tx, domain.EventOrderClosed, o, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return o, nil
}

// MarkOrderPaid 由渠道成功结果确认支付：锁订单行；重复确认幂等（alreadyPaid=true），不改渠道流水号/支付时间。
// 已过期订单返回 ErrOrderExpired，非 pending/paid 返回 ErrOrderNotPending。
func (s *Store) MarkOrderPaid(ctx context.Context, orderID, providerTradeNo string) (*domain.Order, bool, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	o, err := s.queryOrderForUpdate(ctx, tx, "id=$1", orderID)
	if err != nil {
		return nil, false, err
	}
	if o.Status == domain.OrderPaid {
		return o, true, nil
	}
	if o.Status == domain.OrderClosed && o.ClosedAt != nil && o.ClosedAt.After(o.ExpiresAt) {
		// 过期关闭由 queryOrderForUpdate 在本事务内完成，返回错误前需提交 closed 状态。
		if err := tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		return nil, false, domain.ErrOrderExpired
	}
	if o.Status != domain.OrderPending {
		return nil, false, domain.ErrOrderNotPending
	}
	now := s.now()
	if _, err := tx.Exec(ctx, `UPDATE payment_orders SET status=$2, provider_trade_no=$3, paid_at=$4, updated_at=$4 WHERE id=$1`,
		orderID, domain.OrderPaid, providerTradeNo, now); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, false, fmt.Errorf("%w: provider trade number already used", domain.ErrProviderError)
		}
		return nil, false, err
	}
	o.Status = domain.OrderPaid
	o.ProviderTradeNo = providerTradeNo
	o.PaidAt = &now
	o.UpdatedAt = now
	if err := s.enqueueOrderEventTx(ctx, tx, domain.EventPaymentSucceeded, o, now); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return o, false, nil
}
