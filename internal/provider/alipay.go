package provider

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// AlipayConfig 是支付宝手机网站支付（alipay.trade.wap.pay）的商户配置。
// 密钥为 PEM 文本或 Base64 DER，由服务层明文校验后整包加密存储。
type AlipayConfig struct {
	AppID         string
	PrivateKeyPEM string
	PublicKeyPEM  string // 支付宝公钥，用于回调验签
	NotifyURL     string
	Gateway       string
}

// Alipay 是支付宝手机网站支付渠道（WAP 收银台 URL、同步退款、异步通知验签）。
type Alipay struct {
	cfg    AlipayConfig
	priv   *rsa.PrivateKey
	pub    *rsa.PublicKey
	client *http.Client
}

const (
	alipayDefaultGateway = "https://openapi.alipay.com/gateway.do"
	alipayTimeLayout     = "2006-01-02 15:04:05"
)

var alipayCST = time.FixedZone("CST", 8*3600)

// NewAlipay 校验并加载支付宝商户配置；解析失败只返回通用错误，不回显密钥内容。
func NewAlipay(cfg AlipayConfig) (*Alipay, error) {
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	cfg.PrivateKeyPEM = strings.TrimSpace(cfg.PrivateKeyPEM)
	cfg.PublicKeyPEM = strings.TrimSpace(cfg.PublicKeyPEM)
	cfg.NotifyURL = strings.TrimSpace(cfg.NotifyURL)
	cfg.Gateway = strings.TrimSpace(cfg.Gateway)
	if cfg.AppID == "" {
		return nil, fmt.Errorf("alipay app_id is required")
	}
	if cfg.Gateway == "" {
		cfg.Gateway = alipayDefaultGateway
	}
	priv, err := parsePrivateKey([]byte(cfg.PrivateKeyPEM))
	if err != nil {
		return nil, fmt.Errorf("alipay private_key_pem is invalid")
	}
	pub, err := parsePublicKey([]byte(cfg.PublicKeyPEM))
	if err != nil {
		return nil, fmt.Errorf("alipay public_key_pem is invalid")
	}
	return &Alipay{cfg: cfg, priv: priv, pub: pub, client: &http.Client{Timeout: 15 * time.Second}}, nil
}

// Name 返回渠道标识。
func (p *Alipay) Name() string { return domain.ProviderAlipay }

