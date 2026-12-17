package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

const refundSelectCols = `id, app_id, order_id, app_refund_no, amount_fen, status,
	COALESCE(provider_refund_no, ''), COALESCE(reason, ''), COALESCE(failure_reason, ''),
	created_at, updated_at, finished_at`

func scanRefund(row pgx.Row) (*domain.Refund, error) {
	var r domain.Refund
	err := row.Scan(&r.ID, &r.AppID, &r.OrderID, &r.AppRefundNo, &r.AmountFen, &r.Status,
		&r.ProviderRefundNo, &r.Reason, &r.FailureReason, &r.CreatedAt, &r.UpdatedAt, &r.FinishedAt)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// CreateRefundParams 是创建 processing 退款的参数。
type CreateRefundParams struct {
	ID          string
	AppID       string
	OrderID     string
	AppRefundNo string
	AmountFen   int64
	Reason      string
}

// CreateRefundIntent 在事务内校验并落一笔 processing 退款。
// 同一 (app_id, app_refund_no) 且订单/金额一致返回 created=false 原退款；参数不同返回 ErrIdempotencyConflict。
// 订单必须已支付；同一订单有 processing 退款时返回 ErrRefundInProgress；金额超过剩余可退返回 ErrRefundExceedsAmount。
func (s *Store) CreateRefundIntent(ctx context.Context, p CreateRefundParams) (*domain.Refund, *domain.Order, bool, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer tx.Rollback(ctx)
	checkExisting := func() (*domain.Refund, error) {
		return scanRefund(tx.QueryRow(ctx, "SELECT "+refundSelectCols+" FROM refunds WHERE app_id=$1 AND app_refund_no=$2", p.AppID, p.AppRefundNo))
	}
	existing, err := checkExisting()
	if err == nil {
		if existing.OrderID != p.OrderID || existing.AmountFen != p.AmountFen {
			return nil, nil, false, domain.ErrIdempotencyConflict
		}
		return existing, nil, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, false, err
	}
	order, err := s.queryOrderForUpdate(ctx, tx, "app_id=$1 AND id=$2", p.AppID, p.OrderID)
	if err != nil {
		return nil, nil, false, err
	}
	// 拿到订单行锁后再查一次，覆盖同一订单上的并发同号请求。
	existing, err = checkExisting()
	if err == nil {
		if existing.OrderID != p.OrderID || existing.AmountFen != p.AmountFen {
			return nil, nil, false, domain.ErrIdempotencyConflict
		}
		return existing, order, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, false, err
	}
	if order.Status != domain.OrderPaid {
		return nil, nil, false, domain.ErrOrderNotPaid
	}
	var pending int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(amount_fen), 0)::bigint FROM refunds WHERE order_id=$1 AND status=$2`,
		p.OrderID, domain.RefundProcessing).Scan(&pending); err != nil {
		return nil, nil, false, err
	}
	if pending > 0 {
		return nil, nil, false, domain.ErrRefundInProgress
	}
	if p.AmountFen <= 0 {
		return nil, nil, false, domain.ErrInvalidAmount
	}
	if p.AmountFen > order.AmountFen-order.RefundedFen {
		return nil, nil, false, domain.ErrRefundExceedsAmount
	}
	now := s.now()
	r := &domain.Refund{
		ID: p.ID, AppID: p.AppID, OrderID: p.OrderID, AppRefundNo: p.AppRefundNo,
		AmountFen: p.AmountFen, Status: domain.RefundProcessing, Reason: p.Reason,
		CreatedAt: now, UpdatedAt: now,
	}
	if _, err := tx.Exec(ctx, `INSERT INTO refunds (id, app_id, order_id, app_refund_no, amount_fen, status, reason, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		r.ID, r.AppID, r.OrderID, r.AppRefundNo, r.AmountFen, r.Status, r.Reason, r.CreatedAt, r.UpdatedAt); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, nil, false, domain.ErrIdempotencyConflict
		}
		return nil, nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, false, err
	}
	return r, order, true, nil
}

