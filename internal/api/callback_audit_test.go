package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/api"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
	"github.com/ShanWuYinShe/payment_center/internal/service"
	"github.com/ShanWuYinShe/payment_center/internal/store"
)

type callbackAuditItem struct {
	ID              int64           `json:"id"`
	AppID           string          `json:"app_id"`
	Provider        string          `json:"provider"`
	Kind            string          `json:"kind"`
	Outcome         string          `json:"outcome"`
	ErrorCode       string          `json:"error_code"`
	ErrorMessage    string          `json:"error_message"`
	OrderID         string          `json:"order_id"`
	ProviderTradeNo string          `json:"provider_trade_no"`
	RawBody         string          `json:"raw_body"`
	Headers         json.RawMessage `json:"headers"`
	CreatedAt       time.Time       `json:"created_at"`
}

type callbackAuditList struct {
	Notifications []callbackAuditItem `json:"notifications"`
	NextBeforeID  *int64              `json:"next_before_id"`
}

func newCombinedAuditEnv(t *testing.T, env *apiEnv, wechatBase, alipayGateway, publicBase string) {
	t.Helper()
	cipher, err := service.NewWebhookCipher(strings.Repeat("0123456789abcdef", 4))
	if err != nil {
		t.Fatalf("NewWebhookCipher: %v", err)
	}
	svc := service.New(env.st, []provider.Provider{&provider.Mock{Enabled: true, PublicBaseURL: env.cfg.PublicBaseURL}}, service.Options{
		MinAmountFen: 1, MaxAmountFen: 100000000, DefaultTTL: 15 * time.Minute, MockPayEnabled: true,
		WebhookCipher: cipher, WebhookMaxAttempts: 3, WebhookLease: 20 * time.Millisecond,
		WebhookDeliveryTimeout: 2 * time.Second, WebhookBackoff: func(int) time.Duration { return 5 * time.Millisecond },
		PublicBaseURL: publicBase, WechatAPIBase: wechatBase, AlipayGateway: alipayGateway,
	})
	ts := httptest.NewServer(api.New(env.cfg, svc))
	t.Cleanup(ts.Close)
	env.base = ts.URL
	env.svc = svc
}

