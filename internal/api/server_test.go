package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ShanWuYinShe/payment_center/internal/api"
	"github.com/ShanWuYinShe/payment_center/internal/config"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
	"github.com/ShanWuYinShe/payment_center/internal/service"
	"github.com/ShanWuYinShe/payment_center/internal/store"
)

type apiEnv struct {
	base   string
	st     *store.Store
	cfg    *config.Config
	client *http.Client
	svc    *service.Service
}

func newAPIEnv(t *testing.T) *apiEnv {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping PostgreSQL API integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test postgres: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	schema := fmt.Sprintf("pc_api_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create test schema: %v", err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = admin.Exec(c, "DROP SCHEMA "+schema+" CASCADE")
	})
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schema
	st, err := store.OpenConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("OpenConfig: %v", err)
	}
	st.SetQueryTimeout(90 * time.Second)
	t.Cleanup(st.Close)
	cfg := &config.Config{
		AdminToken: "test-admin-token", MockPayEnabled: true, PublicBaseURL: "http://example.test",
		OrderMinAmountFen: 1, OrderMaxAmountFen: 100000000, OrderTTL: 15 * time.Minute,
	}
	cipher, err := service.NewWebhookCipher(strings.Repeat("0123456789abcdef", 4))
	if err != nil {
		t.Fatalf("NewWebhookCipher: %v", err)
	}
	svc := service.New(st, []provider.Provider{&provider.Mock{Enabled: true, PublicBaseURL: cfg.PublicBaseURL}}, service.Options{
		MinAmountFen: cfg.OrderMinAmountFen, MaxAmountFen: cfg.OrderMaxAmountFen,
		DefaultTTL: cfg.OrderTTL, MockPayEnabled: cfg.MockPayEnabled,
		WebhookCipher: cipher, WebhookMaxAttempts: 3, WebhookLease: 20 * time.Millisecond,
		WebhookDeliveryTimeout: 2 * time.Second,
		WebhookBackoff:         func(int) time.Duration { return 5 * time.Millisecond },
	})
	ts := httptest.NewServer(api.New(cfg, svc))
	t.Cleanup(ts.Close)
	return &apiEnv{base: ts.URL, st: st, cfg: cfg, client: &http.Client{Timeout: 60 * time.Second}, svc: svc}
}

func (e *apiEnv) do(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.base+path, r)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, data
}

func adminHeaders() map[string]string { return map[string]string{"X-Admin-Token": "test-admin-token"} }
func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("decode JSON: %v; body=%s", err, data)
	}
	return v
}

type errorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func expectError(t *testing.T, status int, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("HTTP status = %d, want %d; body=%s", status, wantStatus, body)
	}
	env := decode[errorEnvelope](t, body)
	if env.Error.Code != wantCode || env.Error.Message == "" {
		t.Fatalf("error = %+v, want code %q with message; body=%s", env.Error, wantCode, body)
	}
}

