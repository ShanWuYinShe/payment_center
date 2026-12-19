package provider

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

func alipayTestSignContent(params url.Values, excludeSignType bool) string {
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

func signAlipayFormForTest(t *testing.T, key *rsa.PrivateKey, params url.Values, excludeSignType bool) {
	t.Helper()
	hashed := sha256.Sum256([]byte(alipayTestSignContent(params, excludeSignType)))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hashed[:])
	if err != nil {
		t.Fatalf("sign alipay form: %v", err)
	}
	params.Set("sign", base64.StdEncoding.EncodeToString(sig))
}

func verifyAlipayFormForTest(t *testing.T, params url.Values, excludeSignType bool, pub *rsa.PublicKey) {
	t.Helper()
	sig, err := base64.StdEncoding.DecodeString(params.Get("sign"))
	if err != nil {
		t.Fatalf("decode alipay sign: %v", err)
	}
	hashed := sha256.Sum256([]byte(alipayTestSignContent(params, excludeSignType)))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, hashed[:], sig); err != nil {
		t.Fatalf("verify alipay form signature: %v", err)
	}
}

func signedAlipayRefundBodyForTest(t *testing.T, key *rsa.PrivateKey, node string) string {
	t.Helper()
	hashed := sha256.Sum256([]byte(node))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hashed[:])
	if err != nil {
		t.Fatalf("sign alipay refund response node: %v", err)
	}
	return "{\"alipay_trade_refund_response\":" + node + ",\"sign\":\"" + base64.StdEncoding.EncodeToString(sig) + "\"}"
}

type alipayGatewayMock struct {
	mu       sync.Mutex
	captured []url.Values
	status   int
	body     string
}

func (g *alipayGatewayMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	g.mu.Lock()
	g.captured = append(g.captured, r.PostForm)
	status, body := g.status, g.body
	g.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (g *alipayGatewayMock) setResponse(status int, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status = status
	g.body = body
}

func (g *alipayGatewayMock) snapshot() []url.Values {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]url.Values, len(g.captured))
	for i, v := range g.captured {
		out[i] = v
	}
	return out
}

