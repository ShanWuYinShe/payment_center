package provider

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// WechatConfig 是微信支付 H5 渠道的商户配置（密钥为 PEM 文本，由服务层加密保存）。
type WechatConfig struct {
	AppID                string
	MchID                string
	SerialNo             string
	APIV3Key             string
	PrivateKeyPEM        string
	PlatformPublicKeyPEM string
	NotifyURL            string
	RefundNotifyURL      string
	APIBase              string
}

// Wechat 是微信支付 H5 渠道（POST /v3/pay/transactions/h5 + 退款 + 回调验签）。
type Wechat struct {
	cfg    WechatConfig
	priv   *rsa.PrivateKey
	pub    *rsa.PublicKey
	client *http.Client
}

// NewWechat 校验并加载微信商户配置；任何密钥解析失败都只返回通用错误，不回显密钥内容。
func NewWechat(cfg WechatConfig) (*Wechat, error) {
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	cfg.MchID = strings.TrimSpace(cfg.MchID)
	cfg.SerialNo = strings.TrimSpace(cfg.SerialNo)
	cfg.APIV3Key = strings.TrimSpace(cfg.APIV3Key)
	cfg.PrivateKeyPEM = strings.TrimSpace(cfg.PrivateKeyPEM)
	cfg.PlatformPublicKeyPEM = strings.TrimSpace(cfg.PlatformPublicKeyPEM)
	cfg.NotifyURL = strings.TrimSpace(cfg.NotifyURL)
	cfg.RefundNotifyURL = strings.TrimSpace(cfg.RefundNotifyURL)
	cfg.APIBase = strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if cfg.AppID == "" || cfg.MchID == "" || cfg.SerialNo == "" {
		return nil, fmt.Errorf("wechat app_id/mch_id/serial_no are required")
	}
	if len([]byte(cfg.APIV3Key)) != 32 {
		return nil, fmt.Errorf("wechat api_v3_key must be exactly 32 bytes")
	}
	if cfg.APIBase == "" {
		cfg.APIBase = "https://api.mch.weixin.qq.com"
	}
	priv, err := parsePrivateKey([]byte(cfg.PrivateKeyPEM))
	if err != nil {
		return nil, fmt.Errorf("wechat private_key_pem is invalid")
	}
	pub, err := parsePublicKey([]byte(cfg.PlatformPublicKeyPEM))
	if err != nil {
		return nil, fmt.Errorf("wechat platform_public_key_pem is invalid")
	}
	return &Wechat{cfg: cfg, priv: priv, pub: pub, client: &http.Client{Timeout: 15 * time.Second}}, nil
}

// Name 返回渠道标识。
func (p *Wechat) Name() string { return domain.ProviderWechat }

func parsePrivateKey(data []byte) (*rsa.PrivateKey, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, fmt.Errorf("empty private key")
	}
	if block, _ := pem.Decode(data); block != nil {
		return parsePrivateDER(block.Bytes)
	}
	compact := strings.Join(strings.Fields(string(data)), "")
	der, err := base64.StdEncoding.DecodeString(compact)
	if err != nil {
		return nil, fmt.Errorf("private key is neither PEM nor base64 DER")
	}
	return parsePrivateDER(der)
}

func parsePrivateDER(der []byte) (*rsa.PrivateKey, error) {
	if key, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		rk, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("private key is not RSA")
		}
		return rk, nil
	}
	key, err := x509.ParsePKCS1PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("private key parse failed")
	}
	return key, nil
}

func parsePublicKey(data []byte) (*rsa.PublicKey, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, fmt.Errorf("empty public key")
	}
	if block, _ := pem.Decode(data); block != nil {
		return parsePublicDER(block.Bytes)
	}
	compact := strings.Join(strings.Fields(string(data)), "")
	der, err := base64.StdEncoding.DecodeString(compact)
	if err != nil {
		return nil, fmt.Errorf("public key is neither PEM nor base64 DER")
	}
	return parsePublicDER(der)
}

func parsePublicDER(der []byte) (*rsa.PublicKey, error) {
	if key, err := x509.ParsePKIXPublicKey(der); err == nil {
		rk, ok := key.(*rsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("public key is not RSA")
		}
		return rk, nil
	}
	key, err := x509.ParsePKCS1PublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("public key parse failed")
	}
	return key, nil
}

func randomNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// authorization 按 APIv3 五段签名串构造 WECHATPAY2-SHA256-RSA2048 Authorization 头。
func (p *Wechat) authorization(method, urlPath, timestamp, nonce string, body []byte) (string, error) {
	signStr := method + "\n" + urlPath + "\n" + timestamp + "\n" + nonce + "\n" + string(body) + "\n"
	hashed := sha256.Sum256([]byte(signStr))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.priv, crypto.SHA256, hashed[:])
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("WECHATPAY2-SHA256-RSA2048 mchid=\"%s\",nonce_str=\"%s\",timestamp=\"%s\",serial_no=\"%s\",signature=\"%s\"", p.cfg.MchID, nonce, timestamp, p.cfg.SerialNo, base64.StdEncoding.EncodeToString(sig)), nil
}

