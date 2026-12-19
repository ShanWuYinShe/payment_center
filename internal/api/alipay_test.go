package api_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/api"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
	"github.com/ShanWuYinShe/payment_center/internal/service"
	"github.com/ShanWuYinShe/payment_center/internal/store"
)

func genAlipayAPIKey(t *testing.T) (*rsa.PrivateKey, string, string) {
	t.Helper()
	return genWechatTestRSAKey(t)
}

func alipayAPISignContent(params url.Values, excludeSignType bool) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		if k == "sign" || (excludeSignType && k == "sign_type") {
			continue
		}
		if params.Get(k) == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+params.Get(k))
	}
	return strings.Join(parts, "&")
}

func signAlipayAPIForm(t *testing.T, key *rsa.PrivateKey, params url.Values, excludeSignType bool) {
	t.Helper()
	hashed := sha256.Sum256([]byte(alipayAPISignContent(params, excludeSignType)))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hashed[:])
	if err != nil {
		t.Fatalf("sign alipay form: %v", err)
	}
	params.Set("sign", base64.StdEncoding.EncodeToString(sig))
}

func verifyAlipayAPIForm(t *testing.T, params url.Values, excludeSignType bool, pub *rsa.PublicKey) {
	t.Helper()
	sig, err := base64.StdEncoding.DecodeString(params.Get("sign"))
	if err != nil {
		t.Fatalf("decode alipay sign: %v", err)
	}
	hashed := sha256.Sum256([]byte(alipayAPISignContent(params, excludeSignType)))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, hashed[:], sig); err != nil {
		t.Fatalf("verify alipay form signature: %v", err)
	}
}

type alipayAPIGateway struct {
	mu       sync.Mutex
	captured []url.Values
	status   int
	body     string
}

func (g *alipayAPIGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	g.mu.Lock()
	cp := make(url.Values, len(r.PostForm))
	for k, v := range r.PostForm {
		cp[k] = append([]string(nil), v...)
	}
	g.captured = append(g.captured, cp)
	status, body := g.status, g.body
	g.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (g *alipayAPIGateway) setResponse(status int, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status = status
	g.body = body
}

func (g *alipayAPIGateway) snapshot() []url.Values {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]url.Values, len(g.captured))
	for i, v := range g.captured {
		cp := make(url.Values, len(v))
		for k, vals := range v {
			cp[k] = append([]string(nil), vals...)
		}
		out[i] = cp
	}
	return out
}

func signedAlipayRefundResponseForAPI(t *testing.T, key *rsa.PrivateKey, node string) string {
	t.Helper()
	hashed := sha256.Sum256([]byte(node))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hashed[:])
	if err != nil {
		t.Fatalf("sign alipay refund response node: %v", err)
	}
	return "{\"alipay_trade_refund_response\":" + node + ",\"sign\":\"" + base64.StdEncoding.EncodeToString(sig) + "\"}"
}

func useAlipayTestEnv(t *testing.T, env *apiEnv, gatewayURL, publicBase string) {
	t.Helper()
	cipher, err := service.NewWebhookCipher(strings.Repeat("0123456789abcdef", 4))
	if err != nil {
		t.Fatalf("NewWebhookCipher: %v", err)
	}
	svc := service.New(env.st, []provider.Provider{&provider.Mock{Enabled: true, PublicBaseURL: env.cfg.PublicBaseURL}}, service.Options{
		MinAmountFen: 1, MaxAmountFen: 100000000, DefaultTTL: 15 * time.Minute, MockPayEnabled: true,
		WebhookCipher: cipher, WebhookMaxAttempts: 3, WebhookLease: 20 * time.Millisecond,
		WebhookDeliveryTimeout: 2 * time.Second, WebhookBackoff: func(int) time.Duration { return 5 * time.Millisecond },
		PublicBaseURL: publicBase, AlipayGateway: gatewayURL,
	})
	ts := httptest.NewServer(api.New(env.cfg, svc))
	t.Cleanup(ts.Close)
	env.base = ts.URL
	env.svc = svc
}