func TestAlipayWapCreateURLAndRefund(t *testing.T) {
	merchantKey, merchantPrivPEM, _ := genTestRSAKey(t)
	platformKey, _, platformPubPEM := genTestRSAKey(t)
	gatewayMock := &alipayGatewayMock{}
	const refundOKNode = "{\"code\":\"10000\",\"msg\":\"Success\",\"fund_change\":\"Y\",\"trade_no\":\"ALIREF001\",\"out_request_no\":\"rf_order1\"}"
	gatewayMock.setResponse(http.StatusOK, signedAlipayRefundBodyForTest(t, platformKey, refundOKNode))
	gateway := httptest.NewServer(gatewayMock)
	defer gateway.Close()
	p, err := NewAlipay(AlipayConfig{
		AppID: "ali_app_001", PrivateKeyPEM: merchantPrivPEM, PublicKeyPEM: platformPubPEM,
		NotifyURL: "https://pay.example.test/v1/callbacks/alipay/demo/notify", Gateway: gateway.URL,
	})
	if err != nil {
		t.Fatalf("NewAlipay: %v", err)
	}
	if p.Name() != domain.ProviderAlipay {
		t.Fatalf("Name() = %q", p.Name())
	}
	expires := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	res, err := p.CreatePayment(context.Background(), ChargeRequest{
		OrderID: "pay_order1", AmountFen: 500, Description: "充值", ExpiresAt: expires, PayerIP: "203.0.113.9",
	})
	if err != nil || res == nil || res.PayURL == "" {
		t.Fatalf("CreatePayment result=%+v err=%v", res, err)
	}
	u, err := url.Parse(res.PayURL)
	if err != nil {
		t.Fatalf("parse pay URL: %v", err)
	}
	if u.Scheme != "http" || u.Host != gateway.Listener.Addr().String() {
		t.Fatalf("unexpected pay URL base: %s", res.PayURL)
	}
	params := u.Query()
	if params.Get("app_id") != "ali_app_001" || params.Get("method") != "alipay.trade.wap.pay" || params.Get("charset") != "utf-8" || params.Get("sign_type") != "RSA2" || params.Get("version") != "1.0" {
		t.Fatalf("unexpected WAP params: %v", params)
	}
	if params.Get("notify_url") != "https://pay.example.test/v1/callbacks/alipay/demo/notify" || params.Get("timestamp") == "" || params.Get("sign") == "" {
		t.Fatalf("WAP params missing notify_url/timestamp/sign: %v", params)
	}
	verifyAlipayFormForTest(t, params, false, &merchantKey.PublicKey)
	var biz map[string]any
	if err := json.Unmarshal([]byte(params.Get("biz_content")), &biz); err != nil {
		t.Fatalf("parse biz_content: %v", err)
	}
	if biz["out_trade_no"] != "pay_order1" || biz["total_amount"] != "5.00" || biz["subject"] != "充值" || biz["product_code"] != "QUICK_WAP_WAY" {
		t.Fatalf("unexpected WAP biz_content: %s", params.Get("biz_content"))
	}
	if biz["time_expire"] != "2026-12-18 20:00:00" {
		t.Fatalf("time_expire = %v, want 2026-12-18 20:00:00", biz["time_expire"])
	}
	// 空描述默认 subject，零过期时间不带 time_expire
	res2, err := p.CreatePayment(context.Background(), ChargeRequest{OrderID: "pay_order2", AmountFen: 100})
	if err != nil {
		t.Fatalf("CreatePayment default: %v", err)
	}
	u2, _ := url.Parse(res2.PayURL)
	var biz2 map[string]any
	_ = json.Unmarshal([]byte(u2.Query().Get("biz_content")), &biz2)
	if biz2["subject"] != "支付订单" || biz2["total_amount"] != "1.00" || biz2["time_expire"] != nil {
		t.Fatalf("unexpected default biz_content: %v", biz2)
	}

	refundRes, err := p.Refund(context.Background(), RefundRequest{OrderID: "pay_order1", RefundID: "rf_order1", AmountFen: 200, Reason: "部分退款"})
	if err != nil || refundRes == nil || refundRes.Status != domain.RefundSuccess || refundRes.ProviderRefundNo != "ALIREF001" {
		t.Fatalf("Refund result=%+v err=%v", refundRes, err)
	}
	captured := gatewayMock.snapshot()
	if len(captured) != 1 {
		t.Fatalf("gateway captured=%d, want 1", len(captured))
	}
	form := captured[0]
	if form.Get("app_id") != "ali_app_001" || form.Get("method") != "alipay.trade.refund" || form.Get("sign_type") != "RSA2" || form.Get("timestamp") == "" || form.Get("sign") == "" {
		t.Fatalf("unexpected refund form: %v", form)
	}
	verifyAlipayFormForTest(t, form, false, &merchantKey.PublicKey)
	var rBiz map[string]any
	if err := json.Unmarshal([]byte(form.Get("biz_content")), &rBiz); err != nil {
		t.Fatalf("parse refund biz_content: %v", err)
	}
	if rBiz["out_trade_no"] != "pay_order1" || rBiz["refund_amount"] != "2.00" || rBiz["out_request_no"] != "rf_order1" || rBiz["refund_reason"] != "部分退款" {
		t.Fatalf("unexpected refund biz_content: %v", rBiz)
	}

	// 渠道业务失败 code != 10000 → failed（不返回 transport error）
	gatewayMock.setResponse(http.StatusOK, signedAlipayRefundBodyForTest(t, platformKey, "{\"code\":\"40004\",\"msg\":\"Business Failed\",\"sub_code\":\"ACQ.REFUND_AMT_NOT_EQUAL_TOTAL\",\"sub_msg\":\"退款金额超限\"}"))
	failed, err := p.Refund(context.Background(), RefundRequest{OrderID: "pay_order1", RefundID: "rf_order2", AmountFen: 500})
	if err != nil || failed == nil || failed.Status != domain.RefundFailed || !strings.Contains(failed.FailureReason, "40004") || !strings.Contains(failed.FailureReason, "退款金额超限") {
		t.Fatalf("failed refund result=%+v err=%v", failed, err)
	}
	// fund_change=N 表示同请求幂等已退，仍按成功处理
	gatewayMock.setResponse(http.StatusOK, signedAlipayRefundBodyForTest(t, platformKey, "{\"code\":\"10000\",\"msg\":\"Success\",\"fund_change\":\"N\",\"trade_no\":\"ALITRADE001\"}"))
	idem, err := p.Refund(context.Background(), RefundRequest{OrderID: "pay_order1", RefundID: "rf_order1", AmountFen: 200})
	if err != nil || idem == nil || idem.Status != domain.RefundSuccess || idem.ProviderRefundNo != "ALITRADE001" {
		t.Fatalf("idempotent refund result=%+v err=%v", idem, err)
	}
	// 网关非 2xx 映射为 failed + 错误摘要
	gatewayMock.setResponse(http.StatusBadGateway, "upstream gateway unavailable")
	httpFailed, err := p.Refund(context.Background(), RefundRequest{OrderID: "pay_order1", RefundID: "rf_order1", AmountFen: 200})
	if err != nil || httpFailed == nil || httpFailed.Status != domain.RefundFailed || !strings.Contains(httpFailed.FailureReason, "HTTP 502") {
		t.Fatalf("http failed refund result=%+v err=%v", httpFailed, err)
	}

	// 响应签名基于原始节点字节：保留空白/字段顺序也必须验签通过。
	spacedNode := "{ \"code\" : \"10000\", \"msg\": \"Success\", \"fund_change\": \"Y\", \"trade_no\": \"ALIREF002\" }"
	gatewayMock.setResponse(http.StatusOK, signedAlipayRefundBodyForTest(t, platformKey, spacedNode))
	spaced, err := p.Refund(context.Background(), RefundRequest{OrderID: "pay_order1", RefundID: "rf_order1", AmountFen: 200})
	if err != nil || spaced == nil || spaced.Status != domain.RefundSuccess || spaced.ProviderRefundNo != "ALIREF002" {
		t.Fatalf("raw-node signature verification failed for spaced node: result=%+v err=%v", spaced, err)
	}

	// 缺签名、缺响应节点、签名被篡改（原始节点字节变化）都必须按失败处理，不得返回成功结果。
	missingSignBody := "{\"alipay_trade_refund_response\":" + refundOKNode + "}"
	gatewayMock.setResponse(http.StatusOK, missingSignBody)
	if res, err := p.Refund(context.Background(), RefundRequest{OrderID: "pay_order1", RefundID: "rf_order1", AmountFen: 200}); err == nil || res != nil || !strings.Contains(err.Error(), "missing sign") {
		t.Fatalf("missing sign response should error, result=%+v err=%v", res, err)
	}
	gatewayMock.setResponse(http.StatusOK, "{\"sign\":\"AAAA\"}")
	if res, err := p.Refund(context.Background(), RefundRequest{OrderID: "pay_order1", RefundID: "rf_order1", AmountFen: 200}); err == nil || res != nil || !strings.Contains(err.Error(), "missing alipay_trade_refund_response") {
		t.Fatalf("missing response node should error, result=%+v err=%v", res, err)
	}
	signedValid := signedAlipayRefundBodyForTest(t, platformKey, refundOKNode)
	tamperedBody := strings.Replace(signedValid, "ALIREF001", "ALIREF999", 1)
	if tamperedBody == signedValid {
		t.Fatal("test setup: tampered response body unchanged")
	}
	gatewayMock.setResponse(http.StatusOK, tamperedBody)
	if res, err := p.Refund(context.Background(), RefundRequest{OrderID: "pay_order1", RefundID: "rf_order1", AmountFen: 200}); err == nil || res != nil || !strings.Contains(err.Error(), "signature invalid") {
		t.Fatalf("tampered response signature should error, result=%+v err=%v", res, err)
	}
}

