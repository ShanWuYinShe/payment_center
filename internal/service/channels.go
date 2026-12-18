package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
)

const maxChannelPEMBytes = 16384

// WechatChannelInput 是配置微信渠道的 Admin 请求体；除非敏感元数据外所有字段均加密存储。
type WechatChannelInput struct {
	AppID                string `json:"app_id"`
	MchID                string `json:"mch_id"`
	SerialNo             string `json:"serial_no"`
	APIV3Key             string `json:"api_v3_key"`
	PrivateKeyPEM        string `json:"private_key_pem"`
	PlatformPublicKeyPEM string `json:"platform_public_key_pem"`
}

// ChannelMetadata 是渠道配置列表返回的元数据（不包含任何密钥/凭据密文）。
type ChannelMetadata struct {
	AppID        string    `json:"app_id"`
	Provider     string    `json:"provider"`
	ChannelAppID string    `json:"channel_app_id,omitempty"`
	MchID        string    `json:"mch_id,omitempty"`
	SerialNo     string    `json:"serial_no,omitempty"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func normalizeWechatChannelInput(in WechatChannelInput) (WechatChannelInput, error) {
	in.AppID = strings.TrimSpace(in.AppID)
	in.MchID = strings.TrimSpace(in.MchID)
	in.SerialNo = strings.TrimSpace(in.SerialNo)
	in.APIV3Key = strings.TrimSpace(in.APIV3Key)
	in.PrivateKeyPEM = strings.TrimSpace(in.PrivateKeyPEM)
	in.PlatformPublicKeyPEM = strings.TrimSpace(in.PlatformPublicKeyPEM)
	if in.AppID == "" || len(in.AppID) > 64 || in.MchID == "" || len(in.MchID) > 64 || in.SerialNo == "" || len(in.SerialNo) > 128 {
		return in, fmt.Errorf("%w: wechat app_id/mch_id/serial_no are required and within length limits", domain.ErrInvalidRequest)
	}
	if len([]byte(in.APIV3Key)) != 32 {
		return in, fmt.Errorf("%w: wechat api_v3_key must be exactly 32 bytes", domain.ErrInvalidRequest)
	}
	if in.PrivateKeyPEM == "" || in.PlatformPublicKeyPEM == "" || len(in.PrivateKeyPEM) > maxChannelPEMBytes || len(in.PlatformPublicKeyPEM) > maxChannelPEMBytes {
		return in, fmt.Errorf("%w: wechat private_key_pem and platform_public_key_pem are required and at most %d bytes", domain.ErrInvalidRequest, maxChannelPEMBytes)
	}
	if _, err := provider.NewWechat(provider.WechatConfig{
		AppID: in.AppID, MchID: in.MchID, SerialNo: in.SerialNo, APIV3Key: in.APIV3Key,
		PrivateKeyPEM: in.PrivateKeyPEM, PlatformPublicKeyPEM: in.PlatformPublicKeyPEM,
	}); err != nil {
		return in, fmt.Errorf("%w: %s", domain.ErrInvalidRequest, err.Error())
	}
	return in, nil
}

// ConfigureWechatChannel 校验并加密保存 app 的微信 H5 商户配置（upsert；app 必须 active）。
// 响应只含非敏感元数据，不会回显任何密钥或密文。
func (s *Service) ConfigureWechatChannel(ctx context.Context, appID string, in WechatChannelInput) (*ChannelMetadata, error) {
	app, err := s.store.GetApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if app.Status != domain.AppStatusActive {
		return nil, domain.ErrAppDisabled
	}
	if s.webhookCipher == nil {
		return nil, domain.ErrWebhookUnavailable
	}
	clean, err := normalizeWechatChannelInput(in)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(clean)
	if err != nil {
		return nil, err
	}
	ciphertext, err := s.webhookCipher.Encrypt(string(payload))
	if err != nil {
		return nil, err
	}
	rec, err := s.store.UpsertAppChannelConfig(ctx, appID, domain.ProviderWechat, ciphertext)
	if err != nil {
		return nil, err
	}
	return &ChannelMetadata{
		AppID: rec.AppID, Provider: rec.Provider, ChannelAppID: clean.AppID, MchID: clean.MchID,
		SerialNo: clean.SerialNo, Enabled: rec.Enabled, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
	}, nil
}

func (s *Service) channelMetadata(rec domain.AppChannelConfig) (*ChannelMetadata, error) {
	meta := &ChannelMetadata{AppID: rec.AppID, Provider: rec.Provider, Enabled: rec.Enabled, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt}
	if rec.Provider != domain.ProviderWechat {
		return meta, nil
	}
	if s.webhookCipher == nil {
		return nil, domain.ErrWebhookUnavailable
	}
	plain, err := s.webhookCipher.Decrypt(rec.ConfigCiphertext)
	if err != nil {
		return nil, fmt.Errorf("%w: channel configuration unreadable", domain.ErrProviderUnavailable)
	}
	var in WechatChannelInput
	if err := json.Unmarshal([]byte(plain), &in); err != nil {
		return nil, fmt.Errorf("%w: channel configuration invalid", domain.ErrProviderUnavailable)
	}
	meta.ChannelAppID, meta.MchID, meta.SerialNo = in.AppID, in.MchID, in.SerialNo
	return meta, nil
}

// ListChannels 返回 app 已配置渠道的非敏感元数据。
func (s *Service) ListChannels(ctx context.Context, appID string) ([]ChannelMetadata, error) {
	recs, err := s.store.ListAppChannelConfigs(ctx, appID)
	if err != nil {
		return nil, err
	}
	out := make([]ChannelMetadata, 0, len(recs))
	for _, rec := range recs {
		meta, err := s.channelMetadata(rec)
		if err != nil {
			return nil, err
		}
		out = append(out, *meta)
	}
	return out, nil
}

// RemoveChannel 删除 app 的渠道配置；仅支持当前已接入的渠道，幂等。
func (s *Service) RemoveChannel(ctx context.Context, appID, providerName string) error {
	providerName = strings.ToLower(strings.TrimSpace(providerName))
	if providerName != domain.ProviderWechat {
		return fmt.Errorf("%w: provider %q is not supported", domain.ErrInvalidProvider, providerName)
	}
	return s.store.DeleteAppChannelConfig(ctx, appID, providerName)
}

func (s *Service) callbackURL(appID, kind string) string {
	return strings.TrimRight(s.publicBaseURL, "/") + "/v1/callbacks/wechat/" + appID + "/" + kind
}

func (s *Service) wechatConfigForApp(ctx context.Context, appID string) (*provider.WechatConfig, error) {
	if s.webhookCipher == nil {
		return nil, domain.ErrProviderUnavailable
	}
	rec, err := s.store.GetAppChannelConfig(ctx, appID, domain.ProviderWechat)
	if errors.Is(err, domain.ErrChannelNotFound) {
		return nil, domain.ErrProviderUnavailable
	}
	if err != nil {
		return nil, err
	}
	if !rec.Enabled {
		return nil, domain.ErrProviderUnavailable
	}
	plain, err := s.webhookCipher.Decrypt(rec.ConfigCiphertext)
	if err != nil {
		return nil, fmt.Errorf("%w: channel configuration unreadable", domain.ErrProviderUnavailable)
	}
	var in WechatChannelInput
	if err := json.Unmarshal([]byte(plain), &in); err != nil {
		return nil, fmt.Errorf("%w: channel configuration invalid", domain.ErrProviderUnavailable)
	}
	return &provider.WechatConfig{
		AppID: in.AppID, MchID: in.MchID, SerialNo: in.SerialNo, APIV3Key: in.APIV3Key,
		PrivateKeyPEM: in.PrivateKeyPEM, PlatformPublicKeyPEM: in.PlatformPublicKeyPEM,
		NotifyURL: s.callbackURL(appID, "payment"), RefundNotifyURL: s.callbackURL(appID, "refund"),
		APIBase: s.wechatAPIBase,
	}, nil
}

func (s *Service) wechatProviderForApp(ctx context.Context, appID string) (*provider.Wechat, error) {
	cfg, err := s.wechatConfigForApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	p, err := provider.NewWechat(*cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: wechat channel configuration invalid", domain.ErrProviderUnavailable)
	}
	return p, nil
}

func (s *Service) providerForApp(ctx context.Context, appID, name string) (provider.Provider, error) {
	if p, ok := s.providers[name]; ok {
		return p, nil
	}
	if name == domain.ProviderWechat {
		return s.wechatProviderForApp(ctx, appID)
	}
	return nil, domain.ErrInvalidProvider
}

func (s *Service) supportsProvider(name string) bool {
	if name == domain.ProviderWechat {
		return true
	}
	_, ok := s.providers[name]
	return ok
}
