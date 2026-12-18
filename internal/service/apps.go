package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// ListApps 返回全部租户（按 app_id 升序）。
func (s *Service) ListApps(ctx context.Context) ([]domain.App, error) {
	return s.store.ListApps(ctx)
}

// GetApp 读取单个租户；不存在返回 ErrAppNotFound。
func (s *Service) GetApp(ctx context.Context, appID string) (*domain.App, error) {
	return s.store.GetApp(ctx, appID)
}

// SetAppStatus 设置 app 为 active 或 disabled；禁用后该 app 的所有 API Key 认证失败且不可签发新 key。
func (s *Service) SetAppStatus(ctx context.Context, appID, status string) (*domain.App, error) {
	status = strings.TrimSpace(status)
	if status != domain.AppStatusActive && status != domain.AppStatusDisabled {
		return nil, fmt.Errorf("%w: status must be active or disabled", domain.ErrInvalidRequest)
	}
	return s.store.SetAppStatus(ctx, appID, status)
}

// ListAPIKeys 返回 app 的 API Key 元数据（不含 secret 明文或哈希）。
func (s *Service) ListAPIKeys(ctx context.Context, appID string) ([]domain.APIKey, error) {
	return s.store.ListAPIKeys(ctx, appID)
}

// RevokeAPIKey 吊销 app 内指定 API Key；重复调用幂等并保留首次 revoked_at。
func (s *Service) RevokeAPIKey(ctx context.Context, appID, keyID string) (*domain.APIKey, error) {
	return s.store.RevokeAPIKey(ctx, appID, keyID)
}