func alipayPayNotifyForm(appID, orderID, tradeNo, totalAmount, tradeStatus string) url.Values {
	return url.Values{
		"app_id":       {appID},
		"out_trade_no": {orderID},
		"trade_no":     {tradeNo},
		"total_amount": {totalAmount},
		"trade_status": {tradeStatus},
		"charset":      {"utf-8"},
		"sign_type":    {"RSA2"},
		"timestamp":    {"2026-12-18 20:00:00"},
	}
}

func postAlipayNotify(env *apiEnv, pathAppID string, form url.Values) (int, []byte) {
	req, err := http.NewRequest(http.MethodPost, env.base+"/v1/callbacks/alipay/"+pathAppID+"/notify", strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := env.client.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func TestAlipayChannelConfigOrdersRefundsAndCallbacks(t *testing.T) {
	env := newAPIEnv(t)
	merchantKey, merchantPrivPEM, _ := genAlipayAPIKey(t)
	platformKey, _, platformPubPEM := genAlipayAPIKey(t)
	const (
		aliAppID = "ali_app_test_001"
		appID    = "alipay_app"
	)
	gateway := &alipayAPIGateway{status: http.StatusOK, body: signedAlipayRefundResponseForAPI(t, platformKey, "{\"code\":\"10000\",\"msg\":\"Success\",\"fund_change\":\"Y\",\"trade_no\":\"ALIREF001\",\"out_request_no\":\"x\"}")}
	srv := httptest.NewServer(gateway)
	defer srv.Close()
	useAlipayTestEnv(t, env, srv.URL, "https://pay.example.test")

	status, body := env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": appID, "name": "Alipay App"})
	if status != http.StatusCreated {
		t.Fatalf("create app status=%d body=%s", status, body)
	}
	status, body = env.do(t, "POST", "/v1/admin/apps/"+appID+"/keys", adminHeaders(), nil)
	if status != http.StatusCreated {
		t.Fatalf("issue key status=%d body=%s", status, body)
	}
	auth := bearer(decode[keyResp](t, body).APIKey)
	channelPath := "/v1/admin/apps/" + appID + "/channels/alipay"
	orderReq := map[string]any{
		"out_trade_no": "ali-order-1", "account_ref": "acct_ali", "provider": "alipay",
		"amount_fen": 500, "currency": "CNY", "description": "充值", "expires_in_seconds": 900,
	}

	// 未配置支付宝渠道：provider 已知但无配置 → 503 provider_unavailable 且不落单。
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, orderReq)
	expectError(t, status, body, http.StatusServiceUnavailable, "provider_unavailable")
	status, body = env.do(t, "GET", "/v1/payment-orders?out_trade_no=ali-order-1", auth, nil)
	expectError(t, status, body, http.StatusNotFound, "order_not_found")
	status, body = env.do(t, "GET", "/v1/admin/apps/"+appID+"/channels", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("empty channels status=%d body=%s", status, body)
	}
	if empty := decode[channelListResp](t, body); empty.Channels == nil || len(empty.Channels) != 0 {
		t.Fatalf("empty channels = %+v, want []", empty.Channels)
	}

	channelCfg := map[string]any{"app_id": aliAppID, "private_key_pem": merchantPrivPEM, "public_key_pem": platformPubPEM}
	status, body = env.do(t, "PUT", channelPath, nil, channelCfg)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "PUT", "/v1/admin/apps/missing_app/channels/alipay", adminHeaders(), channelCfg)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	status, body = env.do(t, "PUT", "/v1/admin/apps/"+appID+"/channels/paypal", adminHeaders(), channelCfg)
	expectError(t, status, body, http.StatusBadRequest, "invalid_provider")
	badCfg := map[string]any{"app_id": aliAppID, "private_key_pem": "not-a-private-key", "public_key_pem": platformPubPEM}
	status, body = env.do(t, "PUT", channelPath, adminHeaders(), badCfg)
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	if strings.Contains(string(body), "not-a-private-key") {
		t.Fatalf("invalid config response echoed input: %s", body)
	}

	// 合法配置：响应/列表/DB 密文不含密钥或 PEM。
	status, body = env.do(t, "PUT", channelPath, adminHeaders(), channelCfg)
	if status != http.StatusOK {
		t.Fatalf("put alipay channel status=%d body=%s", status, body)
	}
	meta := decode[channelMetaResp](t, body)
	if meta.AppID != appID || meta.Provider != "alipay" || meta.ChannelAppID != aliAppID || meta.MchID != "" || meta.SerialNo != "" || !meta.Enabled || meta.CreatedAt.IsZero() || meta.UpdatedAt.IsZero() {
		t.Fatalf("unexpected alipay channel metadata: %+v", meta)
	}
	for _, secret := range []string{merchantPrivPEM, platformPubPEM, "PRIVATE KEY", "BEGIN PUBLIC KEY"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("channel response leaked secret material: %s", body)
		}
	}
	if strings.Contains(string(body), "private_key_pem") || strings.Contains(string(body), "public_key_pem") || strings.Contains(string(body), "config_ciphertext") {
		t.Fatalf("channel response contains secret field names: %s", body)
	}
	status, body = env.do(t, "GET", "/v1/admin/apps/"+appID+"/channels", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("list channels status=%d body=%s", status, body)
	}
	listed := decode[channelListResp](t, body)
	if len(listed.Channels) != 1 || listed.Channels[0].Provider != "alipay" || listed.Channels[0].ChannelAppID != aliAppID || !listed.Channels[0].Enabled {
		t.Fatalf("unexpected alipay channel list: %+v", listed)
	}
	if strings.Contains(string(body), merchantPrivPEM) || strings.Contains(string(body), platformPubPEM) || strings.Contains(string(body), "PRIVATE KEY") {
		t.Fatalf("channel list leaked secret material: %s", body)
	}
	var configCiphertext string
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT config_ciphertext FROM app_channel_configs WHERE app_id=$1 AND provider=$2`, appID, "alipay").Scan(&configCiphertext); err != nil {
		t.Fatalf("read alipay channel ciphertext: %v", err)
	}
	if configCiphertext == "" || strings.Contains(configCiphertext, merchantPrivPEM) || strings.Contains(configCiphertext, platformPubPEM) || strings.Contains(configCiphertext, "PRIVATE KEY") {
		t.Fatalf("alipay channel config must be encrypted")
	}

	// 支付宝 WAP 下单：返回带 RSA2 签名的收银台 URL；无需上游 HTTP 请求；幂等重放不改变订单。
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, orderReq)
	if status != http.StatusCreated {
		t.Fatalf("create alipay order status=%d body=%s", status, body)
	}
	o1 := decode[orderResp](t, body)
	if !strings.HasPrefix(o1.ID, "pay_") || o1.Provider != "alipay" || o1.Status != "pending" || o1.PayURL == "" || o1.AmountFen != 500 || o1.Currency != "CNY" {
		t.Fatalf("unexpected alipay order: %+v", o1)
	}
	u, err := url.Parse(o1.PayURL)
	if err != nil {
		t.Fatalf("parse alipay pay_url: %v", err)
	}
	if u.Scheme+"://"+u.Host != srv.URL {
		t.Fatalf("alipay pay_url base = %s://%s, want %s", u.Scheme, u.Host, srv.URL)
	}
	params := u.Query()
	if params.Get("app_id") != aliAppID || params.Get("method") != "alipay.trade.wap.pay" || params.Get("charset") != "utf-8" || params.Get("sign_type") != "RSA2" || params.Get("version") != "1.0" {
		t.Fatalf("unexpected alipay pay params: %v", params)
	}
	if params.Get("notify_url") != "https://pay.example.test/v1/callbacks/alipay/"+appID+"/notify" || params.Get("timestamp") == "" || params.Get("sign") == "" {
		t.Fatalf("unexpected alipay notify_url/timestamp/sign: %v", params)
	}
	verifyAlipayAPIForm(t, params, false, &merchantKey.PublicKey)
	var biz map[string]any
	if err := json.Unmarshal([]byte(params.Get("biz_content")), &biz); err != nil {
		t.Fatalf("parse alipay biz_content: %v", err)
	}
	if biz["out_trade_no"] != o1.ID || biz["total_amount"] != "5.00" || biz["subject"] != "充值" || biz["product_code"] != "QUICK_WAP_WAY" {
		t.Fatalf("unexpected alipay biz_content: %s", params.Get("biz_content"))
	}
	cst := time.FixedZone("CST", 8*3600)
	if biz["time_expire"] != o1.ExpiresAt.In(cst).Format("2006-01-02 15:04:05") {
		t.Fatalf("alipay time_expire = %v, want %s", biz["time_expire"], o1.ExpiresAt.In(cst).Format("2006-01-02 15:04:05"))
	}
	if len(gateway.snapshot()) != 0 {
		t.Fatalf("WAP URL creation must not call gateway")
	}
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, orderReq)
	if status != http.StatusOK || decode[orderResp](t, body).ID != o1.ID || decode[orderResp](t, body).PayURL != o1.PayURL || len(gateway.snapshot()) != 0 {
		t.Fatalf("alipay order replay status=%d body=%s", status, body)
	}

	// 支付异步通知：验签成功 → 幂等 paid；重复通知不改变 paid_at/trade_no。
	payForm := alipayPayNotifyForm(aliAppID, o1.ID, "ALITRADE001", "5.00", "TRADE_SUCCESS")
	signAlipayAPIForm(t, platformKey, payForm, true)
	status, body = postAlipayNotify(env, appID, payForm)
	if status != http.StatusOK || string(body) != "success" {
		t.Fatalf("alipay payment notify status=%d body=%q, want 200 success", status, body)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get paid alipay order status=%d body=%s", status, body)
	}
	paid := decode[orderResp](t, body)
	if paid.Status != "paid" || paid.ProviderTradeNo != "ALITRADE001" || paid.PaidAt == nil {
		t.Fatalf("unexpected paid alipay order: %+v", paid)
	}
	firstPaidAt := *paid.PaidAt
	status, body = postAlipayNotify(env, appID, payForm)
	if status != http.StatusOK || string(body) != "success" {
		t.Fatalf("duplicate alipay payment notify status=%d body=%q", status, body)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, auth, nil)
	if dup := decode[orderResp](t, body); dup.PaidAt == nil || !dup.PaidAt.Equal(firstPaidAt) || dup.ProviderTradeNo != "ALITRADE001" {
		t.Fatalf("duplicate payment notify changed order: %+v vs %v", dup, firstPaidAt)
	}

	// 第二张订单：篡改/缺签/app_id 不符/金额不符/未知 app 均拒绝；正确通知后 PAID。
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, map[string]any{"out_trade_no": "ali-order-2", "provider": "alipay", "amount_fen": 500})
	if status != http.StatusCreated {
		t.Fatalf("create alipay order2 status=%d body=%s", status, body)
	}
	o2 := decode[orderResp](t, body)
	tampered := alipayPayNotifyForm(aliAppID, o2.ID, "ALITRADE002", "5.00", "TRADE_SUCCESS")
	signAlipayAPIForm(t, platformKey, tampered, true)
	tampered.Set("total_amount", "5.01")
	status, body = postAlipayNotify(env, appID, tampered)
	if status != http.StatusBadRequest || string(body) != "failure" {
		t.Fatalf("tampered alipay notify status=%d body=%q", status, body)
	}
	missingSign := alipayPayNotifyForm(aliAppID, o2.ID, "ALITRADE002", "5.00", "TRADE_SUCCESS")
	status, body = postAlipayNotify(env, appID, missingSign)
	if status != http.StatusBadRequest || string(body) != "failure" {
		t.Fatalf("missing-sign alipay notify status=%d body=%q", status, body)
	}
	wrongApp := alipayPayNotifyForm("ali_other_app", o2.ID, "ALITRADE002", "5.00", "TRADE_SUCCESS")
	signAlipayAPIForm(t, platformKey, wrongApp, true)
	status, body = postAlipayNotify(env, appID, wrongApp)
	if status != http.StatusBadRequest || string(body) != "failure" {
		t.Fatalf("wrong-app alipay notify status=%d body=%q", status, body)
	}
	wrongAmt := alipayPayNotifyForm(aliAppID, o2.ID, "ALITRADE002", "5.01", "TRADE_SUCCESS")
	signAlipayAPIForm(t, platformKey, wrongAmt, true)
	status, body = postAlipayNotify(env, appID, wrongAmt)
	if status != http.StatusBadRequest || string(body) != "failure" {
		t.Fatalf("wrong-amount alipay notify status=%d body=%q", status, body)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o2.ID, auth, nil)
	if got := decode[orderResp](t, body); got.Status != "pending" || got.ProviderTradeNo != "" {
		t.Fatalf("rejected alipay notifications changed order2: %+v", got)
	}
	missingAppForm := alipayPayNotifyForm(aliAppID, o2.ID, "ALITRADE002", "5.00", "TRADE_SUCCESS")
	signAlipayAPIForm(t, platformKey, missingAppForm, true)
	status, body = postAlipayNotify(env, "missing_app", missingAppForm)
	if status != http.StatusServiceUnavailable || string(body) != "failure" {
		t.Fatalf("unknown-app alipay notify status=%d body=%q, want 503 failure", status, body)
	}
	goodO2 := alipayPayNotifyForm(aliAppID, o2.ID, "ALITRADE002", "5.00", "TRADE_SUCCESS")
	signAlipayAPIForm(t, platformKey, goodO2, true)
	status, body = postAlipayNotify(env, appID, goodO2)
	if status != http.StatusOK || string(body) != "success" {
		t.Fatalf("good alipay order2 notify status=%d body=%q", status, body)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o2.ID, auth, nil)
	if got := decode[orderResp](t, body); got.Status != "paid" || got.ProviderTradeNo != "ALITRADE002" || got.PaidAt == nil {
		t.Fatalf("order2 not paid after valid notify: %+v", got)
	}
	mismatchTrade := alipayPayNotifyForm(aliAppID, o2.ID, "ALITRADE002B", "5.00", "TRADE_SUCCESS")
	signAlipayAPIForm(t, platformKey, mismatchTrade, true)
	status, body = postAlipayNotify(env, appID, mismatchTrade)
	if status != http.StatusBadRequest || string(body) != "failure" {
		t.Fatalf("trade_no-mismatch alipay notify status=%d body=%q", status, body)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o2.ID, auth, nil)
	if got := decode[orderResp](t, body); got.ProviderTradeNo != "ALITRADE002" {
		t.Fatalf("trade_no-mismatch notify overwrote provider_trade_no: %+v", got)
	}

	// 同步退款成功：Gateway 表单签名/字段正确；订单 refunded_fen 增加；重放不重复调上游。
	status, body = env.do(t, "POST", "/v1/refunds", auth, map[string]any{"order_id": o1.ID, "app_refund_no": "ali-rf-1", "amount_fen": 200, "reason": "部分退款"})
	if status != http.StatusCreated {
		t.Fatalf("create alipay refund status=%d body=%s", status, body)
	}
	rf1 := decode[refundResp](t, body)
	if !strings.HasPrefix(rf1.ID, "rf_") || rf1.Status != "success" || rf1.ProviderRefundNo != "ALIREF001" || rf1.AmountFen != 200 || rf1.FinishedAt == nil {
		t.Fatalf("unexpected alipay refund: %+v", rf1)
	}
	captured := gateway.snapshot()
	if len(captured) != 1 {
		t.Fatalf("alipay gateway refund requests=%d, want 1", len(captured))
	}
	form := captured[0]
	if form.Get("app_id") != aliAppID || form.Get("method") != "alipay.trade.refund" || form.Get("sign_type") != "RSA2" || form.Get("timestamp") == "" || form.Get("sign") == "" {
		t.Fatalf("unexpected alipay refund request form: %v", form)
	}
	verifyAlipayAPIForm(t, form, false, &merchantKey.PublicKey)
	var rBiz map[string]any
	if err := json.Unmarshal([]byte(form.Get("biz_content")), &rBiz); err != nil {
		t.Fatalf("parse alipay refund biz_content: %v", err)
	}
	if rBiz["out_trade_no"] != o1.ID || rBiz["refund_amount"] != "2.00" || rBiz["out_request_no"] != rf1.ID || rBiz["refund_reason"] != "部分退款" {
		t.Fatalf("unexpected alipay refund biz_content: %v", rBiz)
	}
	status, body = env.do(t, "POST", "/v1/refunds", auth, map[string]any{"order_id": o1.ID, "app_refund_no": "ali-rf-1", "amount_fen": 200, "reason": "部分退款"})
	if status != http.StatusOK || decode[refundResp](t, body).ID != rf1.ID || len(gateway.snapshot()) != 1 {
		t.Fatalf("replay alipay refund status=%d body=%s upstream=%d", status, body, len(gateway.snapshot()))
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, auth, nil)
	if got := decode[orderResp](t, body); got.RefundedFen != 200 {
		t.Fatalf("order1 refunded_fen after refund = %d, want 200", got.RefundedFen)
	}

	// 同步退款业务失败：502 provider_error，退款落 failed 且订单 refunded_fen 不变。
	gateway.setResponse(http.StatusOK, signedAlipayRefundResponseForAPI(t, platformKey, "{\"code\":\"40004\",\"msg\":\"Business Failed\",\"sub_code\":\"ACQ.REFUND_AMT_NOT_EQUAL_TOTAL\",\"sub_msg\":\"退款金额超限\"}"))
	status, body = env.do(t, "POST", "/v1/refunds", auth, map[string]any{"order_id": o2.ID, "app_refund_no": "ali-rf-2", "amount_fen": 500, "reason": "fail test"})
	expectError(t, status, body, http.StatusBadGateway, "provider_error")
	var failedRefundID string
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT id FROM refunds WHERE app_id=$1 AND app_refund_no=$2`, appID, "ali-rf-2").Scan(&failedRefundID); err != nil {
		t.Fatalf("query failed alipay refund id: %v", err)
	}
	status, body = env.do(t, "GET", "/v1/refunds/"+failedRefundID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get failed refund status=%d body=%s", status, body)
	}
	failedRefund := decode[refundResp](t, body)
	if failedRefund.Status != "failed" || !strings.Contains(failedRefund.FailureReason, "40004") || !strings.Contains(failedRefund.FailureReason, "退款金额超限") {
		t.Fatalf("unexpected failed alipay refund: %+v", failedRefund)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o2.ID, auth, nil)
	if got := decode[orderResp](t, body); got.RefundedFen != 0 {
		t.Fatalf("failed alipay refund changed order2 refunded_fen: %+v", got)
	}
	if len(gateway.snapshot()) != 2 {
		t.Fatalf("alipay gateway refund requests=%d, want 2", len(gateway.snapshot()))
	}

	// 同步退款响应原始节点被篡改（签名不再匹配）：502 provider_error，退款 failed，订单不变。
	tamperedResponse := strings.Replace(signedAlipayRefundResponseForAPI(t, platformKey, "{\"code\":\"10000\",\"msg\":\"Success\",\"fund_change\":\"Y\",\"trade_no\":\"ALITAMPER001\"}"), "ALITAMPER001", "ALITAMPER999", 1)
	gateway.setResponse(http.StatusOK, tamperedResponse)
	status, body = env.do(t, "POST", "/v1/refunds", auth, map[string]any{"order_id": o2.ID, "app_refund_no": "ali-rf-tampered", "amount_fen": 100, "reason": "tampered response"})
	expectError(t, status, body, http.StatusBadGateway, "provider_error")
	var tamperedRefundID string
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT id FROM refunds WHERE app_id=$1 AND app_refund_no=$2`, appID, "ali-rf-tampered").Scan(&tamperedRefundID); err != nil {
		t.Fatalf("query tampered-response refund id: %v", err)
	}
	status, body = env.do(t, "GET", "/v1/refunds/"+tamperedRefundID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get tampered-response refund status=%d body=%s", status, body)
	}
	tamperedRefund := decode[refundResp](t, body)
	if tamperedRefund.Status != "failed" || !strings.Contains(tamperedRefund.FailureReason, "signature") {
		t.Fatalf("tampered response refund should fail with signature reason: %+v", tamperedRefund)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o2.ID, auth, nil)
	if got := decode[orderResp](t, body); got.RefundedFen != 0 {
		t.Fatalf("tampered response refund changed order2 refunded_fen: %+v", got)
	}
	if len(gateway.snapshot()) != 3 {
		t.Fatalf("alipay gateway refund requests=%d, want 3", len(gateway.snapshot()))
	}

	// 异步退款通知分支：同一 notify 端点，out_biz_no=退款 ID，refund_fee 校验后幂等结算。
	asyncRefund, _, created, err := env.st.CreateRefundIntent(dbCtx(t), store.CreateRefundParams{
		ID: "rf_alipay_async_1", AppID: appID, OrderID: o2.ID, AppRefundNo: "ali-rf-async", AmountFen: 150, Reason: "异步退款通知",
	})
	if err != nil || !created {
		t.Fatalf("CreateRefundIntent for alipay async notify: created=%v err=%v", created, err)
	}
	refundNotify := url.Values{
		"app_id":       {aliAppID},
		"out_trade_no": {o2.ID},
		"trade_no":     {"ALIREFNOTIFY001"},
		"out_biz_no":   {asyncRefund.ID},
		"refund_fee":   {"1.50"},
		"total_amount": {"5.00"},
		"sign_type":    {"RSA2"},
		"charset":      {"utf-8"},
	}
	signAlipayAPIForm(t, platformKey, refundNotify, true)
	status, body = postAlipayNotify(env, appID, refundNotify)
	if status != http.StatusOK || string(body) != "success" {
		t.Fatalf("alipay refund notify status=%d body=%q, want 200 success", status, body)
	}
	status, body = env.do(t, "GET", "/v1/refunds/"+asyncRefund.ID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get async settled refund status=%d body=%s", status, body)
	}
	settled := decode[refundResp](t, body)
	if settled.Status != "success" || settled.ProviderRefundNo != "ALIREFNOTIFY001" || settled.FinishedAt == nil {
		t.Fatalf("unexpected async settled alipay refund: %+v", settled)
	}
	status, body = postAlipayNotify(env, appID, refundNotify)
	if status != http.StatusOK || string(body) != "success" {
		t.Fatalf("duplicate alipay refund notify status=%d body=%q", status, body)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o2.ID, auth, nil)
	if got := decode[orderResp](t, body); got.RefundedFen != 150 {
		t.Fatalf("order2 refunded_fen after async refund notify = %d, want 150", got.RefundedFen)
	}

	// 删除支付宝渠道：鉴权、幂等、空列表；删除后新订单 503 provider_unavailable。
	status, body = env.do(t, "DELETE", channelPath, nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "DELETE", channelPath, adminHeaders(), nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete alipay channel status=%d body=%s", status, body)
	}
	status, body = env.do(t, "DELETE", channelPath, adminHeaders(), nil)
	if status != http.StatusNoContent {
		t.Fatalf("repeat delete alipay channel status=%d body=%s", status, body)
	}
	status, body = env.do(t, "DELETE", "/v1/admin/apps/missing_app/channels/alipay", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	status, body = env.do(t, "DELETE", "/v1/admin/apps/"+appID+"/channels/paypal", adminHeaders(), nil)
	expectError(t, status, body, http.StatusBadRequest, "invalid_provider")
	status, body = env.do(t, "GET", "/v1/admin/apps/"+appID+"/channels", adminHeaders(), nil)
	if after := decode[channelListResp](t, body); status != http.StatusOK || len(after.Channels) != 0 {
		t.Fatalf("alipay channels after delete status=%d body=%s", status, body)
	}
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, map[string]any{"out_trade_no": "ali-order-after-delete", "provider": "alipay", "amount_fen": 100})
	expectError(t, status, body, http.StatusServiceUnavailable, "provider_unavailable")
}