func TestCallbackAuditForWechatAndAlipay(t *testing.T) {
	env := newAPIEnv(t)
	_, wMerchantPrivPEM, _ := genWechatTestRSAKey(t)
	wPlatformKey, _, wPlatformPubPEM := genWechatTestRSAKey(t)
	_, aMerchantPrivPEM, _ := genAlipayAPIKey(t)
	aPlatformKey, _, aPlatformPubPEM := genAlipayAPIKey(t)
	const (
		wxAppID  = "wx_audit_app"
		wxMchID  = "1900000009"
		wxSerial = "AUDITSERIAL"
		apiV3Key = "0123456789abcdef0123456789abcdef"
		aliAppID = "ali_audit_app"
		appID    = "audit_app"
	)
	wGateway := &wechatGateway{h5URL: "https://pay.example.test/h5/audit"}
	wSrv := httptest.NewServer(wGateway)
	defer wSrv.Close()
	aGateway := &alipayAPIGateway{status: http.StatusOK, body: signedAlipayRefundResponseForAPI(t, aPlatformKey, "{\"code\":\"10000\",\"msg\":\"Success\",\"fund_change\":\"Y\",\"trade_no\":\"ALIREF-AUDIT-0\"}")}
	aSrv := httptest.NewServer(aGateway)
	defer aSrv.Close()
	newCombinedAuditEnv(t, env, wSrv.URL, aSrv.URL, "https://pay.example.test")

	status, body := env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": appID, "name": "Audit App"})
	if status != http.StatusCreated {
		t.Fatalf("create app status=%d body=%s", status, body)
	}
	status, body = env.do(t, "POST", "/v1/admin/apps/"+appID+"/keys", adminHeaders(), nil)
	if status != http.StatusCreated {
		t.Fatalf("issue key status=%d body=%s", status, body)
	}
	auth := bearer(decode[keyResp](t, body).APIKey)
	wxCfg := map[string]any{
		"app_id": wxAppID, "mch_id": wxMchID, "serial_no": wxSerial, "api_v3_key": apiV3Key,
		"private_key_pem": wMerchantPrivPEM, "platform_public_key_pem": wPlatformPubPEM,
	}
	if status, body = env.do(t, "PUT", "/v1/admin/apps/"+appID+"/channels/wechat", adminHeaders(), wxCfg); status != http.StatusOK {
		t.Fatalf("configure wechat channel status=%d body=%s", status, body)
	}
	aliCfg := map[string]any{"app_id": aliAppID, "private_key_pem": aMerchantPrivPEM, "public_key_pem": aPlatformPubPEM}
	if status, body = env.do(t, "PUT", "/v1/admin/apps/"+appID+"/channels/alipay", adminHeaders(), aliCfg); status != http.StatusOK {
		t.Fatalf("configure alipay channel status=%d body=%s", status, body)
	}

	// 微信订单与回调：正确支付、金额错误（验签有效但业务拒绝）、篡改 body（无审计）。
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, map[string]any{"out_trade_no": "audit-wx-1", "provider": "wechat", "amount_fen": 500, "description": "审计测试"})
	if status != http.StatusCreated {
		t.Fatalf("create wx order status=%d body=%s", status, body)
	}
	ow := decode[orderResp](t, body)
	wxResource := func(orderID, txnID, state string, total int64) map[string]any {
		return map[string]any{"appid": wxAppID, "mchid": wxMchID, "out_trade_no": orderID, "transaction_id": txnID, "trade_state": state, "amount": map[string]any{"total": total, "currency": "CNY"}}
	}
	wxAcceptedHeaders, wxAcceptedBody := buildWechatCallbackForTest(t, wPlatformKey, apiV3Key, "TRANSACTION.SUCCESS", "transaction", wxResource(ow.ID, "WXTX-AUDIT-1", "SUCCESS", 500))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", wxAcceptedHeaders, wxAcceptedBody)
	expectWechatCallback(t, status, body, http.StatusOK, "SUCCESS")
	wxBadHeaders, wxBadBody := buildWechatCallbackForTest(t, wPlatformKey, apiV3Key, "TRANSACTION.SUCCESS", "transaction", wxResource(ow.ID, "WXTX-AUDIT-BAD", "SUCCESS", 501))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", wxBadHeaders, wxBadBody)
	expectWechatCallback(t, status, body, http.StatusBadRequest, "FAIL")
	wxTamperedBody := append([]byte(nil), wxAcceptedBody...)
	wxTamperedBody[len(wxTamperedBody)-1] ^= 1
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/payment", wxAcceptedHeaders, wxTamperedBody)
	expectWechatCallback(t, status, body, http.StatusBadRequest, "FAIL")
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/missing_app/payment", wxAcceptedHeaders, wxAcceptedBody)
	expectWechatCallback(t, status, body, http.StatusServiceUnavailable, "FAIL")

	// 微信退款：先发缺少 refund_id 的业务拒绝通知（审计 rejected），再发正确通知（审计 accepted）。
	status, body = env.do(t, "POST", "/v1/refunds", auth, map[string]any{"order_id": ow.ID, "app_refund_no": "audit-wx-rf", "amount_fen": 100, "reason": "审计退款"})
	if status != http.StatusCreated {
		t.Fatalf("create wx refund status=%d body=%s", status, body)
	}
	wxref := decode[refundResp](t, body)
	if wxref.Status != "processing" {
		t.Fatalf("wx refund status=%q, want processing", wxref.Status)
	}
	wxRefundResource := func(orderID, refundID, wxRefundID, refundStatus string) map[string]any {
		return map[string]any{"mchid": wxMchID, "out_trade_no": orderID, "out_refund_no": refundID, "refund_id": wxRefundID, "refund_status": refundStatus, "amount": map[string]any{"total": 500, "refund": 100}}
	}
	wxRefundBadHeaders, wxRefundBadBody := buildWechatCallbackForTest(t, wPlatformKey, apiV3Key, "REFUND.SUCCESS", "refund", wxRefundResource(ow.ID, wxref.ID, "", "SUCCESS"))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/refund", wxRefundBadHeaders, wxRefundBadBody)
	expectWechatCallback(t, status, body, http.StatusBadRequest, "FAIL")
	wxRefundGoodHeaders, wxRefundGoodBody := buildWechatCallbackForTest(t, wPlatformKey, apiV3Key, "REFUND.SUCCESS", "refund", wxRefundResource(ow.ID, wxref.ID, "WXREF-AUDIT-1", "SUCCESS"))
	status, body = postWechatCallback(env, "/v1/callbacks/wechat/"+appID+"/refund", wxRefundGoodHeaders, wxRefundGoodBody)
	expectWechatCallback(t, status, body, http.StatusOK, "SUCCESS")

	// 支付宝订单与支付回调：签名后篡改（无审计）、有效签名但金额不符（rejected）、正确通知（accepted）。
	status, body = env.do(t, "POST", "/v1/payment-orders", auth, map[string]any{"out_trade_no": "audit-ali-1", "provider": "alipay", "amount_fen": 500, "description": "审计测试"})
	if status != http.StatusCreated {
		t.Fatalf("create alipay order status=%d body=%s", status, body)
	}
	oa := decode[orderResp](t, body)
	aliTamperedForm := alipayPayNotifyForm(aliAppID, oa.ID, "ALITX-AUDIT-TAMPERED", "5.00", "TRADE_SUCCESS")
	signAlipayAPIForm(t, aPlatformKey, aliTamperedForm, true)
	aliTamperedForm.Set("total_amount", "5.01")
	status, body = postAlipayNotify(env, appID, aliTamperedForm)
	if status != http.StatusBadRequest || string(body) != "failure" {
		t.Fatalf("tampered alipay notify status=%d body=%q", status, body)
	}
	aliBadForm := alipayPayNotifyForm(aliAppID, oa.ID, "ALITX-AUDIT-BAD", "5.01", "TRADE_SUCCESS")
	signAlipayAPIForm(t, aPlatformKey, aliBadForm, true)
	aliBadRaw := aliBadForm.Encode()
	status, body = postAlipayNotify(env, appID, aliBadForm)
	if status != http.StatusBadRequest || string(body) != "failure" {
		t.Fatalf("wrong-amount alipay notify status=%d body=%q", status, body)
	}
	aliGoodForm := alipayPayNotifyForm(aliAppID, oa.ID, "ALITX-AUDIT-1", "5.00", "TRADE_SUCCESS")
	signAlipayAPIForm(t, aPlatformKey, aliGoodForm, true)
	status, body = postAlipayNotify(env, appID, aliGoodForm)
	if status != http.StatusOK || string(body) != "success" {
		t.Fatalf("good alipay notify status=%d body=%q", status, body)
	}

	// 支付宝退款异步通知（同端点）：先直接落一笔 processing 退款，再用签名通知结算并审计。
	aliRefund, _, created, err := env.st.CreateRefundIntent(dbCtx(t), store.CreateRefundParams{
		ID: "rf_audit_ali_1", AppID: appID, OrderID: oa.ID, AppRefundNo: "audit-ali-rf", AmountFen: 150, Reason: "审计退款",
	})
	if err != nil || !created {
		t.Fatalf("CreateRefundIntent for alipay audit: created=%v err=%v", created, err)
	}
	aliRefundForm := url.Values{
		"app_id":       {aliAppID},
		"out_trade_no": {oa.ID},
		"trade_no":     {"ALIREF-AUDIT-1"},
		"out_biz_no":   {aliRefund.ID},
		"refund_fee":   {"1.50"},
		"total_amount": {"5.00"},
		"sign_type":    {"RSA2"},
		"charset":      {"utf-8"},
	}
	signAlipayAPIForm(t, aPlatformKey, aliRefundForm, true)
	status, body = postAlipayNotify(env, appID, aliRefundForm)
	if status != http.StatusOK || string(body) != "success" {
		t.Fatalf("alipay refund notify status=%d body=%q", status, body)
	}

	// Admin 列表：鉴权、摘要（不含原文/头）、计数与过滤。
	status, body = env.do(t, "GET", "/v1/admin/callback-notifications", nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "GET", "/v1/admin/callback-notifications", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("list callback notifications status=%d body=%s", status, body)
	}
	list := decode[callbackAuditList](t, body)
	if len(list.Notifications) != 7 || list.NextBeforeID != nil {
		t.Fatalf("audit list len=%d next=%v body=%s", len(list.Notifications), list.NextBeforeID, body)
	}
	type auditKey struct{ provider, kind, outcome, errorCode string }
	expected := map[auditKey]int{
		{"wechat", "payment", "accepted", ""}:                        1,
		{"wechat", "payment", "rejected", "amount_mismatch"}:         1,
		{"wechat", "refund", "rejected", "notify_validation_failed"}: 1,
		{"wechat", "refund", "accepted", ""}:                         1,
		{"alipay", "payment", "rejected", "amount_mismatch"}:         1,
		{"alipay", "payment", "accepted", ""}:                        1,
		{"alipay", "refund", "accepted", ""}:                         1,
	}
	seen := map[auditKey]int{}
	var wxAcceptedID, aliRejectedID int64
	for _, item := range list.Notifications {
		if item.RawBody != "" || len(item.Headers) != 0 {
			t.Fatalf("list must omit raw_body and headers: %+v", item)
		}
		if item.AppID != appID || item.CreatedAt.IsZero() || item.ID <= 0 {
			t.Fatalf("unexpected list item metadata: %+v", item)
		}
		k := auditKey{item.Provider, item.Kind, item.Outcome, item.ErrorCode}
		seen[k]++
		if item.Provider == "wechat" && item.Kind == "payment" && item.Outcome == "accepted" {
			wxAcceptedID = item.ID
		}
		if item.Provider == "alipay" && item.Kind == "payment" && item.Outcome == "rejected" {
			aliRejectedID = item.ID
		}
	}
	if len(seen) != len(expected) {
		t.Fatalf("audit key count=%d, want %d: %+v", len(seen), len(expected), seen)
	}
	for k, want := range expected {
		if seen[k] != want {
			t.Fatalf("audit key %+v count=%d, want %d (all=%+v)", k, seen[k], want, seen)
		}
	}
	if wxAcceptedID == 0 || aliRejectedID == 0 {
		t.Fatalf("missing audit detail ids: wxAccepted=%d aliRejected=%d", wxAcceptedID, aliRejectedID)
	}

	// 详情：返回原始报文与头；业务拒绝保留错误信息。
	status, body = env.do(t, "GET", fmt.Sprintf("/v1/admin/callback-notifications/%d", wxAcceptedID), adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("get wx audit detail status=%d body=%s", status, body)
	}
	wxDetail := decode[callbackAuditItem](t, body)
	if wxDetail.RawBody != string(wxAcceptedBody) || wxDetail.Provider != "wechat" || wxDetail.Kind != "payment" || wxDetail.Outcome != "accepted" || wxDetail.ErrorCode != "" || wxDetail.OrderID != ow.ID || wxDetail.ProviderTradeNo != "WXTX-AUDIT-1" {
		t.Fatalf("unexpected wx audit detail: %+v", wxDetail)
	}
	var wxDetailHeaders map[string]string
	if err := json.Unmarshal(wxDetail.Headers, &wxDetailHeaders); err != nil {
		t.Fatalf("decode wx audit headers: %v", err)
	}
	for _, name := range []string{"Wechatpay-Timestamp", "Wechatpay-Nonce", "Wechatpay-Signature"} {
		if wxDetailHeaders[name] == "" || wxDetailHeaders[name] != wxAcceptedHeaders[name] {
			t.Fatalf("wx audit header %s=%q, want %q", name, wxDetailHeaders[name], wxAcceptedHeaders[name])
		}
	}
	status, body = env.do(t, "GET", fmt.Sprintf("/v1/admin/callback-notifications/%d", aliRejectedID), adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("get alipay audit detail status=%d body=%s", status, body)
	}
	aliDetail := decode[callbackAuditItem](t, body)
	if aliDetail.RawBody != aliBadRaw || aliDetail.Provider != "alipay" || aliDetail.Kind != "payment" || aliDetail.Outcome != "rejected" || aliDetail.ErrorCode != "amount_mismatch" || aliDetail.ErrorMessage == "" || aliDetail.OrderID != oa.ID || aliDetail.ProviderTradeNo != "ALITX-AUDIT-BAD" {
		t.Fatalf("unexpected alipay audit detail: %+v", aliDetail)
	}
	var aliDetailHeaders map[string]string
	if err := json.Unmarshal(aliDetail.Headers, &aliDetailHeaders); err != nil || len(aliDetailHeaders) != 0 {
		t.Fatalf("alipay audit detail headers=%s err=%v, want empty object", aliDetail.Headers, err)
	}

	// 查询过滤与校验。
	status, body = env.do(t, "GET", "/v1/admin/callback-notifications?provider=wechat&kind=refund", adminHeaders(), nil)
	refundList := decode[callbackAuditList](t, body)
	if status != http.StatusOK || len(refundList.Notifications) != 2 {
		t.Fatalf("audit filter wechat/refund status=%d body=%s", status, body)
	}
	for _, item := range refundList.Notifications {
		if item.Provider != "wechat" || item.Kind != "refund" || item.Outcome == "" {
			t.Fatalf("unexpected wechat/refund audit filter item: %+v", item)
		}
	}
	status, body = env.do(t, "GET", "/v1/admin/callback-notifications?provider=alipay&kind=payment&outcome=rejected", adminHeaders(), nil)
	filtered := decode[callbackAuditList](t, body)
	if status != http.StatusOK || len(filtered.Notifications) != 1 || filtered.Notifications[0].ID != aliRejectedID {
		t.Fatalf("audit filter alipay/payment/rejected status=%d body=%s", status, body)
	}
	status, body = env.do(t, "GET", "/v1/admin/callback-notifications?order_id="+url.QueryEscape(ow.ID)+"&kind=payment", adminHeaders(), nil)
	orderList := decode[callbackAuditList](t, body)
	if status != http.StatusOK || len(orderList.Notifications) != 2 {
		t.Fatalf("audit filter order_id status=%d body=%s", status, body)
	}
	status, body = env.do(t, "GET", "/v1/admin/callback-notifications?app_id=missing_app", adminHeaders(), nil)
	missingAppList := decode[callbackAuditList](t, body)
	if status != http.StatusOK || missingAppList.Notifications == nil || len(missingAppList.Notifications) != 0 {
		t.Fatalf("audit filter missing app status=%d body=%s", status, body)
	}
	for _, q := range []string{"?provider=paypal", "?kind=other", "?outcome=maybe", "?app_id=Bad", "?order_id=bad/value", "?limit=0", "?limit=101", "?limit=x", "?before_id=0", "?before_id=x"} {
		status, body = env.do(t, "GET", "/v1/admin/callback-notifications"+q, adminHeaders(), nil)
		expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	}

	// 游标分页：limit=3 两端翻页得到全部 7 条，ID 严格倒序且无重复。
	var pagedIDs []int64
	cursor := ""
	for page := 0; page < 5; page++ {
		path := "/v1/admin/callback-notifications?limit=3"
		if cursor != "" {
			path += "&before_id=" + cursor
		}
		status, body = env.do(t, "GET", path, adminHeaders(), nil)
		if status != http.StatusOK {
			t.Fatalf("audit page %d status=%d body=%s", page, status, body)
		}
		pg := decode[callbackAuditList](t, body)
		if len(pg.Notifications) > 3 {
			t.Fatalf("audit page %d returned %d items", page, len(pg.Notifications))
		}
		for _, item := range pg.Notifications {
			pagedIDs = append(pagedIDs, item.ID)
		}
		if pg.NextBeforeID == nil {
			break
		}
		cursor = strconv.FormatInt(*pg.NextBeforeID, 10)
	}
	if len(pagedIDs) != 7 {
		t.Fatalf("paged audit ids len=%d, want 7: %v", len(pagedIDs), pagedIDs)
	}
	uniq := map[int64]bool{}
	for i, id := range pagedIDs {
		if uniq[id] {
			t.Fatalf("duplicate paged audit id %d", id)
		}
		uniq[id] = true
		if i > 0 && id >= pagedIDs[i-1] {
			t.Fatalf("paged audit ids not strictly descending: %v", pagedIDs)
		}
	}

	// 详情：无 token 401、非法 id 400、不存在 404。
	status, body = env.do(t, "GET", fmt.Sprintf("/v1/admin/callback-notifications/%d", wxAcceptedID), nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "GET", "/v1/admin/callback-notifications/abc", adminHeaders(), nil)
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	status, body = env.do(t, "GET", "/v1/admin/callback-notifications/99999999", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "callback_notification_not_found")
}
