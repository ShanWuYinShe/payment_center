package api_test

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/api"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
	"github.com/ShanWuYinShe/payment_center/internal/service"
)

type channelMetaResp struct {
	AppID        string    `json:"app_id"`
	Provider     string    `json:"provider"`
	ChannelAppID string    `json:"channel_app_id"`
	MchID        string    `json:"mch_id"`
	SerialNo     string    `json:"serial_no"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type channelListResp struct {
	Channels []channelMetaResp `json:"channels"`
}

type capturedGatewayReq struct {
	path string
	auth string
	body []byte
}

type wechatGateway struct {
	mu               sync.Mutex
	payReqs          []capturedGatewayReq
	refundReqs       []capturedGatewayReq
	h5URL            string
	nextRefundStatus string
}

func (g *wechatGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var resp any
	status := http.StatusOK
	g.mu.Lock()
	switch r.URL.Path {
	case "/v3/pay/transactions/h5":
		g.payReqs = append(g.payReqs, capturedGatewayReq{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body})
		resp = map[string]any{"h5_url": g.h5URL}
	case "/v3/refund/domestic/refunds":
		g.refundReqs = append(g.refundReqs, capturedGatewayReq{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body})
		refundStatus := g.nextRefundStatus
		if refundStatus == "" {
			refundStatus = "PROCESSING"
		}
		var req struct {
			OutRefundNo string `json:"out_refund_no"`
		}
		_ = json.Unmarshal(body, &req)
		resp = map[string]any{"refund_id": "WXREF-" + req.OutRefundNo, "status": refundStatus}
	default:
		status = http.StatusNotFound
	}
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if resp != nil {
		_ = json.NewEncoder(w).Encode(resp)
	}
}

func (g *wechatGateway) setNextRefundStatus(s string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextRefundStatus = s
}

func (g *wechatGateway) snapshotPay() []capturedGatewayReq {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]capturedGatewayReq, len(g.payReqs))
	copy(out, g.payReqs)
	return out
}

func (g *wechatGateway) snapshotRefund() []capturedGatewayReq {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]capturedGatewayReq, len(g.refundReqs))
	copy(out, g.refundReqs)
	return out
}

func genWechatTestRSAKey(t *testing.T) (*rsa.PrivateKey, string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))
	return key, privPEM, pubPEM
}

func verifyWechatAPIRequestAuth(t *testing.T, auth, method, path string, body []byte, pub *rsa.PublicKey) map[string]string {
	t.Helper()
	const prefix = "WECHATPAY2-SHA256-RSA2048 "
	if !strings.HasPrefix(auth, prefix) {
		t.Fatalf("unexpected Authorization scheme: %q", auth)
	}
	fields := map[string]string{}
	for _, part := range strings.Split(strings.TrimPrefix(auth, prefix), ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			t.Fatalf("malformed Authorization field %q", part)
		}
		fields[kv[0]] = strings.Trim(kv[1], "\"")
	}
	signStr := method + "\n" + path + "\n" + fields["timestamp"] + "\n" + fields["nonce_str"] + "\n" + string(body) + "\n"
	hashed := sha256.Sum256([]byte(signStr))
	sig, err := base64.StdEncoding.DecodeString(fields["signature"])
	if err != nil || rsa.VerifyPKCS1v15(pub, crypto.SHA256, hashed[:], sig) != nil {
		t.Fatalf("gateway request signature verification failed (err=%v)", err)
	}
	return fields
}

func buildWechatCallbackForTest(t *testing.T, platformKey *rsa.PrivateKey, apiV3Key, eventType, associatedData string, resource map[string]any) (map[string]string, []byte) {
	t.Helper()
	resourceJSON, err := json.Marshal(resource)
	if err != nil {
		t.Fatalf("marshal resource: %v", err)
	}
	block, err := aes.NewCipher([]byte(apiV3Key))
	if err != nil {
		t.Fatalf("aes cipher: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("gcm: %v", err)
	}
	nonce := []byte("1234567890ab")
	ciphertext := gcm.Seal(nil, nonce, resourceJSON, []byte(associatedData))
	envelope := map[string]any{
		"id": "notify-test", "event_type": eventType, "resource_type": "encrypt-resource",
		"resource": map[string]any{
			"algorithm": "AEAD_AES_256_GCM", "ciphertext": base64.StdEncoding.EncodeToString(ciphertext),
			"nonce": string(nonce), "associated_data": associatedData,
		},
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	headerNonce := "header-nonce"
	signStr := ts + "\n" + headerNonce + "\n" + string(body) + "\n"
	h := sha256.Sum256([]byte(signStr))
	sig, err := rsa.SignPKCS1v15(rand.Reader, platformKey, crypto.SHA256, h[:])
	if err != nil {
		t.Fatalf("sign callback: %v", err)
	}
	return map[string]string{
		"Wechatpay-Timestamp": ts,
		"Wechatpay-Nonce":     headerNonce,
		"Wechatpay-Signature": base64.StdEncoding.EncodeToString(sig),
	}, body
}

func postWechatCallback(env *apiEnv, path string, headers map[string]string, body []byte) (int, []byte) {
	req, err := http.NewRequest(http.MethodPost, env.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func expectWechatCallback(t *testing.T, status int, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("wechat callback status=%d want=%d body=%s", status, wantStatus, body)
	}
	var m struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &m); err != nil || m.Code != wantCode {
		t.Fatalf("wechat callback body code=%q want=%q raw=%s err=%v", m.Code, wantCode, body, err)
	}
}

func useWechatTestEnv(t *testing.T, env *apiEnv, apiBase, publicBase string) {
	t.Helper()
	cipher, err := service.NewWebhookCipher(strings.Repeat("0123456789abcdef", 4))
	if err != nil {
		t.Fatalf("NewWebhookCipher: %v", err)
	}
	svc := service.New(env.st, []provider.Provider{&provider.Mock{Enabled: true, PublicBaseURL: env.cfg.PublicBaseURL}}, service.Options{
		MinAmountFen: 1, MaxAmountFen: 100000000, DefaultTTL: 15 * time.Minute, MockPayEnabled: true,
		WebhookCipher: cipher, WebhookMaxAttempts: 3, WebhookLease: 20 * time.Millisecond,
		WebhookDeliveryTimeout: 2 * time.Second, WebhookBackoff: func(int) time.Duration { return 5 * time.Millisecond },
		PublicBaseURL: publicBase, WechatAPIBase: apiBase,
	})
	ts := httptest.NewServer(api.New(env.cfg, svc))
	t.Cleanup(ts.Close)
	env.base = ts.URL
	env.svc = svc
}

func TestWechatChannelConfigOrdersRefundsAndCallbacks(t *testing.T) {
	env := newAPIEnv(t)
	merchantKey, merchantPrivPEM, _ := genWechatTestRSAKey(t)
	platformKey, _, platformPubPEM := genWechatTestRSAKey(t)
	const (
		wxAppID  = "wxapp_test_001"
		wxMchID  = "1900000001"
		wxSerial = "SERIAL123"
		apiV3Key = "0123456789abcdef0123456789abcdef"
		appID    = "wechat_app"
	)
	gateway := &wechatGateway{h5URL: "https://pay.example.test/h5/order"}
	srv := httptest.NewServer(gateway)
	defer srv.Close()
	useWechatTestEnv(t, env, srv.URL, "https://pay.example.test")

	status, body := env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": appID, "name": "WeChat App"})
	if status != http.StatusCreated {
		t.Fatalf("create app status=%d body=%s", status, body)
	}
	status, body = env.do(t, "POST", "/v1/admin/apps/"+appID+"/keys", adminHeaders(), nil)
	if status != http.StatusCreated {
		t.Fatalf("issue key status=%d body=%s", status, body)
	}
	key := decode[keyResp](t, body)
	auth := bearer(key.APIKey)
	channelPath := "/v1/admin/apps/" + appID + "/channels/wechat"
	channelCfg := map[string]any{
		"app_id": wxAppID, "mch_id": wxMchID, "serial_no": wxSerial, "api_v3_key": apiV3Key,
		"private_key_pem": merchantPrivPEM, "platform_public_key_pem": platformPubPEM,
	}
	orderReq := map[string]any{
		"out_trade_no": "wx-order-1", "account_ref": "acct_wx", "provider": "wechat",
		"amount_fen": 500, "currency": "CNY", "description": "充值", "expires_in_seconds": 900,
	}
	// 未配置渠道：provider 已知但没有可用配置 → 503 provider_unavailable，且不落单。
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, orderReq)
	expectError(t, status, body, http.StatusServiceUnavailable, "provider_unavailable")
	status, body = env.do(t, "GET", "/v1/payment-orders?out_trade_no=wx-order-1", auth, nil)
	expectError(t, status, body, http.StatusNotFound, "order_not_found")

	// 空渠道列表、配置鉴权/URL/未知 app/非法配置/未知 provider
	status, body = env.do(t, "GET", "/v1/admin/apps/"+appID+"/channels", adminHeaders(), nil)
	if status != http.StatusOK || decode[channelListResp](t, body).Channels == nil || len(decode[channelListResp](t, body).Channels) != 0 {
		t.Fatalf("empty channels list status=%d body=%s", status, body)
	}
	status, body = env.do(t, "PUT", channelPath, nil, channelCfg)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "PUT", "/v1/admin/apps/missing_app/channels/wechat", adminHeaders(), channelCfg)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	status, body = env.do(t, "PUT", "/v1/admin/apps/"+appID+"/channels/alipay", adminHeaders(), channelCfg)
	expectError(t, status, body, http.StatusBadRequest, "invalid_provider")
	badCfg := map[string]any{
		"app_id": wxAppID, "mch_id": wxMchID, "serial_no": wxSerial, "api_v3_key": apiV3Key,
		"private_key_pem": "not-a-private-key", "platform_public_key_pem": platformPubPEM,
	}
	status, body = env.do(t, "PUT", channelPath, adminHeaders(), badCfg)
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	if strings.Contains(string(body), "not-a-private-key") {
		t.Fatalf("invalid config response echoed secret input: %s", body)
	}

	// 配置有效微信渠道：响应/列表/DB 密文均不得出现密钥。
	status, body = env.do(t, "PUT", channelPath, adminHeaders(), channelCfg)
	if status != http.StatusOK {
		t.Fatalf("put channel status=%d body=%s", status, body)
	}
	meta := decode[channelMetaResp](t, body)
	if meta.AppID != appID || meta.Provider != "wechat" || meta.ChannelAppID != wxAppID || meta.MchID != wxMchID || meta.SerialNo != wxSerial || !meta.Enabled || meta.CreatedAt.IsZero() || meta.UpdatedAt.IsZero() {
		t.Fatalf("unexpected channel metadata: %+v", meta)
	}
	for _, secret := range []string{apiV3Key, merchantPrivPEM, platformPubPEM, "PRIVATE KEY"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("channel response leaked secret material: %s", body)
		}
	}
	if strings.Contains(string(body), "private_key_pem") || strings.Contains(string(body), "api_v3_key") || strings.Contains(string(body), "config_ciphertext") {
		t.Fatalf("channel response contains secret field names: %s", body)
	}
	status, body = env.do(t, "GET", "/v1/admin/apps/"+appID+"/channels", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("list channels status=%d body=%s", status, body)
	}
	listed := decode[channelListResp](t, body)
	if len(listed.Channels) != 1 || listed.Channels[0].Provider != "wechat" || listed.Channels[0].ChannelAppID != wxAppID || !listed.Channels[0].Enabled {
		t.Fatalf("unexpected channels list: %+v", listed)
	}
	if strings.Contains(string(body), apiV3Key) || strings.Contains(string(body), "PRIVATE KEY") {
		t.Fatalf("channels list leaked secrets: %s", body)
	}
	var configCiphertext string
	if err := env.st.Pool().QueryRow(dbCtx(t), `SELECT config_ciphertext FROM app_channel_configs WHERE app_id=$1 AND provider=$2`, appID, "wechat").Scan(&configCiphertext); err != nil {
		t.Fatalf("read stored channel ciphertext: %v", err)
	}
	if configCiphertext == "" || strings.Contains(configCiphertext, apiV3Key) || strings.Contains(configCiphertext, "PRIVATE KEY") {
		t.Fatalf("stored channel config must be encrypted")
	}

	// 使用微信渠道创建订单：上游 H5 请求签名/字段正确；幂等重放不重复请求上游。
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, orderReq)
	if status != http.StatusCreated {
		t.Fatalf("create wechat order status=%d body=%s", status, body)
	}
	o1 := decode[orderResp](t, body)
	if !strings.HasPrefix(o1.ID, "pay_") || o1.Provider != "wechat" || o1.Status != "pending" || o1.PayURL != gateway.h5URL || o1.AmountFen != 500 || o1.Currency != "CNY" {
		t.Fatalf("unexpected wechat order: %+v", o1)
	}
	payReqs := gateway.snapshotPay()
	if len(payReqs) != 1 {
		t.Fatalf("gateway pay requests=%d, want 1", len(payReqs))
	}
	if fields := verifyWechatAPIRequestAuth(t, payReqs[0].auth, http.MethodPost, payReqs[0].path, payReqs[0].body, &merchantKey.PublicKey); fields["mchid"] != wxMchID || fields["serial_no"] != wxSerial {
		t.Fatalf("unexpected gateway auth fields: %+v", fields)
	}
	var payBody map[string]any
	if err := json.Unmarshal(payReqs[0].body, &payBody); err != nil {
		t.Fatalf("parse gateway pay body: %v", err)
	}
	if payBody["appid"] != wxAppID || payBody["mchid"] != wxMchID || payBody["out_trade_no"] != o1.ID || payBody["description"] != "充值" || payBody["notify_url"] != "https://pay.example.test/v1/callbacks/wechat/"+appID+"/payment" {
		t.Fatalf("unexpected gateway pay body: %s", payReqs[0].body)
	}
	if payBody["time_expire"] == nil || payBody["time_expire"] == "" {
		t.Fatalf("gateway pay body missing time_expire: %s", payReqs[0].body)
	}
	payAmt, _ := payBody["amount"].(map[string]any)
	if payAmt["total"] != float64(500) || payAmt["currency"] != "CNY" {
		t.Fatalf("unexpected gateway pay amount: %#v", payBody["amount"])
	}
	scene, _ := payBody["scene_info"].(map[string]any)
	if scene["payer_client_ip"] != "127.0.0.1" {
		t.Fatalf("unexpected payer_client_ip: %#v", scene)
	}
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, orderReq)
	if status != http.StatusOK || decode[orderResp](t, body).ID != o1.ID || len(gateway.snapshotPay()) != 1 {
		t.Fatalf("idempotent wechat order replay status=%d body=%s payReqs=%d", status, body, len(gateway.snapshotPay()))
	}

	// 支付回调：成功入账 + 重放幂等。
	payResource := func(orderID, txnID, appid string, total int64) map[string]any {
		return map[string]any{"appid": appid, "mchid": wxMchID, "out_trade_no": orderID, "transaction_id": txnID, "trade_state": "SUCCESS", "amount": map[string]any{"total": total, "currency": "CNY"}}
	}
	cbHeaders, cbBody := buildWechatCallbackForTest(t, platformKey, apiV3Key, "TRANSACTION.SUCCESS", "transaction", payResource(o1.ID, "WXTX001", wxAppID, 500))
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, map[string]any{"out_trade_no": "wx-order-2", "provider": "wechat", "amount_fen": 500})
	if status != http.StatusCreated {
		t.Fatalf("create order2 status=%d body=%s", status, body)
	}
	o2 := decode[orderResp](t, body)

	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", cbHeaders, cbBody)
	expectWechatCallback(t, status, body, http.StatusOK, "SUCCESS")
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get paid order status=%d body=%s", status, body)
	}
	paid := decode[orderResp](t, body)
	if paid.Status != "paid" || paid.ProviderTradeNo != "WXTX001" || paid.PaidAt == nil {
		t.Fatalf("unexpected paid order: %+v", paid)
	}
	firstPaidAt := *paid.PaidAt
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", cbHeaders, cbBody)
	expectWechatCallback(t, status, body, http.StatusOK, "SUCCESS")
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get order after duplicate callback status=%d body=%s", status, body)
	}
	if paid2 := decode[orderResp](t, body); paid2.PaidAt == nil || !paid2.PaidAt.Equal(firstPaidAt) || paid2.ProviderTradeNo != "WXTX001" {
		t.Fatalf("duplicate callback changed paid order: %+v vs %v", paid2, firstPaidAt)
	}

	// 篡改/验签失败/金额不符/商户不符：拒绝且不改变订单。
	badBody := append([]byte(nil), cbBody...)
	badBody[len(badBody)-1] ^= 1
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", cbHeaders, badBody)
	expectWechatCallback(t, status, body, http.StatusBadRequest, "FAIL")
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", map[string]string{"Wechatpay-Timestamp": cbHeaders["Wechatpay-Timestamp"]}, cbBody)
	expectWechatCallback(t, status, body, http.StatusBadRequest, "FAIL")
	wrongAmtHeaders, wrongAmtBody := buildWechatCallbackForTest(t, platformKey, apiV3Key, "TRANSACTION.SUCCESS", "transaction", payResource(o2.ID, "WXTX002", wxAppID, 501))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", wrongAmtHeaders, wrongAmtBody)
	expectWechatCallback(t, status, body, http.StatusBadRequest, "FAIL")
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o2.ID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get order2 after amount mismatch status=%d body=%s", status, body)
	}
	if got := decode[orderResp](t, body); got.Status != "pending" || got.ProviderTradeNo != "" {
		t.Fatalf("amount-mismatch callback changed order2: %+v", got)
	}
	wrongAppHeaders, wrongAppBody := buildWechatCallbackForTest(t, platformKey, apiV3Key, "TRANSACTION.SUCCESS", "transaction", payResource(o2.ID, "WXTX002", "wxother", 500))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", wrongAppHeaders, wrongAppBody)
	expectWechatCallback(t, status, body, http.StatusBadRequest, "FAIL")
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/missing_app/payment", cbHeaders, cbBody)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("callback for unknown channel app status=%d body=%s, want 503", status, body)
	}
	// 正确回调确认 o2，用于后续退款失败场景。
	goodO2Headers, goodO2Body := buildWechatCallbackForTest(t, platformKey, apiV3Key, "TRANSACTION.SUCCESS", "transaction", payResource(o2.ID, "WXTX002", wxAppID, 500))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", goodO2Headers, goodO2Body)
	expectWechatCallback(t, status, body, http.StatusOK, "SUCCESS")

	// 退款：微信同步返回 PROCESSING，异步 SUCCESS 回调结算一次。
	gateway.setNextRefundStatus("PROCESSING")
	status, body = env.do(t, "POST", "/v1/refunds", auth, map[string]any{"order_id": o1.ID, "app_refund_no": "wx-rf-1", "amount_fen": 200, "reason": "部分退款"})
	if status != http.StatusCreated {
		t.Fatalf("create wechat refund status=%d body=%s", status, body)
	}
	rf1 := decode[refundResp](t, body)
	if !strings.HasPrefix(rf1.ID, "rf_") || rf1.Status != "processing" || rf1.AmountFen != 200 {
		t.Fatalf("unexpected processing refund: %+v", rf1)
	}
	refundReqs := gateway.snapshotRefund()
	if len(refundReqs) != 1 {
		t.Fatalf("gateway refund requests=%d, want 1", len(refundReqs))
	}
	verifyWechatAPIRequestAuth(t, refundReqs[0].auth, http.MethodPost, refundReqs[0].path, refundReqs[0].body, &merchantKey.PublicKey)
	var refundBody map[string]any
	if err := json.Unmarshal(refundReqs[0].body, &refundBody); err != nil {
		t.Fatalf("parse gateway refund body: %v", err)
	}
	if refundBody["out_trade_no"] != o1.ID || refundBody["out_refund_no"] != rf1.ID || refundBody["reason"] != "部分退款" || refundBody["notify_url"] != "https://pay.example.test/v1/callbacks/wechat/"+appID+"/refund" {
		t.Fatalf("unexpected gateway refund body: %s", refundReqs[0].body)
	}
	refAmt, _ := refundBody["amount"].(map[string]any)
	if refAmt["refund"] != float64(200) || refAmt["total"] != float64(500) || refAmt["currency"] != "CNY" {
		t.Fatalf("unexpected gateway refund amount: %#v", refundBody["amount"])
	}
	refundResource := func(orderID, refundID, refundStatus, wxRefundID string, total, refund int64) map[string]any {
		return map[string]any{"mchid": wxMchID, "out_trade_no": orderID, "out_refund_no": refundID, "refund_id": wxRefundID, "refund_status": refundStatus, "amount": map[string]any{"total": total, "refund": refund, "currency": "CNY"}}
	}
	rfHeaders, rfBody := buildWechatCallbackForTest(t, platformKey, apiV3Key, "REFUND.SUCCESS", "refund", refundResource(o1.ID, rf1.ID, "SUCCESS", "WXREF001", 500, 200))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/refund", rfHeaders, rfBody)
	expectWechatCallback(t, status, body, http.StatusOK, "SUCCESS")
	status, body = env.do(t, "GET", "/v1/refunds/"+rf1.ID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get refund after callback status=%d body=%s", status, body)
	}
	settledRefund := decode[refundResp](t, body)
	if settledRefund.Status != "success" || settledRefund.ProviderRefundNo != "WXREF001" || settledRefund.FinishedAt == nil {
		t.Fatalf("unexpected settled refund: %+v", settledRefund)
	}
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/refund", rfHeaders, rfBody)
	expectWechatCallback(t, status, body, http.StatusOK, "SUCCESS")
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o1.ID, auth, nil)
	if status != http.StatusOK || decode[orderResp](t, body).RefundedFen != 200 {
		t.Fatalf("order refunded_fen after duplicate refund callback status=%d body=%s", status, body)
	}

	// 退款失败（CLOSED）：refund.failed，订单 refunded_fen 不变。
	gateway.setNextRefundStatus("PROCESSING")
	status, body = env.do(t, "POST", "/v1/refunds", auth, map[string]any{"order_id": o2.ID, "app_refund_no": "wx-rf-2", "amount_fen": 300, "reason": "fail test"})
	if status != http.StatusCreated {
		t.Fatalf("create second refund status=%d body=%s", status, body)
	}
	rf2 := decode[refundResp](t, body)
	if rf2.Status != "processing" {
		t.Fatalf("second refund status=%q, want processing", rf2.Status)
	}
	failHeaders, failBody := buildWechatCallbackForTest(t, platformKey, apiV3Key, "REFUND.CLOSED", "refund", refundResource(o2.ID, rf2.ID, "CLOSED", "WXREF002", 500, 300))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/refund", failHeaders, failBody)
	expectWechatCallback(t, status, body, http.StatusOK, "SUCCESS")
	status, body = env.do(t, "GET", "/v1/refunds/"+rf2.ID, auth, nil)
	if status != http.StatusOK {
		t.Fatalf("get failed refund status=%d body=%s", status, body)
	}
	failedRefund := decode[refundResp](t, body)
	if failedRefund.Status != "failed" || !strings.Contains(failedRefund.FailureReason, "CLOSED") {
		t.Fatalf("unexpected failed refund: %+v", failedRefund)
	}
	status, body = env.do(t, "GET", "/v1/payment-orders/"+o2.ID, auth, nil)
	if status != http.StatusOK || decode[orderResp](t, body).RefundedFen != 0 {
		t.Fatalf("failed refund must not change refunded_fen: status=%d body=%s", status, body)
	}

	// 删除渠道：幂等 204；删除后新订单 503 provider_unavailable；未知 app 404；未知 provider 400。
	status, body = env.do(t, "DELETE", channelPath, nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "DELETE", channelPath, adminHeaders(), nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete channel status=%d body=%s", status, body)
	}
	status, body = env.do(t, "DELETE", channelPath, adminHeaders(), nil)
	if status != http.StatusNoContent {
		t.Fatalf("repeat delete channel status=%d body=%s", status, body)
	}
	status, body = env.do(t, "DELETE", "/v1/admin/apps/missing_app/channels/wechat", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	status, body = env.do(t, "DELETE", "/v1/admin/apps/"+appID+"/channels/alipay", adminHeaders(), nil)
	expectError(t, status, body, http.StatusBadRequest, "invalid_provider")
	status, body = env.do(t, "GET", "/v1/admin/apps/"+appID+"/channels", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("list channels after delete status=%d body=%s", status, body)
	}
	if after := decode[channelListResp](t, body); len(after.Channels) != 0 {
		t.Fatalf("channels after delete = %+v, want empty", after.Channels)
	}
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, map[string]any{"out_trade_no": "wx-order-after-delete", "provider": "wechat", "amount_fen": 100})
	expectError(t, status, body, http.StatusServiceUnavailable, "provider_unavailable")

}
