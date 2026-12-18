package service

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

const maxWebhookErrorRunes = 500

// WebhookCipher 用 AES-256-GCM 加密保存每个 app 的 Webhook 签名密钥。
type WebhookCipher struct {
	aead cipher.AEAD
}

// NewWebhookCipher 从 32 字节（64 位十六进制）主密钥构造加解密器。
func NewWebhookCipher(keyHex string) (*WebhookCipher, error) {
	key, err := hex.DecodeString(strings.TrimSpace(keyHex))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("webhook encryption key must be 64 hex characters (32 bytes)")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init webhook cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init webhook gcm: %w", err)
	}
	return &WebhookCipher{aead: aead}, nil
}

func (c *WebhookCipher) Encrypt(plaintext string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (c *WebhookCipher) Decrypt(encoded string) (string, error) {
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode webhook secret: %w", err)
	}
	ns := c.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("webhook secret ciphertext too short")
	}
	plain, err := c.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", errors.New("decrypt webhook secret failed")
	}
	return string(plain), nil
}

// IssuedWebhook 是设置/轮换 Webhook 后的响应；secret 明文只在本响应出现一次。
type IssuedWebhook struct {
	AppID     string    `json:"app_id"`
	URL       string    `json:"url"`
	Secret    string    `json:"secret"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func validateWebhookURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || strings.Contains(raw, "#") {
		return "", fmt.Errorf("%w: url is required, at most 2048 bytes and must not contain a fragment", domain.ErrInvalidRequest)
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("%w: url is invalid", domain.ErrInvalidRequest)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u.String(), nil
	case "http":
		host := strings.ToLower(u.Hostname())
		if host == "localhost" {
			return u.String(), nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return u.String(), nil
		}
	}
	return "", fmt.Errorf("%w: webhook url must use https (http is allowed only for loopback hosts)", domain.ErrInvalidRequest)
}

// ConfigureWebhook 为 app 设置或替换 Webhook URL，并轮换签名密钥（只返回一次明文 secret）。
// 本迭代每个 app 仅一个启用中的 Webhook 端点；重复调用会替换 URL 并生成新 secret。
func (s *Service) ConfigureWebhook(ctx context.Context, appID, rawURL string) (*IssuedWebhook, error) {
	if s.webhookCipher == nil {
		return nil, domain.ErrWebhookUnavailable
	}
	app, err := s.store.GetApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if app.Status != domain.AppStatusActive {
		return nil, domain.ErrAppDisabled
	}
	endpointURL, err := validateWebhookURL(rawURL)
	if err != nil {
		return nil, err
	}
	secret := "whsec_" + randomHex(32)
	ciphertext, err := s.webhookCipher.Encrypt(secret)
	if err != nil {
		return nil, err
	}
	ep, err := s.store.UpsertWebhookEndpoint(ctx, appID, endpointURL, ciphertext)
	if err != nil {
		return nil, err
	}
	return &IssuedWebhook{AppID: ep.AppID, URL: ep.URL, Secret: secret, CreatedAt: ep.CreatedAt, UpdatedAt: ep.UpdatedAt}, nil
}

// RemoveWebhook 删除 app 的 Webhook 配置（之后不再入队事件；已入队未投递事件会由 worker 标记 dead）。
func (s *Service) RemoveWebhook(ctx context.Context, appID string) error {
	return s.store.DeleteWebhookEndpoint(ctx, appID)
}

// SignWebhook 计算 Webhook 签名：hex(HMAC-SHA256(secret, timestamp + "." + payload))。
func SignWebhook(secret, timestamp string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

func defaultWebhookBackoff(attempt int) time.Duration {
	switch attempt {
	case 1:
		return time.Minute
	case 2:
		return 5 * time.Minute
	case 3:
		return 30 * time.Minute
	case 4:
		return 2 * time.Hour
	case 5:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func (s *Service) deliverWebhook(ctx context.Context, endpointURL, secret string, ev domain.OutboxEvent) error {
	timestamp := strconv.FormatInt(s.now().Unix(), 10)
	signature := SignWebhook(secret, timestamp, ev.Payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(ev.Payload))
	if err != nil {
		return fmt.Errorf("build webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "payment_center-webhook/1")
	req.Header.Set("X-Pay-Event-Id", ev.EventID)
	req.Header.Set("X-Pay-Timestamp", timestamp)
	req.Header.Set("X-Pay-Signature", signature)
	resp, err := s.webhookClient.Do(req)
	if err != nil {
		return fmt.Errorf("webhook request failed: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook endpoint returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// ProcessDueWebhooks 领取并投递当前到期事件，返回本次处理的事件数。
// 至少一次投递：崩溃/超时可能重投，消费方必须以 event_id 幂等。
func (s *Service) ProcessDueWebhooks(ctx context.Context) (processed int, err error) {
	if s.webhookCipher == nil {
		return 0, domain.ErrWebhookUnavailable
	}
	events, err := s.store.ClaimDueWebhookEvents(ctx, s.now(), 20, s.webhookLease)
	if err != nil {
		return 0, err
	}
	for _, ev := range events {
		processed++
		ep, err := s.store.GetWebhookEndpoint(ctx, ev.AppID)
		if errors.Is(err, domain.ErrWebhookNotFound) {
			_ = s.store.MarkWebhookDead(ctx, ev.EventID, "webhook endpoint missing")
			continue
		}
		if err != nil {
			return processed - 1, err
		}
		if !ep.Enabled {
			_ = s.store.MarkWebhookDead(ctx, ev.EventID, "webhook endpoint disabled")
			continue
		}
		secret, err := s.webhookCipher.Decrypt(ep.SecretCiphertext)
		if err != nil {
			_ = s.store.MarkWebhookDead(ctx, ev.EventID, "webhook secret decrypt failed")
			continue
		}
		deliveryErr := s.deliverWebhook(ctx, ep.URL, secret, ev)
		if deliveryErr == nil {
			if err := s.store.MarkWebhookDelivered(ctx, ev.EventID, s.now()); err != nil {
				log.Printf("[webhook] mark delivered failed event=%s app=%s err=%v", ev.EventID, ev.AppID, err)
				return processed - 1, err
			}
			continue
		}
		msg := truncateRunes(deliveryErr.Error(), maxWebhookErrorRunes)
		nextAttemptAt := s.now().Add(s.webhookBackoff(ev.Attempts + 1))
		attempts, dead, err := s.store.MarkWebhookRetry(ctx, ev.EventID, msg, nextAttemptAt, s.webhookMaxAttempts)
		if err != nil {
			log.Printf("[webhook] mark retry failed event=%s app=%s err=%v", ev.EventID, ev.AppID, err)
			return processed - 1, err
		}
		log.Printf("[webhook] delivery failed event=%s app=%s attempts=%d dead=%v err=%s", ev.EventID, ev.AppID, attempts, dead, msg)
	}
	return processed, nil
}

// RunWebhookWorker 周期性处理 outbox，直到 ctx 取消；供 main 的后台 goroutine 调用。
func (s *Service) RunWebhookWorker(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.ProcessDueWebhooks(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("[webhook] worker error: %v", err)
			}
		}
	}
}
