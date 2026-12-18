package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test postgres: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	schema := fmt.Sprintf("pc_store_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create test schema: %v", err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = admin.Exec(c, "DROP SCHEMA "+schema+" CASCADE")
	})
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	st, err := OpenConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("OpenConfig: %v", err)
	}
	// 本地经 SSH 隧道运行集成测试时 RTT 较慢；CI localhost 默认 5s 即可。
	st.SetQueryTimeout(90 * time.Second)
	t.Cleanup(st.Close)
	return st
}

func TestPostgresMarkPaidAndRefundConcurrency(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	app, err := st.CreateApp(ctx, "store_app", "Store Test App")
	if err != nil {
		t.Fatalf("CreateApp: %v", err)
	}
	now := time.Now()
	reserve := func(id, outTradeNo string, amountFen int64, expiresAt time.Time) {
		t.Helper()
		o := &domain.Order{
			ID: id, AppID: app.ID, OutTradeNo: outTradeNo, Provider: domain.ProviderMock,
			AmountFen: amountFen, Currency: domain.CurrencyCNY, Status: domain.OrderPending,
			ExpiresAt: expiresAt, Metadata: json.RawMessage(`{}`), CreatedAt: now, UpdatedAt: now,
		}
		created, err := st.ReserveOrder(ctx, o)
		if err != nil || !created {
			t.Fatalf("ReserveOrder(%s): created=%v err=%v", id, created, err)
		}
	}

	const n = 10
	// 并发支付确认：只有一次真正从 pending 迁移到 paid，其余 alreadyPaid=true。
	orderID := "pay_store_paid"
	reserve(orderID, "store-paid-1", 500, now.Add(time.Minute))
	var wg sync.WaitGroup
	var settledN, alreadyN, errorN int32
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, already, err := st.MarkOrderPaid(ctx, orderID, "MOCK-"+orderID)
			if err != nil {
				atomic.AddInt32(&errorN, 1)
				return
			}
			if already {
				atomic.AddInt32(&alreadyN, 1)
			} else {
				atomic.AddInt32(&settledN, 1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if errorN != 0 || settledN != 1 || alreadyN != n-1 {
		t.Fatalf("concurrent MarkOrderPaid want settled=1 already=%d errors=0; got settled=%d already=%d errors=%d", n-1, settledN, alreadyN, errorN)
	}
	got, err := st.GetOrderByID(ctx, app.ID, orderID)
	if err != nil || got.Status != domain.OrderPaid || got.PaidAt == nil || got.ProviderTradeNo != "MOCK-"+orderID {
		t.Fatalf("paid order state invalid: %+v err=%v", got, err)
	}
	if _, already, err := st.MarkOrderPaid(ctx, orderID, "MOCK-"+orderID); err != nil || !already {
		t.Errorf("repeat MarkOrderPaid should be idempotent: already=%v err=%v", already, err)
	}

	// 过期订单确认：返回 ErrOrderExpired 且 closed 状态落库。
	expiredID := "pay_store_expired"
	reserve(expiredID, "store-expired-1", 100, now.Add(-time.Second))
	if _, _, err := st.MarkOrderPaid(ctx, expiredID, "MOCK-"+expiredID); !errors.Is(err, domain.ErrOrderExpired) {
		t.Errorf("expired order MarkOrderPaid should return ErrOrderExpired: %v", err)
	}
	expired, err := st.GetOrderByID(ctx, app.ID, expiredID)
	if err != nil || expired.Status != domain.OrderClosed || expired.ClosedAt == nil {
		t.Errorf("expired order should be persisted closed: %+v err=%v", expired, err)
	}

	// 并发退款申请：不同 app_refund_no 也只有一笔能进入 processing。
	winnerCh := make(chan *domain.Refund, n)
	var createdN, inProgressN, refundErrN int32
	start2 := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start2
			r, _, created, err := st.CreateRefundIntent(ctx, CreateRefundParams{
				ID: fmt.Sprintf("rf_store_conc_%d", idx), AppID: app.ID, OrderID: orderID,
				AppRefundNo: fmt.Sprintf("store-rf-%d", idx), AmountFen: 300, Reason: "concurrent",
			})
			switch {
			case err == nil && created:
				atomic.AddInt32(&createdN, 1)
				winnerCh <- r
			case err == nil:
				atomic.AddInt32(&refundErrN, 1)
			case errors.Is(err, domain.ErrRefundInProgress):
				atomic.AddInt32(&inProgressN, 1)
			default:
				atomic.AddInt32(&refundErrN, 1)
			}
		}(i)
	}
	close(start2)
	wg.Wait()
	close(winnerCh)
	if createdN != 1 || inProgressN != n-1 || refundErrN != 0 {
		t.Fatalf("concurrent CreateRefundIntent want created=1 inProgress=%d errors=0; got created=%d inProgress=%d errors=%d", n-1, createdN, inProgressN, refundErrN)
	}
	winner := <-winnerCh
	if winner == nil || winner.Status != domain.RefundProcessing || winner.AmountFen != 300 {
		t.Fatalf("winner refund invalid: %+v", winner)
	}

	// 同一退款并发结算：只有一次真正结算，其余 alreadySettled=true。
	var refundSettledN, refundAlreadyN, refundCompleteErrN int32
	start3 := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start3
			_, already, err := st.CompleteRefund(ctx, app.ID, winner.ID, "MOCKR-"+winner.ID)
			if err != nil {
				atomic.AddInt32(&refundCompleteErrN, 1)
				return
			}
			if already {
				atomic.AddInt32(&refundAlreadyN, 1)
			} else {
				atomic.AddInt32(&refundSettledN, 1)
			}
		}()
	}
	close(start3)
	wg.Wait()
	if refundCompleteErrN != 0 || refundSettledN != 1 || refundAlreadyN != n-1 {
		t.Fatalf("concurrent CompleteRefund want settled=1 already=%d errors=0; got settled=%d already=%d errors=%d", n-1, refundSettledN, refundAlreadyN, refundCompleteErrN)
	}
	got, err = st.GetOrderByID(ctx, app.ID, orderID)
	if err != nil || got.RefundedFen != 300 {
		t.Fatalf("order refunded_fen after settlement should be 300: %+v err=%v", got, err)
	}

	// 同 app_refund_no 重放：返回原退款；参数不同返回幂等冲突。
	replay, _, created, err := st.CreateRefundIntent(ctx, CreateRefundParams{
		ID: "rf_store_should_not_insert", AppID: app.ID, OrderID: orderID,
		AppRefundNo: winner.AppRefundNo, AmountFen: winner.AmountFen, Reason: "replay",
	})
	if err != nil || created || replay.ID != winner.ID || replay.Status != domain.RefundSuccess {
		t.Fatalf("refund idempotent replay invalid: created=%v refund=%+v err=%v", created, replay, err)
	}
	if _, _, _, err := st.CreateRefundIntent(ctx, CreateRefundParams{
		ID: "rf_store_conflict", AppID: app.ID, OrderID: orderID,
		AppRefundNo: winner.AppRefundNo, AmountFen: winner.AmountFen + 1,
	}); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Errorf("same app_refund_no with different amount should conflict: %v", err)
	}

	// 剩余 200 可退；退完后超额退款被拒。
	r2, _, created, err := st.CreateRefundIntent(ctx, CreateRefundParams{
		ID: "rf_store_rest", AppID: app.ID, OrderID: orderID, AppRefundNo: "store-rf-rest", AmountFen: 200,
	})
	if err != nil || !created {
		t.Fatalf("create remaining refund: created=%v err=%v", created, err)
	}
	if _, already, err := st.CompleteRefund(ctx, app.ID, r2.ID, "MOCKR-"+r2.ID); err != nil || already {
		t.Fatalf("complete remaining refund: already=%v err=%v", already, err)
	}
	got, _ = st.GetOrderByID(ctx, app.ID, orderID)
	if got.RefundedFen != 500 {
		t.Errorf("order should be fully refunded (500), got %d", got.RefundedFen)
	}
	if _, _, _, err := st.CreateRefundIntent(ctx, CreateRefundParams{
		ID: "rf_store_excess", AppID: app.ID, OrderID: orderID, AppRefundNo: "store-rf-excess", AmountFen: 1,
	}); !errors.Is(err, domain.ErrRefundExceedsAmount) {
		t.Errorf("refund above remaining amount should return ErrRefundExceedsAmount: %v", err)
	}
}