// CompleteRefund 将 processing 退款置为 success，并累计订单 refunded_fen。
// 已 success 幂等返回 alreadySettled=true；非 processing 返回 ErrRefundNotProcessing。锁顺序固定为订单→退款。
func (s *Store) CompleteRefund(ctx context.Context, appID, refundID, providerRefundNo string) (*domain.Refund, bool, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	var orderID string
	err = tx.QueryRow(ctx, `SELECT order_id FROM refunds WHERE app_id=$1 AND id=$2`, appID, refundID).Scan(&orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, domain.ErrRefundNotFound
	}
	if err != nil {
		return nil, false, err
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM payment_orders WHERE app_id=$1 AND id=$2 FOR UPDATE`, appID, orderID).Scan(&orderID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, domain.ErrOrderNotFound
		}
		return nil, false, err
	}
	r, err := scanRefund(tx.QueryRow(ctx, "SELECT "+refundSelectCols+" FROM refunds WHERE app_id=$1 AND id=$2 FOR UPDATE", appID, refundID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, domain.ErrRefundNotFound
	}
	if err != nil {
		return nil, false, err
	}
	if r.Status == domain.RefundSuccess {
		return r, true, nil
	}
	if r.Status != domain.RefundProcessing {
		return r, false, domain.ErrRefundNotProcessing
	}
	now := s.now()
	if _, err := tx.Exec(ctx, `UPDATE refunds SET status=$3, provider_refund_no=$4, finished_at=$5, updated_at=$5 WHERE app_id=$1 AND id=$2`,
		appID, refundID, domain.RefundSuccess, providerRefundNo, now); err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE payment_orders SET refunded_fen=refunded_fen+$2, updated_at=$3 WHERE app_id=$1 AND id=$4`,
		appID, r.AmountFen, now, r.OrderID); err != nil {
		return nil, false, err
	}
	r.Status = domain.RefundSuccess
	r.ProviderRefundNo = providerRefundNo
	r.FinishedAt = &now
	r.UpdatedAt = now
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return r, false, nil
}

// FailRefund 将 processing 退款置为 failed（不扣订单 refunded_fen）；已 failed 幂等返回；success 返回 ErrRefundNotProcessing。
func (s *Store) FailRefund(ctx context.Context, appID, refundID, failureReason string) (*domain.Refund, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var orderID string
	err = tx.QueryRow(ctx, `SELECT order_id FROM refunds WHERE app_id=$1 AND id=$2`, appID, refundID).Scan(&orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrRefundNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM payment_orders WHERE app_id=$1 AND id=$2 FOR UPDATE`, appID, orderID).Scan(&orderID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrOrderNotFound
		}
		return nil, err
	}
	r, err := scanRefund(tx.QueryRow(ctx, "SELECT "+refundSelectCols+" FROM refunds WHERE app_id=$1 AND id=$2 FOR UPDATE", appID, refundID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrRefundNotFound
	}
	if err != nil {
		return nil, err
	}
	if r.Status == domain.RefundFailed {
		return r, nil
	}
	if r.Status != domain.RefundProcessing {
		return nil, domain.ErrRefundNotProcessing
	}
	now := s.now()
	if _, err := tx.Exec(ctx, `UPDATE refunds SET status=$3, failure_reason=$4, finished_at=$5, updated_at=$5 WHERE app_id=$1 AND id=$2`,
		appID, refundID, domain.RefundFailed, failureReason, now); err != nil {
		return nil, err
	}
	r.Status = domain.RefundFailed
	r.FailureReason = failureReason
	r.FinishedAt = &now
	r.UpdatedAt = now
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// GetRefundByID 取 app 内退款单。
func (s *Store) GetRefundByID(ctx context.Context, appID, refundID string) (*domain.Refund, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	r, err := scanRefund(s.pool.QueryRow(ctx, "SELECT "+refundSelectCols+" FROM refunds WHERE app_id=$1 AND id=$2", appID, refundID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrRefundNotFound
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}
