package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// CreateApp 创建租户 app；app_id 已存在返回 ErrAppExists。
func (s *Store) CreateApp(ctx context.Context, appID, name string) (*domain.App, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	app := &domain.App{ID: appID, Name: name, Status: domain.AppStatusActive, CreatedAt: s.now()}
	tag, err := s.pool.Exec(ctx, `INSERT INTO apps (app_id, name, status, created_at) VALUES ($1,$2,$3,$4) ON CONFLICT (app_id) DO NOTHING`,
		app.ID, app.Name, app.Status, app.CreatedAt)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, domain.ErrAppExists
	}
	return app, nil
}

// GetApp 读取 app；不存在返回 ErrAppNotFound。
func (s *Store) GetApp(ctx context.Context, appID string) (*domain.App, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	var app domain.App
	err := s.pool.QueryRow(ctx, `SELECT app_id, name, status, created_at FROM apps WHERE app_id=$1`, appID).
		Scan(&app.ID, &app.Name, &app.Status, &app.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAppNotFound
	}
	if err != nil {
		return nil, err
	}
	return &app, nil
}

// CreateAPIKey 为 app 保存一把 API Key 的元数据与 secret 哈希（明文 secret 只在签发时返回一次）。
func (s *Store) CreateAPIKey(ctx context.Context, appID, keyID, secretHash string) (*domain.APIKey, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.GetApp(ctx, appID); err != nil {
		return nil, err
	}
	key := &domain.APIKey{KeyID: keyID, AppID: appID, SecretHash: secretHash, CreatedAt: s.now()}
	tag, err := s.pool.Exec(ctx, `INSERT INTO app_api_keys (key_id, app_id, secret_hash, created_at) VALUES ($1,$2,$3,$4) ON CONFLICT (key_id) DO NOTHING`,
		key.KeyID, key.AppID, key.SecretHash, key.CreatedAt)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, domain.ErrKeyExists
	}
	return key, nil
}

// GetAPIKey 按 key_id 查 API Key；不存在返回 ErrUnauthorized（不向外区分 key 不存在）。
func (s *Store) GetAPIKey(ctx context.Context, keyID string) (*domain.APIKey, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	var key domain.APIKey
	err := s.pool.QueryRow(ctx, `SELECT key_id, app_id, secret_hash, created_at, revoked_at FROM app_api_keys WHERE key_id=$1`, keyID).
		Scan(&key.KeyID, &key.AppID, &key.SecretHash, &key.CreatedAt, &key.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	return &key, nil
}

// ListApps 按 app_id 升序返回全部租户。
func (s *Store) ListApps(ctx context.Context) ([]domain.App, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT app_id, name, status, created_at FROM apps ORDER BY app_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	apps := make([]domain.App, 0)
	for rows.Next() {
		var app domain.App
		if err := rows.Scan(&app.ID, &app.Name, &app.Status, &app.CreatedAt); err != nil {
			return nil, err
		}
		apps = append(apps, app)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return apps, nil
}

// SetAppStatus 设置 app 状态（active/disabled）；不存在返回 ErrAppNotFound。
func (s *Store) SetAppStatus(ctx context.Context, appID, status string) (*domain.App, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	var app domain.App
	err := s.pool.QueryRow(ctx, `UPDATE apps SET status=$2 WHERE app_id=$1 RETURNING app_id, name, status, created_at`, appID, status).
		Scan(&app.ID, &app.Name, &app.Status, &app.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAppNotFound
	}
	if err != nil {
		return nil, err
	}
	return &app, nil
}

// ListAPIKeys 返回 app 的全部 API Key 元数据（按创建时间倒序）；app 不存在返回 ErrAppNotFound。
func (s *Store) ListAPIKeys(ctx context.Context, appID string) ([]domain.APIKey, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.GetApp(ctx, appID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT key_id, app_id, secret_hash, created_at, revoked_at FROM app_api_keys WHERE app_id=$1 ORDER BY created_at DESC, key_id ASC`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := make([]domain.APIKey, 0)
	for rows.Next() {
		var key domain.APIKey
		if err := rows.Scan(&key.KeyID, &key.AppID, &key.SecretHash, &key.CreatedAt, &key.RevokedAt); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return keys, nil
}

// RevokeAPIKey 吊销 app 内指定 API Key；重复吊销幂等并保留首次 revoked_at。
// app 不存在返回 ErrAppNotFound，key 不存在或不属于该 app 返回 ErrKeyNotFound。
func (s *Store) RevokeAPIKey(ctx context.Context, appID, keyID string) (*domain.APIKey, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.GetApp(ctx, appID); err != nil {
		return nil, err
	}
	var key domain.APIKey
	err := s.pool.QueryRow(ctx, `UPDATE app_api_keys SET revoked_at = COALESCE(revoked_at, $3) WHERE app_id=$1 AND key_id=$2
		RETURNING key_id, app_id, secret_hash, created_at, revoked_at`, appID, keyID, s.now()).
		Scan(&key.KeyID, &key.AppID, &key.SecretHash, &key.CreatedAt, &key.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	return &key, nil
}