func TestAlipayVerifyNotify(t *testing.T) {
	platformKey, _, platformPubPEM := genTestRSAKey(t)
	_, merchantPrivPEM, _ := genTestRSAKey(t)
	p, err := NewAlipay(AlipayConfig{
		AppID: "ali_app_001", PrivateKeyPEM: merchantPrivPEM, PublicKeyPEM: platformPubPEM,
		NotifyURL: "https://pay.example.test/v1/callbacks/alipay/demo/notify",
	})
	if err != nil {
		t.Fatalf("NewAlipay: %v", err)
	}
	payForm := url.Values{
		"app_id": {"ali_app_001"}, "out_trade_no": {"pay_order1"}, "trade_no": {"2026121822001"},
		"total_amount": {"5.00"}, "trade_status": {"TRADE_SUCCESS"}, "charset": {"utf-8"},
		"sign_type": {"RSA2"}, "timestamp": {"2026-12-18 20:00:00"},
	}
	signAlipayFormForTest(t, platformKey, payForm, true)
	n, err := p.VerifyNotify(payForm)
	if err != nil || n.AppID != "ali_app_001" || n.OutTradeNo != "pay_order1" || n.TradeNo != "2026121822001" || n.TotalAmount != "5.00" || n.TradeStatus != "TRADE_SUCCESS" {
		t.Fatalf("VerifyNotify result=%+v err=%v", n, err)
	}
	// 篡改金额 → 验签失败
	tampered := url.Values{}
	for k, v := range payForm {
		tampered[k] = append([]string(nil), v...)
	}
	tampered.Set("total_amount", "5.01")
	if _, err := p.VerifyNotify(tampered); !errors.Is(err, domain.ErrNotifyValidation) {
		t.Fatalf("tampered notify error=%v, want ErrNotifyValidation", err)
	}
	noSign := url.Values{"app_id": {"ali_app_001"}, "out_trade_no": {"pay_order1"}}
	if _, err := p.VerifyNotify(noSign); !errors.Is(err, domain.ErrNotifyValidation) {
		t.Fatalf("missing sign error=%v, want ErrNotifyValidation", err)
	}
	badSig := url.Values{"app_id": {"ali_app_001"}, "out_trade_no": {"pay_order1"}, "sign": {"not-base64!!"}}
	if _, err := p.VerifyNotify(badSig); !errors.Is(err, domain.ErrNotifyValidation) {
		t.Fatalf("bad sign encoding error=%v, want ErrNotifyValidation", err)
	}
	// 正确签名但 app_id 不属于本配置 → ErrMerchantMismatch
	wrongApp := url.Values{
		"app_id": {"ali_app_other"}, "out_trade_no": {"pay_order1"}, "trade_no": {"T1"}, "total_amount": {"5.00"},
		"trade_status": {"TRADE_SUCCESS"}, "sign_type": {"RSA2"},
	}
	signAlipayFormForTest(t, platformKey, wrongApp, true)
	if _, err := p.VerifyNotify(wrongApp); !errors.Is(err, domain.ErrMerchantMismatch) {
		t.Fatalf("wrong app_id error=%v, want ErrMerchantMismatch", err)
	}
	// 退款通知关键字段
	refundForm := url.Values{
		"app_id": {"ali_app_001"}, "out_trade_no": {"pay_order1"}, "trade_no": {"ALIREF001"},
		"out_biz_no": {"rf_order1"}, "out_request_no": {"rf_order1"}, "refund_fee": {"2.00"},
		"total_amount": {"5.00"}, "sign_type": {"RSA2"},
	}
	signAlipayFormForTest(t, platformKey, refundForm, true)
	rn, err := p.VerifyNotify(refundForm)
	if err != nil || rn.RefundFee != "2.00" || rn.OutBizNo != "rf_order1" || rn.OutRequestNo != "rf_order1" || rn.TradeNo != "ALIREF001" {
		t.Fatalf("refund VerifyNotify result=%+v err=%v", rn, err)
	}
}

