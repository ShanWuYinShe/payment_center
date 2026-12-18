package provider

import (
	"context"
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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

func genTestRSAKey(t *testing.T) (*rsa.PrivateKey, string, string) {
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

type capturedWechatRequest struct {
	path string
	auth string
	body []byte
}

func TestWechatH5CreateAndRefundSigning(t *testing.T) {
	merchantKey, merchantPrivPEM, _ := genTestRSAKey(t)
	_, _, platformPubPEM := genTestRSAKey(t)
	apiV3Key := "0123456789abcdef0123456789abcdef"
	var mu sync.Mutex
	var captured []capturedWechatRequest
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = append(captured, capturedWechatRequest{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v3/pay/transactions/h5":
			_, _ = w.Write([]byte(`{"h5_url":"https://pay.example.test/h5/order-1"}`))
		case "/v3/refund/domestic/refunds":
			_, _ = w.Write([]byte(`{"refund_id":"WXREF1","status":"PROCESSING"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gateway.Close()
	p, err := NewWechat(WechatConfig{
		AppID: "wxapp123", MchID: "1900000001", SerialNo: "SER123", APIV3Key: apiV3Key,
		PrivateKeyPEM: merchantPrivPEM, PlatformPublicKeyPEM: platformPubPEM,
		NotifyURL: "https://pay.example.test/v1/callbacks/wechat/demo/payment", RefundNotifyURL: "https://pay.example.test/v1/callbacks/wechat/demo/refund",
		APIBase: gateway.URL,
	})
	if err != nil {
		t.Fatalf("NewWechat: %v", err)
	}
	if p.Name() != domain.ProviderWechat {
		t.Fatalf("Name() = %q", p.Name())
	}
	expires := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	res, err := p.CreatePayment(context.Background(), ChargeRequest{
		OrderID: "pay_order1", AppID: "demo", AmountFen: 500, Currency: "CNY", Description: "充值",
		ExpiresAt: expires, PayerIP: "203.0.113.9",
	})
	if err != nil || res == nil || res.PayURL != "https://pay.example.test/h5/order-1" {
		t.Fatalf("CreatePayment result=%+v err=%v", res, err)
	}
	mu.Lock()
	if len(captured) != 1 {
		mu.Unlock()
		t.Fatalf("captured requests = %d, want 1", len(captured))
	}
	payReq := captured[0]
	mu.Unlock()
	if payReq.path != "/v3/pay/transactions/h5" {
		t.Fatalf("path = %q", payReq.path)
	}
	fields := verifyWechatAuth(t, payReq.auth, http.MethodPost, payReq.path, payReq.body, &merchantKey.PublicKey)
	if fields["mchid"] != "1900000001" || fields["serial_no"] != "SER123" || fields["timestamp"] == "" || fields["nonce_str"] == "" {
		t.Fatalf("unexpected Authorization fields: %+v", fields)
	}
	var payBody map[string]any
	if err := json.Unmarshal(payReq.body, &payBody); err != nil {
		t.Fatalf("parse pay body: %v", err)
	}
	if payBody["appid"] != "wxapp123" || payBody["mchid"] != "1900000001" || payBody["description"] != "充值" || payBody["out_trade_no"] != "pay_order1" || payBody["notify_url"] != "https://pay.example.test/v1/callbacks/wechat/demo/payment" {
		t.Fatalf("unexpected pay body: %s", payReq.body)
	}
	if payBody["time_expire"] != "2026-12-18T20:00:00+08:00" {
		t.Fatalf("time_expire = %v, want 2026-12-18T20:00:00+08:00", payBody["time_expire"])
	}
	amt, _ := payBody["amount"].(map[string]any)
	if amt["total"] != float64(500) || amt["currency"] != "CNY" {
		t.Fatalf("unexpected pay amount: %#v", payBody["amount"])
	}
	scene, _ := payBody["scene_info"].(map[string]any)
	if scene["payer_client_ip"] != "203.0.113.9" {
		t.Fatalf("unexpected payer_client_ip: %#v", scene)
	}
	h5, _ := scene["h5_info"].(map[string]any)
	if h5["type"] != "Wap" {
		t.Fatalf("unexpected h5_info: %#v", scene)
	}

	refundRes, err := p.Refund(context.Background(), RefundRequest{
		OrderID: "pay_order1", RefundID: "rf_order1_a", AppID: "demo", AmountFen: 200, OrderAmountFen: 500, Reason: "部分退款",
	})
	if err != nil || refundRes == nil || refundRes.Status != domain.RefundProcessing || refundRes.ProviderRefundNo != "WXREF1" {
		t.Fatalf("Refund result=%+v err=%v", refundRes, err)
	}
	mu.Lock()
	if len(captured) != 2 {
		mu.Unlock()
		t.Fatalf("captured requests = %d, want 2", len(captured))
	}
	refundReq := captured[1]
	mu.Unlock()
	verifyWechatAuth(t, refundReq.auth, http.MethodPost, refundReq.path, refundReq.body, &merchantKey.PublicKey)
	if refundReq.path != "/v3/refund/domestic/refunds" {
		t.Fatalf("refund path = %q", refundReq.path)
	}
	var refundBody map[string]any
	if err := json.Unmarshal(refundReq.body, &refundBody); err != nil {
		t.Fatalf("parse refund body: %v", err)
	}
	if refundBody["out_trade_no"] != "pay_order1" || refundBody["out_refund_no"] != "rf_order1_a" || refundBody["reason"] != "部分退款" || refundBody["notify_url"] != "https://pay.example.test/v1/callbacks/wechat/demo/refund" {
		t.Fatalf("unexpected refund body: %s", refundReq.body)
	}
	ramt, _ := refundBody["amount"].(map[string]any)
	if ramt["refund"] != float64(200) || ramt["total"] != float64(500) || ramt["currency"] != "CNY" {
		t.Fatalf("unexpected refund amount: %#v", refundBody["amount"])
	}
}

func TestWechatVerifyPaymentAndRefundNotify(t *testing.T) {
	platformKey, _, platformPubPEM := genTestRSAKey(t)
	_, merchantPEM, _ := genTestRSAKey(t)
	apiV3Key := "abcdefghijklmnopqrstuvwxyz012345"
	p, err := NewWechat(WechatConfig{
		AppID: "wxapp123", MchID: "1900000001", SerialNo: "SER123", APIV3Key: apiV3Key,
		PrivateKeyPEM: merchantPEM, PlatformPublicKeyPEM: platformPubPEM,
		NotifyURL: "https://example.test/notify", RefundNotifyURL: "https://example.test/refund",
	})
	if err != nil {
		t.Fatalf("NewWechat: %v", err)
	}
	payResource := map[string]any{
		"appid": "wxapp123", "mchid": "1900000001", "out_trade_no": "pay_order1",
		"transaction_id": "WXTX001", "trade_state": "SUCCESS", "amount": map[string]any{"total": 500, "currency": "CNY"},
	}
	headers, body := buildWechatNotifyForTest(t, platformKey, apiV3Key, "TRANSACTION.SUCCESS", "transaction", payResource)
	n, err := p.VerifyPaymentNotify(headers, body)
	if err != nil || n.AppID != "wxapp123" || n.MchID != "1900000001" || n.OutTradeNo != "pay_order1" || n.TransactionID != "WXTX001" || n.TradeState != "SUCCESS" || n.AmountFen != 500 {
		t.Fatalf("VerifyPaymentNotify result=%+v err=%v", n, err)
	}
	// 验签失败
	badHeaders := map[string]string{"Wechatpay-Timestamp": headers["Wechatpay-Timestamp"], "Wechatpay-Nonce": headers["Wechatpay-Nonce"], "Wechatpay-Signature": "AAAA"}
	if _, err := p.VerifyPaymentNotify(badHeaders, body); !errors.Is(err, domain.ErrNotifyValidation) {
		t.Fatalf("bad signature error = %v, want ErrNotifyValidation", err)
	}
	// 缺头部
	if _, err := p.VerifyPaymentNotify(map[string]string{}, body); !errors.Is(err, domain.ErrNotifyValidation) {
		t.Fatalf("missing headers error = %v, want ErrNotifyValidation", err)
	}
	// 报文篡改
	tampered := append([]byte(nil), body...)
	tampered[len(tampered)-1] ^= 1
	if _, err := p.VerifyPaymentNotify(headers, tampered); !errors.Is(err, domain.ErrNotifyValidation) {
		t.Fatalf("tampered body error = %v, want ErrNotifyValidation", err)
	}
	// 正确签名但 appid/mchid 与配置不符
	otherResource := map[string]any{"appid": "wxother", "mchid": "1900000001", "out_trade_no": "pay_order1", "transaction_id": "WXTX001", "trade_state": "SUCCESS", "amount": map[string]any{"total": 500}}
	otherHeaders, otherBody := buildWechatNotifyForTest(t, platformKey, apiV3Key, "TRANSACTION.SUCCESS", "transaction", otherResource)
	if _, err := p.VerifyPaymentNotify(otherHeaders, otherBody); !errors.Is(err, domain.ErrMerchantMismatch) {
		t.Fatalf("wrong appid error = %v, want ErrMerchantMismatch", err)
	}

	refundResource := map[string]any{
		"mchid": "1900000001", "out_trade_no": "pay_order1", "out_refund_no": "rf_order1_a", "refund_id": "WXREF1",
		"refund_status": "SUCCESS", "amount": map[string]any{"total": 500, "refund": 200},
	}
	rh, rb := buildWechatNotifyForTest(t, platformKey, apiV3Key, "REFUND.SUCCESS", "refund", refundResource)
	rn, err := p.VerifyRefundNotify(rh, rb)
	if err != nil || rn.MchID != "1900000001" || rn.OutTradeNo != "pay_order1" || rn.OutRefundNo != "rf_order1_a" || rn.RefundID != "WXREF1" || rn.RefundStatus != "SUCCESS" || rn.AmountTotalFen != 500 || rn.AmountRefundFen != 200 {
		t.Fatalf("VerifyRefundNotify result=%+v err=%v", rn, err)
	}
	badRefund := map[string]any{"mchid": "1900000002", "out_trade_no": "pay_order1", "out_refund_no": "rf_order1_a", "refund_id": "WXREF1", "refund_status": "SUCCESS", "amount": map[string]any{"total": 500, "refund": 200}}
	brh, brb := buildWechatNotifyForTest(t, platformKey, apiV3Key, "REFUND.SUCCESS", "refund", badRefund)
	if _, err := p.VerifyRefundNotify(brh, brb); !errors.Is(err, domain.ErrMerchantMismatch) {
		t.Fatalf("wrong refund mchid error = %v, want ErrMerchantMismatch", err)
	}
}

func TestNewWechatRejectsInvalidConfig(t *testing.T) {
	_, privPEM, pubPEM := genTestRSAKey(t)
	base := WechatConfig{AppID: "wxapp", MchID: "1900000001", SerialNo: "SER", APIV3Key: "0123456789abcdef0123456789abcdef", PrivateKeyPEM: privPEM, PlatformPublicKeyPEM: pubPEM, NotifyURL: "https://example.test/n", RefundNotifyURL: "https://example.test/r"}
	if _, err := NewWechat(base); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	bad := base
	bad.APIV3Key = "short"
	if _, err := NewWechat(bad); err == nil {
		t.Errorf("short api_v3_key should be rejected")
	}
	bad = base
	bad.PrivateKeyPEM = "not-a-key"
	if _, err := NewWechat(bad); err == nil {
		t.Errorf("invalid private key should be rejected")
	}
	bad = base
	bad.PlatformPublicKeyPEM = "not-a-key"
	if _, err := NewWechat(bad); err == nil {
		t.Errorf("invalid platform public key should be rejected")
	}
	bad = base
	bad.AppID = ""
	if _, err := NewWechat(bad); err == nil {
		t.Errorf("missing app id should be rejected")
	}
}

func verifyWechatAuth(t *testing.T, auth, method, path string, body []byte, pub *rsa.PublicKey) map[string]string {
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
		t.Fatalf("wechat merchant request signature verification failed (err=%v)", err)
	}
	return fields
}

func buildWechatNotifyForTest(t *testing.T, platformKey *rsa.PrivateKey, apiV3Key, eventType, associatedData string, resource map[string]any) (map[string]string, []byte) {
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
		t.Fatalf("sign notify: %v", err)
	}
	return map[string]string{
		"Wechatpay-Timestamp": ts,
		"Wechatpay-Nonce":     headerNonce,
		"Wechatpay-Signature": base64.StdEncoding.EncodeToString(sig),
	}, body
}
