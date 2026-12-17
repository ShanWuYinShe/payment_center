package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store 是 payment_center 的 PostgreSQL 持久层。所有金额/状态变更在事务中完成。
type Store struct {
	pool         *pgxpool.Pool
	now          func() time.Time
	queryTimeout time.Duration
}

// Open 连接 PostgreSQL，校验连通并执行迁移。
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	return OpenConfig(ctx, cfg)
}

// OpenConfig 与 Open 相同，但接受调用方提供的连接池配置（测试可用它设置 search_path）。
func OpenConfig(ctx context.Context, cfg *pgxpool.Config) (*Store, error) {
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if err := migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool, now: time.Now}, nil
}

// Close 释放连接池。
func (s *Store) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

// Pool 返回底层连接池（仅测试与运维探针使用）。
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// SetQueryTimeout 设置单次数据库操作超时（默认 5s）；集成测试经隧道运行时可放宽。
func (s *Store) SetQueryTimeout(d time.Duration) { s.queryTimeout = d }

func (s *Store) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	d := s.queryTimeout
	if d <= 0 {
		d = 5 * time.Second
	}
	return context.WithTimeout(ctx, d)
}
