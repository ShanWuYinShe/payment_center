package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// UpsertAppChannelConfig 为 app 保存（或替换）某个渠道的加密商户配置并启用；app 不存在返回 ErrAppNotFound。
func (s *Store) UpsertAppChannelConfig(ctx context.Context, appID, provider, configCiphertext string) (*domain.AppChannelConfig, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.GetApp(ctx, appID); err != nil {
		return nil, err
	}
	now := s.now()
	var c domain.AppChannelConfig
	err := s.pool.QueryRow(ctx, `INSERT INTO app_channel_configs (app_id, provider, config_ciphertext, enabled, created_at, updated_at)
		VALUES ($1,$2,$3,true,$4,$4)
		ON CONFLICT (app_id, provider) DO UPDATE SET config_ciphertext=EXCLUDED.config_ciphertext,
			enabled=true, updated_at=EXCLUDED.updated_at
		RETURNING app_id, provider, config_ciphertext, enabled, created_at, updated_at`,
		appID, provider, configCiphertext, now).
		Scan(&c.AppID, &c.Provider, &c.ConfigCiphertext, &c.Enabled, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// GetAppChannelConfig 读取 app 某渠道配置（含密文，仅供服务端/适配器使用）；不存在返回 ErrChannelNotFound。
func (s *Store) GetAppChannelConfig(ctx context.Context, appID, provider string) (*domain.AppChannelConfig, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	var c domain.AppChannelConfig
	err := s.pool.QueryRow(ctx, `SELECT app_id, provider, config_ciphertext, enabled, created_at, updated_at FROM app_channel_configs WHERE app_id=$1 AND provider=$2`, appID, provider).
		Scan(&c.AppID, &c.Provider, &c.ConfigCiphertext, &c.Enabled, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrChannelNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// ListAppChannelConfigs 返回 app 全部渠道配置（按 provider 升序）；app 不存在返回 ErrAppNotFound。
func (s *Store) ListAppChannelConfigs(ctx context.Context, appID string) ([]domain.AppChannelConfig, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.GetApp(ctx, appID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT app_id, provider, config_ciphertext, enabled, created_at, updated_at FROM app_channel_configs WHERE app_id=$1 ORDER BY provider ASC`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.AppChannelConfig, 0)
	for rows.Next() {
		var c domain.AppChannelConfig
		if err := rows.Scan(&c.AppID, &c.Provider, &c.ConfigCiphertext, &c.Enabled, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteAppChannelConfig 删除 app 的渠道配置；未配置时幂等返回 nil，app 不存在返回 ErrAppNotFound。
func (s *Store) DeleteAppChannelConfig(ctx context.Context, appID, provider string) error {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.GetApp(ctx, appID); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM app_channel_configs WHERE app_id=$1 AND provider=$2`, appID, provider)
	return err
}
