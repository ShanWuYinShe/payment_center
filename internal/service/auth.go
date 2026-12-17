package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// AuthenticateAPIKey 校验 `Authorization: Bearer pc_<key_id>.<secret>`；失败统一返回 ErrUnauthorized。
// key_id 只用于定位，secret 以 SHA-256 哈希常量时间比较；不记录凭据明文。
func (s *Service) AuthenticateAPIKey(ctx context.Context, raw string) (*domain.App, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "pc_") {
		return nil, domain.ErrUnauthorized
	}
	rest := strings.TrimPrefix(raw, "pc_")
	idx := strings.IndexByte(rest, '.')
	if idx <= 0 || idx == len(rest)-1 {
		return nil, domain.ErrUnauthorized
	}
	keyID, secret := rest[:idx], rest[idx+1:]
	if strings.Contains(secret, ".") {
		return nil, domain.ErrUnauthorized
	}
	key, err := s.store.GetAPIKey(ctx, keyID)
	if errors.Is(err, domain.ErrUnauthorized) {
		return nil, domain.ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if key.RevokedAt != nil {
		return nil, domain.ErrUnauthorized
	}
	app, err := s.store.GetApp(ctx, key.AppID)
	if errors.Is(err, domain.ErrAppNotFound) {
		return nil, domain.ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if app.Status != domain.AppStatusActive {
		return nil, domain.ErrUnauthorized
	}
	sum := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(key.SecretHash)) != 1 {
		return nil, domain.ErrUnauthorized
	}
	return app, nil
}