type appResp struct {
	AppID     string    `json:"app_id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

type keyResp struct {
	KeyID     string    `json:"key_id"`
	AppID     string    `json:"app_id"`
	APIKey    string    `json:"api_key"`
	CreatedAt time.Time `json:"created_at"`
}

type orderResp struct {
	ID              string         `json:"id"`
	AppID           string         `json:"app_id"`
	OutTradeNo      string         `json:"out_trade_no"`
	AccountRef      string         `json:"account_ref"`
	Provider        string         `json:"provider"`
	AmountFen       int64          `json:"amount_fen"`
	Currency        string         `json:"currency"`
	Description     string         `json:"description"`
	Status          string         `json:"status"`
	ProviderTradeNo string         `json:"provider_trade_no"`
	PayURL          string         `json:"pay_url"`
	ExpiresAt       time.Time      `json:"expires_at"`
	PaidAt          *time.Time     `json:"paid_at"`
	ClosedAt        *time.Time     `json:"closed_at"`
	RefundedFen     int64          `json:"refunded_fen"`
	Metadata        map[string]any `json:"metadata"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

type refundResp struct {
	ID               string     `json:"id"`
	AppID            string     `json:"app_id"`
	OrderID          string     `json:"order_id"`
	AppRefundNo      string     `json:"app_refund_no"`
	AmountFen        int64      `json:"amount_fen"`
	Status           string     `json:"status"`
	ProviderRefundNo string     `json:"provider_refund_no"`
	Reason           string     `json:"reason"`
	FailureReason    string     `json:"failure_reason"`
	CreatedAt        time.Time  `json:"created_at"`
	FinishedAt       *time.Time `json:"finished_at"`
}

func dbCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestAPIEndToEnd(t *testing.T) {
	env := newAPIEnv(t)

	// healthz
	status, body := env.do(t, "GET", "/healthz", nil, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "\"status\":\"ok\"") {
		t.Fatalf("healthz: status=%d body=%s", status, body)
	}

	// admin auth + app/key provisioning
	status, body = env.do(t, "POST", "/v1/admin/apps", nil, map[string]any{"app_id": "persona_ar", "name": "Persona AR"})
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "POST", "/v1/admin/apps", map[string]string{"X-Admin-Token": "wrong"}, map[string]any{"app_id": "persona_ar", "name": "Persona AR"})
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": "Bad-ID", "name": "Bad"})
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	status, body = env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": "persona_ar", "name": "Persona AR"})
	if status != http.StatusCreated {
		t.Fatalf("create app status=%d body=%s", status, body)
	}
	app := decode[appResp](t, body)
	if app.AppID != "persona_ar" || app.Name != "Persona AR" || app.Status != "active" || app.CreatedAt.IsZero() {
		t.Fatalf("unexpected app response: %+v", app)
	}
	status, body = env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": "persona_ar", "name": "dup"})
	expectError(t, status, body, http.StatusConflict, "app_exists")
	status, body = env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": "other_app", "name": "Other App"})
	if status != http.StatusCreated {
		t.Fatalf("create other app status=%d body=%s", status, body)
	}
	status, body = env.do(t, "POST", "/v1/admin/apps/missing_app/keys", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	status, body = env.do(t, "POST", "/v1/admin/apps/persona_ar/keys", adminHeaders(), nil)
	if status != http.StatusCreated {
		t.Fatalf("issue key status=%d body=%s", status, body)
	}
	personaKey := decode[keyResp](t, body)
	if !strings.HasPrefix(personaKey.KeyID, "key_") || personaKey.AppID != "persona_ar" || !strings.HasPrefix(personaKey.APIKey, "pc_"+personaKey.KeyID+".") {
		t.Fatalf("unexpected issued key: %+v", personaKey)
	}
	// 数据库只存 secret 哈希，不存明文 api_key。
	rest := strings.TrimPrefix(personaKey.APIKey, "pc_")
	parts := strings.SplitN(rest, ".", 2)
	if len(parts) != 2 || parts[0] != personaKey.KeyID || parts[1] == "" {
		t.Fatalf("unexpected api_key format")
	}
	sum := sha256.Sum256([]byte(parts[1]))
	var storedHash string
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT secret_hash FROM app_api_keys WHERE key_id=$1`, personaKey.KeyID).Scan(&storedHash); err != nil {
		t.Fatalf("query stored key hash: %v", err)
	}
	if storedHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("stored secret hash mismatch")
	}
	status, body = env.do(t, "POST", "/v1/admin/apps/other_app/keys", adminHeaders(), nil)
	if status != http.StatusCreated {
		t.Fatalf("issue other key status=%d body=%s", status, body)
	}
	otherKey := decode[keyResp](t, body)

	// auth failures
	orderReq := map[string]any{
		"out_trade_no": "order-1001", "account_ref": "acct_1", "provider": "mock",
		"amount_fen": 500, "currency": "CNY", "description": "充值", "expires_in_seconds": 900,
		"metadata": map[string]any{"plan": "vip"},
	}
	status, body = env.do(t, "POST", "/v1/payment-orders", nil, orderReq)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "POST", "/v1/payment-orders", bearer("pc_key_missing.secret"), orderReq)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "POST", "/v1/payment-orders", bearer(personaKey.APIKey+"x"), orderReq)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")

	// create order + idempotent replay + conflict
	status, body = env.do(t, "POST", "/v1/payment-orders", bearer(personaKey.APIKey), orderReq)
	if status != http.StatusCreated {
		t.Fatalf("create order status=%d body=%s", status, body)
	}
	o1 := decode[orderResp](t, body)
	if !strings.HasPrefix(o1.ID, "pay_") || o1.AppID != "persona_ar" || o1.OutTradeNo != "order-1001" || o1.AccountRef != "acct_1" ||
		o1.Provider != "mock" || o1.AmountFen != 500 || o1.Currency != "CNY" || o1.Status != "pending" || o1.RefundedFen != 0 ||
		o1.PayURL != "http://example.test/v1/mock/pay/"+o1.ID || o1.PaidAt != nil || o1.ClosedAt != nil || o1.Metadata["plan"] != "vip" {
		t.Fatalf("unexpected order response: %+v", o1)
	}
	if o1.ExpiresAt.Sub(o1.CreatedAt) < 14*time.Minute || o1.ExpiresAt.Sub(o1.CreatedAt) > 16*time.Minute {
		t.Errorf("unexpected expires_at delta: %v", o1.ExpiresAt.Sub(o1.CreatedAt))
	}
	status, body = env.do(t, "POST", "/v1/payment-orders", bearer(personaKey.APIKey), orderReq)
	if status != http.StatusOK {
		t.Fatalf("idempotent replay status=%d body=%s", status, body)
	}
	oReplay := decode[orderResp](t, body)
	if oReplay.ID != o1.ID || oReplay.PayURL != o1.PayURL {
		t.Fatalf("replay returned different order: %+v vs %+v", oReplay, o1)
	}
	conflict := map[string]any{
		"out_trade_no": "order-1001", "account_ref": "acct_1", "provider": "mock", "amount_fen": 600,
	}
	status, body = env.do(t, "POST", "/v1/payment-orders", bearer(personaKey.APIKey), conflict)
	expectError(t, status, body, http.StatusConflict, "idempotency_conflict")
	var count int
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT COUNT(*) FROM payment_orders WHERE app_id='persona_ar' AND out_trade_no='order-1001'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("idempotent create should persist exactly one order: count=%d err=%v", count, err)
	}

	// request validation errors
	badCases := []struct {
		name   string
		mutate func(map[string]any)
		code   string
	}{
		{"zero amount", func(m map[string]any) { m["amount_fen"] = 0 }, "invalid_amount"},
		{"too large amount", func(m map[string]any) { m["amount_fen"] = 100000001 }, "invalid_amount"},
		{"unknown provider", func(m map[string]any) { m["provider"] = "alipay" }, "invalid_provider"},
		{"non CNY currency", func(m map[string]any) { m["currency"] = "USD" }, "invalid_currency"},
		{"bad out_trade_no", func(m map[string]any) { m["out_trade_no"] = "bad/no" }, "invalid_request"},
		{"too short expires", func(m map[string]any) { m["expires_in_seconds"] = 30 }, "invalid_request"},
		{"non object metadata", func(m map[string]any) { m["metadata"] = []int{1} }, "invalid_request"},
		{"long description", func(m map[string]any) { m["description"] = strings.Repeat("长", 257) }, "invalid_request"},
	}
	for _, tc := range badCases {
		m := map[string]any{
			"out_trade_no": "order-1002", "account_ref": "acct_1", "provider": "mock", "amount_fen": 500,
			"currency": "CNY", "description": "test",
		}
		tc.mutate(m)
		status, body := env.do(t, "POST", "/v1/payment-orders", bearer(personaKey.APIKey), m)
		if status != http.StatusBadRequest {
			t.Errorf("%s: status=%d want 400 body=%s", tc.name, status, body)
			continue
		}
		envErr := decode[errorEnvelope](t, body)
		if envErr.Error.Code != tc.code {
			t.Errorf("%s: code=%q want %q", tc.name, envErr.Error.Code, tc.code)
		}
	}

	// get by id / out_trade_no / tenant isolation
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, bearer(personaKey.APIKey), nil)
	if status != http.StatusOK {
		t.Fatalf("get order status=%d body=%s", status, body)
	}
	if got := decode[orderResp](t, body); got.ID != o1.ID || got.Status != "pending" {
		t.Fatalf("unexpected get order: %+v", got)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, bearer(otherKey.APIKey), nil)
	expectError(t, status, body, http.StatusNotFound, "order_not_found")
	status, body = env.do(t, "GET", "/v1/payment-orders?out_trade_no=order-1001", bearer(personaKey.APIKey), nil)
	if status != http.StatusOK {
		t.Fatalf("get by out_trade_no status=%d body=%s", status, body)
	}
	if got := decode[orderResp](t, body); got.ID != o1.ID {
		t.Fatalf("get by out_trade_no returned wrong order: %+v", got)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders?out_trade_no=order-1001", bearer(otherKey.APIKey), nil)
	expectError(t, status, body, http.StatusNotFound, "order_not_found")
	status, body = env.do(t, "GET", "/v1/payment-orders", bearer(personaKey.APIKey), nil)
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	status, body = env.do(t, "GET", "/v1/payment-orders/pay_missing", bearer(personaKey.APIKey), nil)
	expectError(t, status, body, http.StatusNotFound, "order_not_found")

	// mock pay (公共联调端点，无 app 凭据) + 幂等
	status, body = env.do(t, "POST", "/v1/mock/pay/"+o1.ID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("mock pay status=%d body=%s", status, body)
	}
	paid := decode[orderResp](t, body)
	if paid.Status != "paid" || paid.ProviderTradeNo != "MOCK-"+o1.ID || paid.PaidAt == nil || paid.PayURL != o1.PayURL {
		t.Fatalf("unexpected paid order: %+v", paid)
	}
	status, body = env.do(t, "POST", "/v1/mock/pay/"+o1.ID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("mock pay replay status=%d body=%s", status, body)
	}
	paid2 := decode[orderResp](t, body)
	if paid2.PaidAt == nil || paid2.ProviderTradeNo != paid.ProviderTradeNo {
		t.Fatalf("mock pay replay changed payment data: %+v vs %+v", paid2, paid)
	}
	// Postgres timestamptz 为微秒精度，而首次响应来自内存纳秒时间；用 1ms 容差比较。
	if diff := paid2.PaidAt.Sub(*paid.PaidAt); diff < -time.Millisecond || diff > time.Millisecond {
		t.Fatalf("mock pay replay changed paid_at by %v: %v vs %v", diff, *paid2.PaidAt, *paid.PaidAt)
	}

	// close pending order + close idempotency + mock pay rejected on closed
	status, body = env.do(t, "POST", "/v1/payment-orders", bearer(personaKey.APIKey), map[string]any{
		"out_trade_no": "order-close-1", "provider": "mock", "amount_fen": 200,
	})
	if status != http.StatusCreated {
		t.Fatalf("create close order status=%d body=%s", status, body)
	}
	closeOrder := decode[orderResp](t, body)
	status, body = env.do(t, "POST", "/v1/payment-orders/"+closeOrder.ID+"/close", bearer(personaKey.APIKey), nil)
	if status != http.StatusOK {
		t.Fatalf("close order status=%d body=%s", status, body)
	}
	closed := decode[orderResp](t, body)
	if closed.Status != "closed" || closed.ClosedAt == nil {
		t.Fatalf("order not closed: %+v", closed)
	}
	status, body = env.do(t, "POST", "/v1/payment-orders/"+closeOrder.ID+"/close", bearer(otherKey.APIKey), nil)
	expectError(t, status, body, http.StatusNotFound, "order_not_found")
	status, body = env.do(t, "POST", "/v1/payment-orders/"+closeOrder.ID+"/close", bearer(personaKey.APIKey), nil)
	if status != http.StatusOK {
		t.Fatalf("close order replay status=%d body=%s", status, body)
	}
	closed2 := decode[orderResp](t, body)
	if closed2.Status != "closed" || closed2.ClosedAt == nil {
		t.Fatalf("close replay changed order state: %+v vs %+v", closed2, closed)
	}
	if diff := closed2.ClosedAt.Sub(*closed.ClosedAt); diff < -time.Millisecond || diff > time.Millisecond {
		t.Errorf("close replay changed closed_at by %v: %v vs %v", diff, *closed2.ClosedAt, *closed.ClosedAt)
	}
	status, body = env.do(t, "POST", "/v1/mock/pay/"+closeOrder.ID, nil, nil)
	expectError(t, status, body, http.StatusConflict, "order_not_pending")

	// expired order lazy close + mock pay rejected
	status, body = env.do(t, "POST", "/v1/payment-orders", bearer(personaKey.APIKey), map[string]any{
		"out_trade_no": "order-exp-1", "provider": "mock", "amount_fen": 150,
	})
	if status != http.StatusCreated {
		t.Fatalf("create expired order status=%d body=%s", status, body)
	}
	expOrder := decode[orderResp](t, body)
	if _, err := env.st.Pool().Exec(dbCtx(t), `UPDATE payment_orders SET expires_at = now() - interval '1 second' WHERE id=$1`, expOrder.ID); err != nil {
		t.Fatalf("force expire order: %v", err)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+expOrder.ID, bearer(personaKey.APIKey), nil)
	if status != http.StatusOK {
		t.Fatalf("get expired order status=%d body=%s", status, body)
	}
	expired := decode[orderResp](t, body)
	if expired.Status != "closed" || expired.ClosedAt == nil {
		t.Fatalf("expired pending order should lazy-close: %+v", expired)
	}
	status, body = env.do(t, "POST", "/v1/mock/pay/"+expOrder.ID, nil, nil)
	expectError(t, status, body, http.StatusConflict, "order_expired")

	// refund validations and cross-tenant isolation
	status, body = env.do(t, "POST", "/v1/payment-orders", bearer(personaKey.APIKey), map[string]any{
		"out_trade_no": "order-unpaid-1", "provider": "mock", "amount_fen": 300,
	})
	if status != http.StatusCreated {
		t.Fatalf("create unpaid order status=%d body=%s", status, body)
	}
	unpaid := decode[orderResp](t, body)
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), map[string]any{
		"order_id": unpaid.ID, "app_refund_no": "rf-unpaid-1", "amount_fen": 100,
	})
	expectError(t, status, body, http.StatusConflict, "order_not_paid")
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), map[string]any{
		"order_id": o1.ID, "app_refund_no": "rf-zero", "amount_fen": 0,
	})
	expectError(t, status, body, http.StatusBadRequest, "invalid_amount")
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), map[string]any{
		"order_id": o1.ID, "app_refund_no": "rf-too-much", "amount_fen": 501,
	})
	expectError(t, status, body, http.StatusConflict, "refund_exceeds_amount")
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), map[string]any{
		"order_id": "pay_missing", "app_refund_no": "rf-missing-order", "amount_fen": 100,
	})
	expectError(t, status, body, http.StatusNotFound, "order_not_found")
	status, body = env.do(t, "POST", "/v1/refunds", bearer(otherKey.APIKey), map[string]any{
		"order_id": o1.ID, "app_refund_no": "rf-cross-tenant", "amount_fen": 100,
	})
	expectError(t, status, body, http.StatusNotFound, "order_not_found")

	// partial refund success + idempotent replay + conflict
	refundReq := map[string]any{"order_id": o1.ID, "app_refund_no": "rf-1", "amount_fen": 200, "reason": "部分退款"}
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), refundReq)
	if status != http.StatusCreated {
		t.Fatalf("create refund status=%d body=%s", status, body)
	}
	rf1 := decode[refundResp](t, body)
	if !strings.HasPrefix(rf1.ID, "rf_") || rf1.AppID != "persona_ar" || rf1.OrderID != o1.ID || rf1.AppRefundNo != "rf-1" ||
		rf1.AmountFen != 200 || rf1.Status != "success" || rf1.ProviderRefundNo != "MOCKR-"+rf1.ID || rf1.Reason != "部分退款" ||
		rf1.FinishedAt == nil || rf1.FailureReason != "" {
		t.Fatalf("unexpected refund response: %+v", rf1)
	}
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), refundReq)
	if status != http.StatusOK {
		t.Fatalf("refund replay status=%d body=%s", status, body)
	}
	if rfReplay := decode[refundResp](t, body); rfReplay.ID != rf1.ID || rfReplay.Status != "success" {
		t.Fatalf("refund replay returned different refund: %+v", rfReplay)
	}
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), map[string]any{
		"order_id": o1.ID, "app_refund_no": "rf-1", "amount_fen": 201,
	})
	expectError(t, status, body, http.StatusConflict, "idempotency_conflict")
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), map[string]any{
		"order_id": unpaid.ID, "app_refund_no": "rf-1", "amount_fen": 200,
	})
	expectError(t, status, body, http.StatusConflict, "idempotency_conflict")
	status, body = env.do(t, "GET", "/v1/refunds/"+rf1.ID, bearer(personaKey.APIKey), nil)
	if status != http.StatusOK || decode[refundResp](t, body).ID != rf1.ID {
		t.Fatalf("get refund status=%d body=%s", status, body)
	}
	status, body = env.do(t, "GET", "/v1/refunds/"+rf1.ID, bearer(otherKey.APIKey), nil)
	expectError(t, status, body, http.StatusNotFound, "refund_not_found")
	status, body = env.do(t, "GET", "/v1/refunds/rf_missing", bearer(personaKey.APIKey), nil)
	expectError(t, status, body, http.StatusNotFound, "refund_not_found")
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, bearer(personaKey.APIKey), nil)
	if status != http.StatusOK {
		t.Fatalf("get order after refund status=%d body=%s", status, body)
	}
	if got := decode[orderResp](t, body); got.RefundedFen != 200 {
		t.Errorf("refunded_fen after partial refund = %d, want 200", got.RefundedFen)
	}

	// second refund consumes remaining 300; further refund rejected
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), map[string]any{
		"order_id": o1.ID, "app_refund_no": "rf-2", "amount_fen": 300,
	})
	if status != http.StatusCreated {
		t.Fatalf("create remaining refund status=%d body=%s", status, body)
	}
	if rf2 := decode[refundResp](t, body); rf2.Status != "success" || rf2.AmountFen != 300 {
		t.Fatalf("unexpected remaining refund: %+v", rf2)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, bearer(personaKey.APIKey), nil)
	if status != http.StatusOK || decode[orderResp](t, body).RefundedFen != 500 {
		t.Fatalf("order should be fully refunded: status=%d body=%s", status, body)
	}
	status, body = env.do(t, "POST", "/v1/refunds", bearer(personaKey.APIKey), map[string]any{
		"order_id": o1.ID, "app_refund_no": "rf-3", "amount_fen": 1,
	})
	expectError(t, status, body, http.StatusConflict, "refund_exceeds_amount")

	// mock pay disabled server: public mock endpoint must be 404 (defense in depth beyond env).
	cfgOff := *env.cfg
	cfgOff.MockPayEnabled = false
	offSvc := service.New(env.st, []provider.Provider{&provider.Mock{Enabled: false, PublicBaseURL: cfgOff.PublicBaseURL}}, service.Options{
		MinAmountFen: 1, MaxAmountFen: 100000000, DefaultTTL: 15 * time.Minute, MockPayEnabled: false,
	})
	off := httptest.NewServer(api.New(&cfgOff, offSvc))
	defer off.Close()
	resp, err := http.Post(off.URL+"/v1/mock/pay/"+o1.ID, "application/json", nil)
	if err != nil {
		t.Fatalf("post disabled mock pay: %v", err)
	}
	offBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	expectError(t, resp.StatusCode, offBody, http.StatusNotFound, "not_found")
}