func truncateErrorText(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if max > 0 && len(r) > max {
		return string(r[:max]) + "..."
	}
	return s
}

func (p *Wechat) signedPost(ctx context.Context, method, urlPath string, payload any) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	nonce, err := randomNonce()
	if err != nil {
		return 0, nil, err
	}
	timestamp := fmt.Sprintf("%d", time.Now().Unix())
	auth, err := p.authorization(method, urlPath, timestamp, nonce, body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, p.cfg.APIBase+urlPath, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("wechat request failed: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, respBody, nil
}

// CreatePayment 调用微信 H5 下单，返回 h5_url（整串透传，不拆分/改写）。
func (p *Wechat) CreatePayment(ctx context.Context, req ChargeRequest) (*ChargeResult, error) {
	if p.cfg.NotifyURL == "" {
		return nil, fmt.Errorf("wechat notify_url is not configured")
	}
	description := strings.TrimSpace(req.Description)
	if description == "" {
		description = "支付订单"
	}
	payerIP := strings.TrimSpace(req.PayerIP)
	if payerIP == "" {
		payerIP = "127.0.0.1"
	}
	currency := req.Currency
	if currency == "" {
		currency = domain.CurrencyCNY
	}
	payload := map[string]any{
		"appid": p.cfg.AppID, "mchid": p.cfg.MchID, "description": description,
		"out_trade_no": req.OrderID, "notify_url": p.cfg.NotifyURL,
		"amount":     map[string]any{"total": req.AmountFen, "currency": currency},
		"scene_info": map[string]any{"payer_client_ip": payerIP, "h5_info": map[string]string{"type": "Wap"}},
	}
	if !req.ExpiresAt.IsZero() {
		cst := time.FixedZone("CST", 8*3600)
		payload["time_expire"] = req.ExpiresAt.In(cst).Format("2006-01-02T15:04:05+08:00")
	}
	status, respBody, err := p.signedPost(ctx, http.MethodPost, "/v3/pay/transactions/h5", payload)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("wechat create payment failed HTTP %d: %s", status, truncateErrorText(string(respBody), 300))
	}
	var out struct {
		H5URL string `json:"h5_url"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil || out.H5URL == "" {
		return nil, fmt.Errorf("wechat create payment response missing h5_url")
	}
	return &ChargeResult{PayURL: out.H5URL}, nil
}

// Refund 调用微信退款 API（POST /v3/refund/domestic/refunds），同步返回 SUCCESS/PROCESSING/其他失败状态。
func (p *Wechat) Refund(ctx context.Context, req RefundRequest) (*RefundResult, error) {
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "退款"
	}
	payload := map[string]any{
		"out_trade_no": req.OrderID, "out_refund_no": req.RefundID, "reason": reason,
		"amount": map[string]any{"refund": req.AmountFen, "total": req.OrderAmountFen, "currency": domain.CurrencyCNY},
	}
	if p.cfg.RefundNotifyURL != "" {
		payload["notify_url"] = p.cfg.RefundNotifyURL
	}
	status, respBody, err := p.signedPost(ctx, http.MethodPost, "/v3/refund/domestic/refunds", payload)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return &RefundResult{Status: domain.RefundFailed, FailureReason: fmt.Sprintf("wechat refund HTTP %d: %s", status, truncateErrorText(string(respBody), 300))}, nil
	}
	var out struct {
		RefundID string `json:"refund_id"`
		Status   string `json:"status"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, fmt.Errorf("wechat refund response parse failed")
	}
	switch out.Status {
	case "SUCCESS":
		return &RefundResult{Status: domain.RefundSuccess, ProviderRefundNo: out.RefundID}, nil
	case "PROCESSING":
		return &RefundResult{Status: domain.RefundProcessing, ProviderRefundNo: out.RefundID}, nil
	default:
		return &RefundResult{Status: domain.RefundFailed, ProviderRefundNo: out.RefundID, FailureReason: "wechat refund status " + out.Status}, nil
	}
}

// WechatPaymentNotification 是解密后的微信支付回调关键字段。
type WechatPaymentNotification struct {
	AppID         string
	MchID         string
	OutTradeNo    string
	TransactionID string
	TradeState    string
	AmountFen     int64
}

// WechatRefundNotification 是解密后的微信退款回调关键字段。
type WechatRefundNotification struct {
	MchID           string
	OutTradeNo      string
	OutRefundNo     string
	RefundID        string
	RefundStatus    string
	AmountTotalFen  int64
	AmountRefundFen int64
}

