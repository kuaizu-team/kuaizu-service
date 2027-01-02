package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/kuaizu-team/kuaizu-service/internal/models"
)

// SubscribeConfigRepository handles subscribe database operations
type SubscribeConfigRepository struct {
	db *sqlx.DB
}

// NewSubscribeConfigRepository creates a new SubscribeConfigRepository
func NewSubscribeConfigRepository(db *sqlx.DB) *SubscribeConfigRepository {
	return &SubscribeConfigRepository{db: db}
}

// GetByUserIDAndBizKey retrieves a subscribe config by user_id and biz_key
func (r *SubscribeConfigRepository) GetByUserIDAndBizKey(ctx context.Context, userID int, bizKey string) (*models.SubscribeConfig, error) {
	query := `
		SELECT id, user_id, biz_key, status, created_at, updated_at
		FROM subscribe
		WHERE user_id = ? AND biz_key = ?
	`

	var config models.SubscribeConfig
	if err := r.db.QueryRowxContext(ctx, query, userID, bizKey).StructScan(&config); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("query subscribe config by biz_key: %w", err)
	}

	return &config, nil
}

// ListByUserID retrieves all subscribe configs for a user
func (r *SubscribeConfigRepository) ListByUserID(ctx context.Context, userID int) ([]models.SubscribeConfig, error) {
	query := `
		SELECT id, user_id, biz_key, status, created_at, updated_at
		FROM subscribe
		WHERE user_id = ?
		ORDER BY created_at DESC
	`

	var configs []models.SubscribeConfig
	if err := r.db.SelectContext(ctx, &configs, query, userID); err != nil {
		return nil, fmt.Errorf("query subscribe configs: %w", err)
	}

	return configs, nil
}

func (r *SubscribeConfigRepository) ListAcceptedUserIDsByBizKey(ctx context.Context, bizKey string, limit int, afterUserID int) ([]int, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	if afterUserID < 0 {
		afterUserID = 0
	}
	query := `
		SELECT user_id
		FROM subscribe
		WHERE biz_key = ? AND status IN (?, ?) AND user_id > ?
		ORDER BY user_id ASC
		LIMIT ?
	`
	var ids []int
	if err := r.db.SelectContext(ctx, &ids, query, bizKey, models.SubscribeStatusAccept, models.SubscribeStatusAlways, afterUserID, limit); err != nil {
		return nil, fmt.Errorf("list accepted subscribe users: %w", err)
	}
	return ids, nil
}

func (r *SubscribeConfigRepository) UpsertWithHistory(ctx context.Context, config *models.SubscribeConfig, templateID, result, source string) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin subscribe status transaction: %w", err)
	}
	defer tx.Rollback()

	if config.RequestKey != "" && source == "client_sync" && (config.BizKey == ScheduleBooking || config.BizKey == ScheduleReminder) {
		request := scheduleRequest{config.UserID, config.BizKey, config.RequestKey}
		if _, replay, err := request.reserve(ctx, tx, result); err != nil || replay {
			return err
		}
	}

	// Serialize with client_sync on the same subscription row. A delayed 43101
	// cannot revoke grants accepted after this send started, even in the same second.
	var newer, available int64
	if source == "wechat_send" && result == "reject" && (config.BizKey == ScheduleReminder || config.BizKey == ScheduleBooking) {
		var id int64
		if err := tx.GetContext(ctx, &id, "SELECT id FROM subscribe WHERE user_id=? AND biz_key=? FOR UPDATE", config.UserID, config.BizKey); err != nil && err != sql.ErrNoRows {
			return err
		}
		// Lock before taking the read snapshot so concurrent debits cannot be missed.
		if err := tx.GetContext(ctx, &id, "SELECT rejected_through FROM schedule_reminder_quota WHERE user_id=? AND biz_key=? FOR UPDATE", config.UserID, config.BizKey); err != nil && err != sql.ErrNoRows {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*),COUNT(*)-COUNT(e.delivery_id)"+reminderGrants+" AND h.id>?", config.UserID, config.BizKey, config.GrantID).Scan(&newer, &available); err != nil {
			return err
		}
	}
	if newer == 0 {
		if _, err := tx.NamedExecContext(ctx, `
		INSERT INTO subscribe (user_id, biz_key, status)
		VALUES (:user_id, :biz_key, :status)
		ON DUPLICATE KEY UPDATE
			status = VALUES(status),
			updated_at = CURRENT_TIMESTAMP
	`, config); err != nil {
			return fmt.Errorf("upsert subscribe config: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO wx_subscribe_status_history
			(user_id, biz_key, template_id, result, status, source)
		VALUES (?, ?, ?, ?, ?, ?)
	`, config.UserID, config.BizKey, templateID, result, config.Status, source); err != nil {
		return fmt.Errorf("record subscribe status history: %w", err)
	}
	if config.BizKey == ScheduleBooking || config.BizKey == ScheduleReminder {
		if source == "client_sync" && result == "accept" {
			_, err = tx.ExecContext(ctx, "INSERT INTO schedule_reminder_quota(user_id,biz_key,remaining) VALUES(?,?,1) ON DUPLICATE KEY UPDATE remaining=remaining+1", config.UserID, config.BizKey)
		} else if source == "wechat_send" && result == "reject" {
			_, err = tx.ExecContext(ctx, `UPDATE schedule_reminder_quota SET remaining=LEAST(remaining,?),
 rejected_through=GREATEST(rejected_through,?) WHERE user_id=? AND biz_key=?`, available, config.GrantID, config.UserID, config.BizKey)
		}
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit subscribe status transaction: %w", err)
	}
	return nil
}

// UpdateStatus updates the status of a subscribe config
func (r *SubscribeConfigRepository) UpdateStatus(ctx context.Context, userID int, bizKey string, status models.SubscribeStatus) error {
	query := `
		UPDATE subscribe
		SET status = ?, updated_at = CURRENT_TIMESTAMP
		WHERE user_id = ? AND biz_key = ?
	`

	_, err := r.db.ExecContext(ctx, query, status, userID, bizKey)
	if err != nil {
		return fmt.Errorf("update subscribe config status: %w", err)
	}

	return nil
}
