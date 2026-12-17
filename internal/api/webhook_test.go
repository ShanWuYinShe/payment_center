package api_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
	"github.com/ShanWuYinShe/payment_center/internal/store"
)

type issuedWebhookResp struct {
	AppID     string    `json:"app_id"`
	URL       string    `json:"url"`
	Secret    string    `json:"secret"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type capturedWebhook struct {
	EventID     string
	Timestamp   string
	Signature   string
	ContentType string
	Body        []byte
}

type webhookReceiver struct {
	mu         sync.Mutex
	got        []capturedWebhook
	calls      int
	failFirst  int
	alwaysFail bool
}

func newWebhookReceiver(failFirst int, alwaysFail bool) *webhookReceiver {
	return &webhookReceiver{failFirst: failFirst, alwaysFail: alwaysFail}
}

func (rec *webhookReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	rec.mu.Lock()
	rec.calls++
	call := rec.calls
	rec.got = append(rec.got, capturedWebhook{
		EventID: r.Header.Get("X-Pay-Event-Id"), Timestamp: r.Header.Get("X-Pay-Timestamp"),
		Signature: r.Header.Get("X-Pay-Signature"), ContentType: r.Header.Get("Content-Type"), Body: body,
	})
	fail := rec.alwaysFail || call <= rec.failFirst
	rec.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if fail {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"simulated receiver failure"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (rec *webhookReceiver) snapshot() []capturedWebhook {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := make([]capturedWebhook, len(rec.got))
	copy(out, rec.got)
	return out
}

func (rec *webhookReceiver) callCount() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.calls
}

func verifyWebhookSignature(t *testing.T, secret string, c capturedWebhook) {
	t.Helper()
	if !strings.HasPrefix(c.EventID, "evt_") {
		t.Fatalf("missing/invalid X-Pay-Event-Id %q", c.EventID)
	}
	if c.ContentType != "application/json" {
		t.Fatalf("content-type = %q, want application/json", c.ContentType)
	}
	ts, err := strconv.ParseInt(c.Timestamp, 10, 64)
	if err != nil {
		t.Fatalf("X-Pay-Timestamp %q invalid: %v", c.Timestamp, err)
	}
	if delta := time.Since(time.Unix(ts, 0)); delta < -60*time.Second || delta > 60*time.Second {
		t.Fatalf("X-Pay-Timestamp outside acceptable clock skew: %v", delta)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(c.Timestamp))
	mac.Write([]byte("."))
	mac.Write(c.Body)
	want := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(c.Signature), []byte(want)) {
		t.Fatalf("signature mismatch: got %q want %q body=%s", c.Signature, want, c.Body)
	}
}

func decodeWebhookEvent(t *testing.T, c capturedWebhook) domain.OutboxEventEnvelope {
	t.Helper()
	var ev domain.OutboxEventEnvelope
	if err := json.Unmarshal(c.Body, &ev); err != nil {
		t.Fatalf("decode webhook body: %v body=%s", err, c.Body)
	}
	if ev.EventID != c.EventID || ev.EventID == "" || ev.AppID != "wh_app" || ev.OccurredAt.IsZero() || ev.Type == "" || ev.Data == nil {
		t.Fatalf("unexpected event envelope: %+v (header event id %q)", ev, c.EventID)
	}
	return ev
}

func dataString(t *testing.T, data map[string]any, key, want string) {
	t.Helper()
	got, ok := data[key].(string)
	if !ok || got != want {
		t.Fatalf("event data[%q] = %#v, want %q", key, data[key], want)
	}
}

func dataInt(t *testing.T, data map[string]any, key string, want int64) {
	t.Helper()
	got, ok := data[key].(float64)
	if !ok || int64(got) != want {
		t.Fatalf("event data[%q] = %#v, want %d", key, data[key], want)
	}
}

func TestWebhookDeliveryFlow(t *testing.T) {
	env := newAPIEnv(t)

	// 租户与 API Key
	status, body := env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": "wh_app", "name": "Webhook App"})
	if status != http.StatusCreated {
		t.Fatalf("create app status=%d body=%s", status, body)
	}
	status, body = env.do(t, "POST", "/v1/admin/apps/wh_app/keys", adminHeaders(), nil)
	if status != http.StatusCreated {
		t.Fatalf("issue key status=%d body=%s", status, body)
	}
	key := decode[keyResp](t, body)
	auth := bearer(key.APIKey)

	createOrder := func(outTradeNo string, amountFen int64) orderResp {
		t.Helper()
		status, body := env.do(t, "POST", "/v1/payment-orders", auth, map[string]any{
			"out_trade_no": outTradeNo, "account_ref": "acct_wh", "provider": "mock",
			"amount_fen": amountFen, "currency": "CNY", "description": "webhook test",
			"metadata": map[string]any{"plan": "vip"},
		})
		if status != http.StatusCreated {
			t.Fatalf("create order %s status=%d body=%s", outTradeNo, status, body)
		}
		return decode[orderResp](t, body)
	}
	pay := func(orderID string) {
		t.Helper()
		status, body := env.do(t, "POST", "/v1/mock/pay/"+orderID, nil, nil)
		if status != http.StatusOK {
			t.Fatalf("mock pay %s status=%d body=%s", orderID, status, body)
		}
	}
	process := func() int {
		t.Helper()
		n, err := env.svc.ProcessDueWebhooks(dbCtx(t))
		if err != nil {
			t.Fatalf("ProcessDueWebhooks: %v", err)
		}
		return n
	}
	countEvents := func(aggregateID string) int {
		t.Helper()
		var n int
		if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT COUNT(*) FROM outbox_events WHERE app_id='wh_app' AND aggregate_id=$1`, aggregateID).Scan(&n); err != nil {
			t.Fatalf("count outbox events: %v", err)
		}
		return n
	}

	recvA := newWebhookReceiver(0, false)
	srvA := httptest.NewServer(recvA)
	defer srvA.Close()

	// 管理鉴权、URL 白名单与未知 app
	status, body = env.do(t, "PUT", "/v1/admin/apps/wh_app/webhook", auth, map[string]any{"url": srvA.URL})
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "PUT", "/v1/admin/apps/wh_app/webhook", adminHeaders(), map[string]any{"url": "http://example.com/hook"})
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	status, body = env.do(t, "PUT", "/v1/admin/apps/wh_app/webhook", adminHeaders(), map[string]any{"url": srvA.URL + "#frag"})
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	status, body = env.do(t, "PUT", "/v1/admin/apps/missing_app/webhook", adminHeaders(), map[string]any{"url": srvA.URL})
	expectError(t, status, body, http.StatusNotFound, "app_not_found")

	status, body = env.do(t, "PUT", "/v1/admin/apps/wh_app/webhook", adminHeaders(), map[string]any{"url": srvA.URL})
	if status != http.StatusOK {
		t.Fatalf("configure webhook status=%d body=%s", status, body)
	}
	hook := decode[issuedWebhookResp](t, body)
	if hook.AppID != "wh_app" || hook.URL != srvA.URL || !strings.HasPrefix(hook.Secret, "whsec_") || len(hook.Secret) != 6+64 || hook.CreatedAt.IsZero() || hook.UpdatedAt.IsZero() {
		t.Fatalf("unexpected issued webhook: %+v", hook)
	}
	var storedCiphertext string
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT secret_ciphertext FROM app_webhooks WHERE app_id='wh_app'`).Scan(&storedCiphertext); err != nil {
		t.Fatalf("read stored webhook ciphertext: %v", err)
	}
	if storedCiphertext == "" || strings.Contains(storedCiphertext, hook.Secret) || strings.Contains(storedCiphertext, strings.TrimPrefix(hook.Secret, "whsec_")) {
		t.Fatalf("webhook secret must be stored encrypted, got ciphertext=%q", storedCiphertext)
	}

	// 1) payment.succeeded：仅 worker 投递、签名正确、投递后不再重发
	o1 := createOrder("wh-order-1", 500)
	pay(o1.ID)
	if got := recvA.snapshot(); len(got) != 0 {
		t.Fatalf("event delivered before worker is invoked: %d", len(got))
	}
	if n := process(); n != 1 {
		t.Fatalf("process payment.succeeded: processed=%d want 1", n)
	}
	got := recvA.snapshot()
	if len(got) != 1 {
		t.Fatalf("receiver A got %d webhooks, want 1", len(got))
	}
	c := got[0]
	verifyWebhookSignature(t, hook.Secret, c)
	ev := decodeWebhookEvent(t, c)
	if ev.Type != "payment.succeeded" {
		t.Fatalf("event type = %q, want payment.succeeded", ev.Type)
	}
	dataString(t, ev.Data, "order_id", o1.ID)
	dataString(t, ev.Data, "out_trade_no", "wh-order-1")
	dataString(t, ev.Data, "account_ref", "acct_wh")
	dataString(t, ev.Data, "provider", "mock")
	dataString(t, ev.Data, "currency", "CNY")
	dataString(t, ev.Data, "description", "webhook test")
	dataString(t, ev.Data, "status", "paid")
	dataString(t, ev.Data, "provider_trade_no", "MOCK-"+o1.ID)
	dataInt(t, ev.Data, "amount_fen", 500)
	if ev.Data["paid_at"] == nil || ev.Data["closed_at"] != nil {
		t.Fatalf("unexpected paid/closed timestamps in payment.succeeded: %+v", ev.Data)
	}
	meta, ok := ev.Data["metadata"].(map[string]any)
	if !ok || meta["plan"] != "vip" {
		t.Fatalf("event metadata = %#v, want plan=vip", ev.Data["metadata"])
	}
	var evStatus, lastErr string
	var attempts int
	var deliveredAt *time.Time
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT status, attempts, last_error, delivered_at FROM outbox_events WHERE event_id=$1`, c.EventID).Scan(&evStatus, &attempts, &lastErr, &deliveredAt); err != nil {
		t.Fatalf("query delivered outbox event: %v", err)
	}
	if evStatus != "delivered" || attempts != 1 || lastErr != "" || deliveredAt == nil {
		t.Fatalf("outbox after delivery = status %q attempts %d last_error %q delivered_at %v", evStatus, attempts, lastErr, deliveredAt)
	}
	if n := process(); n != 0 {
		t.Fatalf("delivered event should not be redelivered: processed=%d", n)
	}
	// 已支付重放不产生新事件。
	pay(o1.ID)
	if n := process(); n != 0 {
		t.Fatalf("idempotent mock pay emitted event: processed=%d", n)
	}
	if n := countEvents(o1.ID); n != 1 {
		t.Fatalf("order events count after replay = %d, want 1", n)
	}

	// 2) 手动关闭订单 → order.closed
	o2 := createOrder("wh-order-2", 300)
	status, body = env.do(t, "POST", "/v1/payment-orders/"+o2.ID+"/close", auth, nil)
	if status != http.StatusOK {
		t.Fatalf("close order status=%d body=%s", status, body)
	}
	if n := process(); n != 1 {
		t.Fatalf("process order.closed: processed=%d want 1", n)
	}
	got = recvA.snapshot()
	if len(got) != 2 {
		t.Fatalf("receiver A got %d webhooks, want 2", len(got))
	}
	c = got[1]
	verifyWebhookSignature(t, hook.Secret, c)
	ev = decodeWebhookEvent(t, c)
	if ev.Type != "order.closed" {
		t.Fatalf("event type = %q, want order.closed", ev.Type)
	}
	dataString(t, ev.Data, "order_id", o2.ID)
	dataString(t, ev.Data, "status", "closed")
	dataInt(t, ev.Data, "amount_fen", 300)
	if ev.Data["closed_at"] == nil || ev.Data["paid_at"] != nil {
		t.Fatalf("unexpected timestamps in order.closed: %+v", ev.Data)
	}

	// 3) 过期惰性关闭 → order.closed
	o3 := createOrder("wh-order-3", 250)
	if _, err := env.st.Pool().Exec(dbCtx(t), `UPDATE payment_orders SET expires_at = now() - interval '1 second' WHERE id=$1`, o3.ID); err != nil {
		t.Fatalf("force expire order: %v", err)
	}
	if n := process(); n != 0 {
		t.Fatalf("expired order should not emit before lazy close: processed=%d", n)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o3.ID, auth, nil)
	if status != http.StatusOK || decode[orderResp](t, body).Status != "closed" {
		t.Fatalf("lazy close GET order status=%d body=%s", status, body)
	}
	if n := process(); n != 1 {
		t.Fatalf("process lazy order.closed: processed=%d want 1", n)
	}
	got = recvA.snapshot()
	if len(got) != 3 {
		t.Fatalf("receiver A got %d webhooks, want 3", len(got))
	}
	c = got[2]
	verifyWebhookSignature(t, hook.Secret, c)
	ev = decodeWebhookEvent(t, c)
	if ev.Type != "order.closed" {
		t.Fatalf("expired event type = %q, want order.closed", ev.Type)
	}
	dataString(t, ev.Data, "order_id", o3.ID)
	dataString(t, ev.Data, "status", "closed")
	if ev.Data["closed_at"] == nil {
		t.Fatalf("expired order.closed missing closed_at")
	}

	// 4) 退款成功 → refund.succeeded
	status, body = env.do(t, "POST", "/v1/refunds", auth, map[string]any{
		"order_id": o1.ID, "app_refund_no": "wh-rf-1", "amount_fen": 200, "reason": "partial",
	})
	if status != http.StatusCreated {
		t.Fatalf("create refund status=%d body=%s", status, body)
	}
	rf := decode[refundResp](t, body)
	if rf.Status != "success" {
		t.Fatalf("mock refund should settle synchronously: %+v", rf)
	}
	if n := process(); n != 1 {
		t.Fatalf("process refund.succeeded: processed=%d want 1", n)
	}
	got = recvA.snapshot()
	if len(got) != 4 {
		t.Fatalf("receiver A got %d webhooks, want 4", len(got))
	}
	c = got[3]
	verifyWebhookSignature(t, hook.Secret, c)
	ev = decodeWebhookEvent(t, c)
	if ev.Type != "refund.succeeded" {
		t.Fatalf("event type = %q, want refund.succeeded", ev.Type)
	}
	dataString(t, ev.Data, "refund_id", rf.ID)
	dataString(t, ev.Data, "order_id", o1.ID)
	dataString(t, ev.Data, "out_trade_no", "wh-order-1")
	dataString(t, ev.Data, "account_ref", "acct_wh")
	dataString(t, ev.Data, "provider", "mock")
	dataString(t, ev.Data, "app_refund_no", "wh-rf-1")
	dataString(t, ev.Data, "status", "success")
	dataString(t, ev.Data, "provider_refund_no", "MOCKR-"+rf.ID)
	dataString(t, ev.Data, "reason", "partial")
	dataString(t, ev.Data, "failure_reason", "")
	dataInt(t, ev.Data, "amount_fen", 200)
	if ev.Data["finished_at"] == nil {
		t.Fatalf("refund.succeeded missing finished_at")
	}

	// 5) 退款失败 → refund.failed（直接驱动 store 构造渠道失败后的状态）
	o4 := createOrder("wh-order-4", 400)
	pay(o4.ID)
	if n := process(); n != 1 {
		t.Fatalf("process o4 payment.succeeded: processed=%d want 1", n)
	}
	if got = recvA.snapshot(); len(got) != 5 {
		t.Fatalf("receiver A got %d webhooks after o4 paid, want 5", len(got))
	}
	_, _, created, err := env.st.CreateRefundIntent(dbCtx(t), store.CreateRefundParams{
		ID: "rf_wh_fail", AppID: "wh_app", OrderID: o4.ID, AppRefundNo: "wh-rf-fail", AmountFen: 100, Reason: "will fail",
	})
	if err != nil || !created {
		t.Fatalf("create processing refund intent: created=%v err=%v", created, err)
	}
	if n := process(); n != 0 {
		t.Fatalf("processing refund should not emit event yet: processed=%d", n)
	}
	failed, err := env.st.FailRefund(dbCtx(t), "wh_app", "rf_wh_fail", "simulated provider failure")
	if err != nil || failed.Status != "failed" {
		t.Fatalf("FailRefund: refund=%+v err=%v", failed, err)
	}
	if n := process(); n != 1 {
		t.Fatalf("process refund.failed: processed=%d want 1", n)
	}
	got = recvA.snapshot()
	if len(got) != 6 {
		t.Fatalf("receiver A got %d webhooks, want 6", len(got))
	}
	c = got[5]
	verifyWebhookSignature(t, hook.Secret, c)
	ev = decodeWebhookEvent(t, c)
	if ev.Type != "refund.failed" {
		t.Fatalf("event type = %q, want refund.failed", ev.Type)
	}
	dataString(t, ev.Data, "refund_id", "rf_wh_fail")
	dataString(t, ev.Data, "order_id", o4.ID)
	dataString(t, ev.Data, "out_trade_no", "wh-order-4")
	dataString(t, ev.Data, "status", "failed")
	dataString(t, ev.Data, "failure_reason", "simulated provider failure")
	dataString(t, ev.Data, "provider_refund_no", "")
	dataInt(t, ev.Data, "amount_fen", 100)
	if ev.Data["finished_at"] == nil {
		t.Fatalf("refund.failed missing finished_at")
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o4.ID, auth, nil)
	if status != http.StatusOK || decode[orderResp](t, body).RefundedFen != 0 {
		t.Fatalf("failed refund must not change refunded_fen: status=%d body=%s", status, body)
	}

	// 6) 首次 500 后重试成功：同 event_id/同 payload，attempts=2
	recvB := newWebhookReceiver(1, false)
	srvB := httptest.NewServer(recvB)
	defer srvB.Close()
	status, body = env.do(t, "PUT", "/v1/admin/apps/wh_app/webhook", adminHeaders(), map[string]any{"url": srvB.URL})
	if status != http.StatusOK {
		t.Fatalf("reconfigure webhook B status=%d body=%s", status, body)
	}
	hookB := decode[issuedWebhookResp](t, body)
	if hookB.URL != srvB.URL || hookB.Secret == hook.Secret || !strings.HasPrefix(hookB.Secret, "whsec_") {
		t.Fatalf("webhook rotation did not issue new secret/url: %+v (old %q)", hookB, hook.Secret)
	}
	o5 := createOrder("wh-order-5", 600)
	pay(o5.ID)
	if n := process(); n != 1 {
		t.Fatalf("first retry attempt processed=%d want 1", n)
	}
	gotB := recvB.snapshot()
	if len(gotB) != 1 {
		t.Fatalf("receiver B got %d calls, want 1", len(gotB))
	}
	verifyWebhookSignature(t, hookB.Secret, gotB[0])
	evB := decodeWebhookEvent(t, gotB[0])
	if evB.Type != "payment.succeeded" {
		t.Fatalf("event type = %q, want payment.succeeded", evB.Type)
	}
	dataString(t, evB.Data, "order_id", o5.ID)
	var stB, errB string
	var attB int
	var delB *time.Time
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT status, attempts, last_error, delivered_at FROM outbox_events WHERE event_id=$1`, evB.EventID).Scan(&stB, &attB, &errB, &delB); err != nil {
		t.Fatalf("query failed-attempt outbox event: %v", err)
	}
	if stB != "pending" || attB != 1 || !strings.Contains(errB, "HTTP 500") || delB != nil {
		t.Fatalf("outbox after first failure = status %q attempts %d last_error %q delivered_at %v", stB, attB, errB, delB)
	}
	time.Sleep(40 * time.Millisecond)
	if n := process(); n != 1 {
		t.Fatalf("second retry attempt processed=%d want 1", n)
	}
	gotB = recvB.snapshot()
	if len(gotB) != 2 {
		t.Fatalf("receiver B got %d calls after retry, want 2", len(gotB))
	}
	verifyWebhookSignature(t, hookB.Secret, gotB[1])
	if gotB[1].EventID != gotB[0].EventID || !bytes.Equal(gotB[1].Body, gotB[0].Body) {
		t.Fatalf("retry changed event id or payload: %q/%q", gotB[0].EventID, gotB[1].EventID)
	}
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT status, attempts, last_error, delivered_at FROM outbox_events WHERE event_id=$1`, gotB[1].EventID).Scan(&stB, &attB, &errB, &delB); err != nil {
		t.Fatalf("query delivered retry outbox event: %v", err)
	}
	if stB != "delivered" || attB != 2 || errB != "" || delB == nil {
		t.Fatalf("outbox after retry success = status %q attempts %d last_error %q delivered_at %v", stB, attB, errB, delB)
	}
	time.Sleep(30 * time.Millisecond)
	if n := process(); n != 0 || recvB.callCount() != 2 {
		t.Fatalf("delivered event redelivered: processed=%d calls=%d", n, recvB.callCount())
	}

	// 7) 持续 500：达到 maxAttempts=3 后事件 dead，不再重试
	recvC := newWebhookReceiver(0, true)
	srvC := httptest.NewServer(recvC)
	defer srvC.Close()
	status, body = env.do(t, "PUT", "/v1/admin/apps/wh_app/webhook", adminHeaders(), map[string]any{"url": srvC.URL})
	if status != http.StatusOK {
		t.Fatalf("reconfigure webhook C status=%d body=%s", status, body)
	}
	hookC := decode[issuedWebhookResp](t, body)
	o6 := createOrder("wh-order-6", 700)
	pay(o6.ID)
	for i := 1; i <= 3; i++ {
		if n := process(); n != 1 {
			t.Fatalf("dead-letter attempt %d processed=%d want 1", i, n)
		}
		if i < 3 {
			time.Sleep(40 * time.Millisecond)
		}
	}
	gotC := recvC.snapshot()
	if len(gotC) != 3 || recvC.callCount() != 3 {
		t.Fatalf("receiver C got %d calls, want exactly 3", len(gotC))
	}
	for _, captured := range gotC {
		verifyWebhookSignature(t, hookC.Secret, captured)
	}
	evC := decodeWebhookEvent(t, gotC[0])
	dataString(t, evC.Data, "order_id", o6.ID)
	var stC, errC string
	var attC int
	var delC *time.Time
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT status, attempts, last_error, delivered_at FROM outbox_events WHERE event_id=$1`, evC.EventID).Scan(&stC, &attC, &errC, &delC); err != nil {
		t.Fatalf("query dead outbox event: %v", err)
	}
	if stC != "dead" || attC != 3 || !strings.Contains(errC, "HTTP 500") || delC != nil {
		t.Fatalf("outbox after dead-letter = status %q attempts %d last_error %q delivered_at %v", stC, attC, errC, delC)
	}
	time.Sleep(45 * time.Millisecond)
	if n := process(); n != 0 || recvC.callCount() != 3 {
		t.Fatalf("dead event redelivered: processed=%d calls=%d", n, recvC.callCount())
	}

	// 8) 轮换/删除 Webhook；删除后不再入队事件
	status, body = env.do(t, "PUT", "/v1/admin/apps/wh_app/webhook", adminHeaders(), map[string]any{"url": srvC.URL})
	if status != http.StatusOK {
		t.Fatalf("rotate webhook C status=%d body=%s", status, body)
	}
	hookC2 := decode[issuedWebhookResp](t, body)
	if hookC2.Secret == hookC.Secret || !strings.HasPrefix(hookC2.Secret, "whsec_") {
		t.Fatalf("rotate did not change secret")
	}
	var ciphertext2 string
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT secret_ciphertext FROM app_webhooks WHERE app_id='wh_app'`).Scan(&ciphertext2); err != nil {
		t.Fatalf("read rotated webhook ciphertext: %v", err)
	}
	if ciphertext2 == "" || ciphertext2 == storedCiphertext || strings.Contains(ciphertext2, hookC2.Secret) {
		t.Fatalf("rotated webhook ciphertext invalid")
	}
	status, body = env.do(t, "DELETE", "/v1/admin/apps/wh_app/webhook", nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "DELETE", "/v1/admin/apps/wh_app/webhook", adminHeaders(), nil)
	if status != http.StatusNoContent || len(body) != 0 {
		t.Fatalf("delete webhook status=%d body=%q", status, body)
	}
	status, body = env.do(t, "DELETE", "/v1/admin/apps/wh_app/webhook", adminHeaders(), nil)
	if status != http.StatusNoContent {
		t.Fatalf("idempotent delete webhook status=%d body=%s", status, body)
	}
	status, body = env.do(t, "DELETE", "/v1/admin/apps/missing_app/webhook", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	o7 := createOrder("wh-order-7", 800)
	pay(o7.ID)
	if n := process(); n != 0 {
		t.Fatalf("without webhook endpoint expected no events: processed=%d", n)
	}
	// 没有 Webhook 配置时不该创建任何 outbox 事件。
	var totalForO7 int
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT COUNT(*) FROM outbox_events WHERE aggregate_id=$1`, o7.ID).Scan(&totalForO7); err != nil {
		t.Fatalf("count o7 events: %v", err)
	}
	if totalForO7 != 0 {
		t.Fatalf("o7 events after endpoint deletion = %d, want 0", totalForO7)
	}
	status, body = env.do(t, "PUT", "/v1/admin/apps/wh_app/webhook", adminHeaders(), map[string]any{"url": "https://example.com/hook"})
	if status != http.StatusOK {
		t.Fatalf("https webhook URL should be accepted: status=%d body=%s", status, body)
	}
	hookD := decode[issuedWebhookResp](t, body)
	if hookD.URL != "https://example.com/hook" || !strings.HasPrefix(hookD.Secret, "whsec_") {
		t.Fatalf("unexpected https webhook config: %+v", hookD)
	}
	status, body = env.do(t, "DELETE", "/v1/admin/apps/wh_app/webhook", adminHeaders(), nil)
	if status != http.StatusNoContent {
		t.Fatalf("cleanup delete webhook status=%d body=%s", status, body)
	}
}