func TestNewAlipayRejectsInvalidConfig(t *testing.T) {
	_, privPEM, pubPEM := genTestRSAKey(t)
	base := AlipayConfig{AppID: "ali_app_001", PrivateKeyPEM: privPEM, PublicKeyPEM: pubPEM, NotifyURL: "https://example.test/n"}
	p, err := NewAlipay(base)
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if p.cfg.Gateway != "https://openapi.alipay.com/gateway.do" {
		t.Fatalf("default gateway = %q", p.cfg.Gateway)
	}
	for name, mutate := range map[string]func(*AlipayConfig){
		"missing app_id":      func(c *AlipayConfig) { c.AppID = "" },
		"invalid private key": func(c *AlipayConfig) { c.PrivateKeyPEM = "not-a-key" },
		"invalid public key":  func(c *AlipayConfig) { c.PublicKeyPEM = "not-a-key" },
		"empty private key":   func(c *AlipayConfig) { c.PrivateKeyPEM = "" },
		"empty public key":    func(c *AlipayConfig) { c.PublicKeyPEM = "" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := base
			mutate(&bad)
			if _, err := NewAlipay(bad); err == nil {
				t.Fatalf("NewAlipay should reject %s", name)
			}
		})
	}
}

func TestParseYuanToFen(t *testing.T) {
	good := map[string]int64{"5": 500, "5.0": 500, "5.00": 500, "0.01": 1, "12.3": 1230, " 1.50 ": 150, "0": 0, "99.99": 9999}
	for in, want := range good {
		got, err := ParseYuanToFen(in)
		if err != nil || got != want {
			t.Fatalf("ParseYuanToFen(%q) = %d, %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-1", "1.234", "1.", ".5", "1,00", "abc", " 1. 0", "+1.00"} {
		if _, err := ParseYuanToFen(in); err == nil {
			t.Fatalf("ParseYuanToFen(%q) should fail", in)
		}
	}
}
