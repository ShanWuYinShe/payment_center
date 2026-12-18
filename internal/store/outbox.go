package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

// OutboxFilter 是 outbox 管理查询的过滤条件（空字符串表示不过滤）。
type OutboxFilter struct {
	AppID       string
	Status      string
	EventType   string
	AggregateID string
	BeforeID    int64
	Limit       int
}

const outboxRecordCols = `id, event_id, app_id, event_type, aggregate_id, payload::text, status, attempts,
	next_attempt_at, last_error, created_at, delivered_at, replay_count, last_replayed_at`

func scanOutboxRecord(row pgx.Row) (*domain.OutboxEventRecord, error) {
	var rec domain.OutboxEventRecord
	var payload string
	err := row.Scan(&rec.ID, &rec.EventID, &rec.AppID, &rec.EventType, &rec.AggregateID, &payload,
		&rec.Status, &rec.Attempts, &rec.NextAttemptAt, &rec.LastError, &rec.CreatedAt, &rec.DeliveredAt,
		&rec.ReplayCount, &rec.LastReplayedAt)
	if err != nil {
		return nil, err
	}
	rec.Payload = json.RawMessage(payload)
	return &rec, nil
}

// ListOutboxEvents 按 id 倒序返回 outbox 事件页；多取一行用于计算 hasMore。
func (s *Store) ListOutboxEvents(ctx context.Context, f OutboxFilter) ([]domain.OutboxEventRecord, bool, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	args := make([]any, 0, 6)
	where := make([]string, 0, 5)
	add := func(clause string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(clause, len(args)))
	}
	if f.AppID != "" {
		add("app_id=$%d", f.AppID)
	}
	if f.Status != "" {
		add("status=$%d", f.Status)
	}
	if f.EventType != "" {
		add("event_type=$%d", f.EventType)
	}
	if f.AggregateID != "" {
		add("aggregate_id=$%d", f.AggregateID)
	}
	if f.BeforeID > 0 {
		add("id<$%d", f.BeforeID)
	}
	query := "SELECT " + outboxRecordCols + " FROM outbox_events"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY id DESC LIMIT $%d", len(args)+1)
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	records := make([]domain.OutboxEventRecord, 0, limit+1)
	for rows.Next() {
		rec, err := scanOutboxRecord(rows)
		if err != nil {
			return nil, false, err
		}
		records = append(records, *rec)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(records) > limit
	if hasMore {
		records = records[:limit]
	}
	return records, hasMore, nil
}

// ReplayOutboxEvent 把 dead 事件人工重置为 pending：保留 event_id/payload，清空 attempts/last_error/delivered_at，
// 重置 next_attempt_at=now 并累加 replay_count/last_replayed_at；非 dead 返回 ErrOutboxNotReplayable。
// 行锁保证并发重放仅一个成功；至少一次语义与消费方按 event_id 幂等仍然适用。
func (s *Store) ReplayOutboxEvent(ctx context.Context, eventID string, now time.Time) (*domain.OutboxEventRecord, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM outbox_events WHERE event_id=$1 FOR UPDATE`, eventID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrOutboxEventNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != domain.OutboxStatusDead {
		return nil, domain.ErrOutboxNotReplayable
	}
	record, err := scanOutboxRecord(tx.QueryRow(ctx, `UPDATE outbox_events
		SET status=$2, attempts=0, next_attempt_at=$3, last_error='', delivered_at=NULL,
			replay_count=replay_count+1, last_replayed_at=$3
		WHERE event_id=$1
		RETURNING `+outboxRecordCols, eventID, domain.OutboxStatusPending, now))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return record, nil
}