func (p *Alipay) sign(content string) (string, error) {
	hashed := sha256.Sum256([]byte(content))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.priv, crypto.SHA256, hashed[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// signContent 按支付宝规范拼待签名字符串：参数名 ASCII 升序，k=v 用 & 连接，空值不参与。
// excludeSignType=false 为请求加签（只排除 sign 本身）；通知验签为 true（sign 与 sign_type 都排除）。
func signContent(params url.Values, excludeSignType bool) string {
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

// CreatePayment 构造手机网站支付收银台 URL（alipay.trade.wap.pay）。
// 支付宝 WAP 为页面跳转接口，无需服务端下单请求；URL 中携带 RSA2 签名与 biz_content。
func (p *Alipay) CreatePayment(_ context.Context, req ChargeRequest) (*ChargeResult, error) {
	if p.cfg.NotifyURL == "" {
		return nil, fmt.Errorf("alipay notify_url is not configured")
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = "支付订单"
	}
	biz := map[string]any{
		"out_trade_no": req.OrderID,
		"total_amount": fenToYuan(req.AmountFen),
		"subject":      desc,
		"product_code": "QUICK_WAP_WAY",
	}
	if !req.ExpiresAt.IsZero() {
		biz["time_expire"] = req.ExpiresAt.In(alipayCST).Format(alipayTimeLayout)
	}
	bizContent, err := json.Marshal(biz)
	if err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("app_id", p.cfg.AppID)
	params.Set("method", "alipay.trade.wap.pay")
	params.Set("charset", "utf-8")
	params.Set("sign_type", "RSA2")
	params.Set("timestamp", time.Now().In(alipayCST).Format(alipayTimeLayout))
	params.Set("version", "1.0")
	params.Set("biz_content", string(bizContent))
	params.Set("notify_url", p.cfg.NotifyURL)
	sig, err := p.sign(signContent(params, false))
	if err != nil {
		return nil, err
	}
	params.Set("sign", sig)
	return &ChargeResult{PayURL: p.cfg.Gateway + "?" + params.Encode()}, nil
}

// Refund 调用 alipay.trade.refund，并使用支付宝公钥验证同步响应签名。
// code=10000 视为退款成功（fund_change=N 表示同请求已退过，幂等成功）；
// 其他 code 返回 failed 与渠道错误摘要；缺签/验签失败/网络/响应解析错误返回 error。
func (p *Alipay) Refund(ctx context.Context, req RefundRequest) (*RefundResult, error) {
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "退款"
	}
	bizContent, err := json.Marshal(map[string]any{
		"out_trade_no":   req.OrderID,
		"refund_amount":  fenToYuan(req.AmountFen),
		"out_request_no": req.RefundID,
		"refund_reason":  reason,
	})
	if err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("app_id", p.cfg.AppID)
	params.Set("method", "alipay.trade.refund")
	params.Set("charset", "utf-8")
	params.Set("sign_type", "RSA2")
	params.Set("timestamp", time.Now().In(alipayCST).Format(alipayTimeLayout))
	params.Set("version", "1.0")
	params.Set("biz_content", string(bizContent))
	sig, err := p.sign(signContent(params, false))
	if err != nil {
		return nil, err
	}
	params.Set("sign", sig)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.Gateway, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=utf-8")
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("alipay refund request failed: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("alipay refund response read failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &RefundResult{Status: domain.RefundFailed, FailureReason: fmt.Sprintf("alipay refund HTTP %d: %s", resp.StatusCode, truncateErrorText(string(respBody), 200))}, nil
	}
	// 支付宝同步响应验签：待验签内容为根 JSON 中 alipay_trade_refund_response 节点的原始字节
	// （json.RawMessage 保留原始字段顺序/空白/转义，不得经结构体再序列化），sign 为该节点
	// 字节的 RSA-SHA256(PKCS#1 v1.5) 签名 Base64。缺节点、缺签名或验签失败一律拒绝。
	var envelope struct {
		Response json.RawMessage `json:"alipay_trade_refund_response"`
		Sign     string          `json:"sign"`
	}
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return nil, fmt.Errorf("alipay refund response parse failed: %w", err)
	}
	if len(envelope.Response) == 0 {
		return nil, fmt.Errorf("alipay refund response missing alipay_trade_refund_response")
	}
	if strings.TrimSpace(envelope.Sign) == "" {
		return nil, fmt.Errorf("alipay refund response missing sign")
	}
	sigBytes, err := base64.StdEncoding.DecodeString(envelope.Sign)
	if err != nil {
		return nil, fmt.Errorf("alipay refund response signature invalid")
	}
	hashed := sha256.Sum256(envelope.Response)
	if err := rsa.VerifyPKCS1v15(p.pub, crypto.SHA256, hashed[:], sigBytes); err != nil {
		return nil, fmt.Errorf("alipay refund response signature invalid")
	}
	var r struct {
		Code         string `json:"code"`
		Msg          string `json:"msg"`
		SubCode      string `json:"sub_code"`
		SubMsg       string `json:"sub_msg"`
		FundChange   string `json:"fund_change"`
		TradeNo      string `json:"trade_no"`
		OutRequestNo string `json:"out_request_no"`
	}
	if err := json.Unmarshal(envelope.Response, &r); err != nil {
		return nil, fmt.Errorf("alipay refund response parse failed: %w", err)
	}
	if r.Code != "10000" {
		msg := strings.TrimSpace(r.SubMsg)
		if msg == "" {
			msg = strings.TrimSpace(r.Msg)
		}
		if msg == "" {
			msg = "alipay refund failed"
		}
		if r.SubCode != "" {
			msg = r.SubCode + ": " + msg
		}
		return &RefundResult{Status: domain.RefundFailed, FailureReason: truncateErrorText("alipay "+r.Code+": "+msg, 300)}, nil
	}
	return &RefundResult{Status: domain.RefundSuccess, ProviderRefundNo: r.TradeNo}, nil
}

// AlipayNotification 是支付宝异步通知的关键字段（表单原始字符串值）。
type AlipayNotification struct {
	AppID        string
	OutTradeNo   string
	TradeNo      string
	TotalAmount  string
	TradeStatus  string
	RefundFee    string
	OutBizNo     string
	OutRequestNo string
}

// VerifyNotify 用支付宝公钥对异步通知表单验签（排除 sign 与 sign_type，空值不参与），
// 并校验 app_id 属于本渠道配置；支付/退款业务校验由 service 负责。
func (p *Alipay) VerifyNotify(form url.Values) (*AlipayNotification, error) {
	if form == nil {
		return nil, fmt.Errorf("%w: missing alipay notification form", domain.ErrNotifyValidation)
	}
	sigB64 := form.Get("sign")
	if sigB64 == "" {
		return nil, fmt.Errorf("%w: alipay notification missing sign", domain.ErrNotifyValidation)
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		return nil, fmt.Errorf("%w: alipay notification sign encoding invalid", domain.ErrNotifyValidation)
	}
	hashed := sha256.Sum256([]byte(signContent(form, true)))
	if err := rsa.VerifyPKCS1v15(p.pub, crypto.SHA256, hashed[:], sig); err != nil {
		return nil, fmt.Errorf("%w: alipay notification signature invalid", domain.ErrNotifyValidation)
	}
	if form.Get("app_id") != p.cfg.AppID {
		return nil, fmt.Errorf("%w: alipay notification app_id does not match channel config", domain.ErrMerchantMismatch)
	}
	return &AlipayNotification{
		AppID: form.Get("app_id"), OutTradeNo: form.Get("out_trade_no"), TradeNo: form.Get("trade_no"),
		TotalAmount: form.Get("total_amount"), TradeStatus: form.Get("trade_status"), RefundFee: form.Get("refund_fee"),
		OutBizNo: form.Get("out_biz_no"), OutRequestNo: form.Get("out_request_no"),
	}, nil
}

func fenToYuan(fen int64) string {
	if fen < 0 {
		return fmt.Sprintf("-%d.%02d", -fen/100, -fen%100)
	}
	return fmt.Sprintf("%d.%02d", fen/100, fen%100)
}

// ParseYuanToFen 把元字符串精确解析为分（禁止浮点，最多两位小数）。
func ParseYuanToFen(value string) (int64, error) {
	s := strings.TrimSpace(value)
	if s == "" {
		return 0, fmt.Errorf("empty yuan amount")
	}
	parts := strings.SplitN(s, ".", 2)
	if parts[0] == "" {
		return 0, fmt.Errorf("invalid yuan amount: %s", s)
	}
	for _, r := range parts[0] {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid yuan amount: %s", s)
		}
	}
	yuan, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || yuan > 92233720368547758 {
		return 0, fmt.Errorf("invalid yuan amount: %s", s)
	}
	frac := int64(0)
	if len(parts) == 2 {
		f := parts[1]
		if len(f) == 0 || len(f) > 2 {
			return 0, fmt.Errorf("invalid yuan amount: %s", s)
		}
		for _, r := range f {
			if r < '0' || r > '9' {
				return 0, fmt.Errorf("invalid yuan amount: %s", s)
			}
		}
		if len(f) == 1 {
			f += "0"
		}
		frac, err = strconv.ParseInt(f, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid yuan amount: %s", s)
		}
	}
	return yuan*100 + frac, nil
}