func (p *Wechat) decryptNotifyResource(headers map[string]string, body []byte) ([]byte, error) {
	timestamp := headers["Wechatpay-Timestamp"]
	nonce := headers["Wechatpay-Nonce"]
	signature := headers["Wechatpay-Signature"]
	if timestamp == "" || nonce == "" || signature == "" {
		return nil, fmt.Errorf("%w: missing wechatpay signature headers", domain.ErrNotifyValidation)
	}
	signStr := timestamp + "\n" + nonce + "\n" + string(body) + "\n"
	hashed := sha256.Sum256([]byte(signStr))
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid signature encoding", domain.ErrNotifyValidation)
	}
	if err := rsa.VerifyPKCS1v15(p.pub, crypto.SHA256, hashed[:], sig); err != nil {
		return nil, fmt.Errorf("%w: signature verification failed", domain.ErrNotifyValidation)
	}
	var envelope struct {
		Resource struct {
			Algorithm      string `json:"algorithm"`
			Ciphertext     string `json:"ciphertext"`
			Nonce          string `json:"nonce"`
			AssociatedData string `json:"associated_data"`
		} `json:"resource"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("%w: invalid notification envelope", domain.ErrNotifyValidation)
	}
	if envelope.Resource.Algorithm != "AEAD_AES_256_GCM" {
		return nil, fmt.Errorf("%w: unsupported resource encryption algorithm", domain.ErrNotifyValidation)
	}
	key := []byte(p.cfg.APIV3Key)
	if len(key) != 32 {
		return nil, fmt.Errorf("%w: invalid api v3 key length", domain.ErrNotifyValidation)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%w: init notification cipher", domain.ErrNotifyValidation)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("%w: init notification gcm", domain.ErrNotifyValidation)
	}
	ciphertext, err := base64.StdEncoding.DecodeString(envelope.Resource.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid notification ciphertext", domain.ErrNotifyValidation)
	}
	plain, err := gcm.Open(nil, []byte(envelope.Resource.Nonce), ciphertext, []byte(envelope.Resource.AssociatedData))
	if err != nil {
		return nil, fmt.Errorf("%w: notification decryption failed", domain.ErrNotifyValidation)
	}
	return plain, nil
}

// VerifyPaymentNotify 验签并解密微信支付回调，同时校验 appid/mchid 属于本商户配置。
func (p *Wechat) VerifyPaymentNotify(headers map[string]string, body []byte) (*WechatPaymentNotification, error) {
	plain, err := p.decryptNotifyResource(headers, body)
	if err != nil {
		return nil, err
	}
	var tx struct {
		AppID         string `json:"appid"`
		MchID         string `json:"mchid"`
		OutTradeNo    string `json:"out_trade_no"`
		TransactionID string `json:"transaction_id"`
		TradeState    string `json:"trade_state"`
		Amount        struct {
			Total int64 `json:"total"`
		} `json:"amount"`
	}
	if err := json.Unmarshal(plain, &tx); err != nil {
		return nil, fmt.Errorf("%w: invalid payment notification payload", domain.ErrNotifyValidation)
	}
	if tx.AppID != p.cfg.AppID || tx.MchID != p.cfg.MchID {
		return nil, fmt.Errorf("%w: notification appid/mchid does not match channel config", domain.ErrMerchantMismatch)
	}
	return &WechatPaymentNotification{
		AppID: tx.AppID, MchID: tx.MchID, OutTradeNo: tx.OutTradeNo, TransactionID: tx.TransactionID,
		TradeState: tx.TradeState, AmountFen: tx.Amount.Total,
	}, nil
}

// VerifyRefundNotify 验签并解密微信退款回调，同时校验 mchid 属于本商户配置。
func (p *Wechat) VerifyRefundNotify(headers map[string]string, body []byte) (*WechatRefundNotification, error) {
	plain, err := p.decryptNotifyResource(headers, body)
	if err != nil {
		return nil, err
	}
	var tx struct {
		MchID        string `json:"mchid"`
		OutTradeNo   string `json:"out_trade_no"`
		OutRefundNo  string `json:"out_refund_no"`
		RefundID     string `json:"refund_id"`
		RefundStatus string `json:"refund_status"`
		Amount       struct {
			Total  int64 `json:"total"`
			Refund int64 `json:"refund"`
		} `json:"amount"`
	}
	if err := json.Unmarshal(plain, &tx); err != nil {
		return nil, fmt.Errorf("%w: invalid refund notification payload", domain.ErrNotifyValidation)
	}
	if tx.MchID != p.cfg.MchID {
		return nil, fmt.Errorf("%w: refund notification mchid does not match channel config", domain.ErrMerchantMismatch)
	}
	return &WechatRefundNotification{
		MchID: tx.MchID, OutTradeNo: tx.OutTradeNo, OutRefundNo: tx.OutRefundNo, RefundID: tx.RefundID,
		RefundStatus: tx.RefundStatus, AmountTotalFen: tx.Amount.Total, AmountRefundFen: tx.Amount.Refund,
	}, nil
}
