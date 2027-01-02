package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"
)

// The reservation and the actual write commit together. A competing insert
// waits for the first transaction, including rollback on a failed write.
type scheduleRequest struct {
	uid            int
	operation, key string
}

func (r scheduleRequest) reserve(ctx context.Context, tx *sqlx.Tx, payload any) (int64, bool, error) {
	if r.key == "" {
		return 0, false, nil
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, false, err
	}
	hash := sha256.Sum256(data)
	_, err = tx.ExecContext(ctx, "INSERT INTO schedule_write_request(user_id,operation,request_key,payload_hash) VALUES(?,?,?,?)", r.uid, r.operation, r.key, hash[:])
	var duplicate *mysql.MySQLError
	if !errors.As(err, &duplicate) || duplicate.Number != 1062 {
		return 0, false, err
	}
	var id int64
	err = tx.GetContext(ctx, &id, "SELECT result_id FROM schedule_write_request WHERE user_id=? AND operation=? AND request_key=? AND payload_hash=? FOR SHARE", r.uid, r.operation, r.key, hash[:])
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("%w: 重试内容已改变，请重新提交", ErrScheduleRule)
	}
	return id, true, err
}

func (r scheduleRequest) finish(ctx context.Context, tx *sqlx.Tx, id int64) error {
	if r.key != "" {
		if _, err := tx.ExecContext(ctx, "UPDATE schedule_write_request SET result_id=? WHERE user_id=? AND operation=? AND request_key=?", id, r.uid, r.operation, r.key); err != nil {
			return err
		}
	}
	return tx.Commit()
}
