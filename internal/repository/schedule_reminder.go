package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/kuaizu-team/kuaizu-service/internal/models"
)

const (
	ScheduleBooking  = "MSG_SCHEDULE_BOOKING"
	ScheduleReminder = "MSG_SCHEDULE_REMINDER"
)

func (r *ScheduleRepository) ReminderCounts(ctx context.Context, uid int) (map[string]int64, error) {
	var rows []struct {
		Key       string `db:"biz_key"`
		Remaining int64
	}
	if err := r.db.SelectContext(ctx, &rows, "SELECT biz_key,remaining FROM schedule_reminder_quota WHERE user_id=?", uid); err != nil {
		return nil, err
	}
	counts := map[string]int64{ScheduleBooking: 0, ScheduleReminder: 0}
	for _, row := range rows {
		counts[row.Key] = row.Remaining
	}
	return counts, nil
}

func reminderText(value, fallback string) string {
	value = strings.Join(strings.Fields(value), " ")
	if value == "" {
		return fallback
	}
	if chars := []rune(value); len(chars) > 20 {
		return string(chars[:20])
	}
	return value
}

func reminderSlot(item models.Schedule) string {
	if item.AllDay {
		return item.Date + " all"
	}
	return item.Date + " " + *item.Time
}

func reminderData(item models.Schedule) map[string]string {
	start, end := "00:00", "23:59"
	if !item.AllDay {
		start = *item.Time
		end = start
		if item.EndTime != nil {
			end = *item.EndTime
		}
	}
	remark := reminderText(item.Notes, "点击查看日程")
	return map[string]string{"title": reminderText(item.Title, "日程"), "start": start, "end": end, "remark": remark}
}

// The quota row serializes reservations, refunds and rejections. Use the newest
// unspent grant so a late refusal can distinguish spent top-ups from unused ones.
const reminderGrants = ` FROM wx_subscribe_status_history h
 JOIN schedule_reminder_quota q ON q.user_id=h.user_id AND q.biz_key=h.biz_key AND h.id>q.rejected_through
 LEFT JOIN schedule_reminder_event e ON e.grant_id=h.id AND e.refunded=0
 WHERE h.user_id=? AND h.biz_key=? AND h.source='client_sync' AND h.result='accept'`

// Reserve one grant, the unique occurrence and its durable outbox entry atomically.
func queueScheduleReminder(ctx context.Context, tx *sqlx.Tx, uid int, item models.Schedule, creator int) (int64, error) {
	key := ScheduleReminder
	if creator != 0 {
		key = ScheduleBooking
	}
	res, err := tx.ExecContext(ctx, `UPDATE schedule_reminder_quota q JOIN user u ON u.id=q.user_id AND u.user_status=0
 SET q.remaining=q.remaining-1 WHERE q.user_id=? AND q.biz_key=? AND q.remaining>0`, uid, key)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	data := reminderData(item)
	if creator != 0 {
		var name string
		if err := tx.GetContext(ctx, &name, "SELECT COALESCE(nickname,'') FROM user WHERE id=?", creator); err != nil {
			return 0, err
		}
		data["person"] = reminderText(name, "好友")
		data["remark"] = item.Date + " 共同日程"
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	path := "pages/schedule/schedule?date=" + item.Date
	id, err := CreateWxSubscribeDeliveryTx(ctx, tx, &models.WxSubscribeDelivery{UserID: uid, BizKey: key, BusinessData: string(payload), PagePath: &path, Status: models.WxSubscribeDeliveryPending})
	if err != nil {
		return 0, err
	}
	var grantID int64
	if err := tx.GetContext(ctx, &grantID, "SELECT COALESCE(MAX(h.id),0)"+reminderGrants+" AND e.delivery_id IS NULL", uid, key); err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO schedule_reminder_event(schedule_id,biz_key,slot,delivery_id,grant_id) VALUES(?,?,?,?,?)", item.ID, key, reminderSlot(item), id, grantID)
	return id, err
}

// Schedule dates are Shanghai wall time. Check both days across midnight.
const reminderDue = `s.completed=0 AND s.schedule_date BETWEEN DATE(?) AND DATE(DATE_ADD(?,INTERVAL 30 MINUTE))
 AND ((s.all_day=1 AND TIMESTAMP(s.schedule_date,'08:00:00') BETWEEN DATE_SUB(?,INTERVAL 5 MINUTE) AND ?)
 OR (s.all_day=0 AND TIMESTAMP(s.schedule_date,s.schedule_time)>? AND TIMESTAMP(s.schedule_date,s.schedule_time)<=DATE_ADD(?,INTERVAL 30 MINUTE)))`
const reminderSlotSQL = `CONCAT(DATE_FORMAT(s.schedule_date,'%Y-%m-%d'),' ',IF(s.all_day=1,'all',TIME_FORMAT(s.schedule_time,'%H:%i')))`
const unqueuedReminder = ` NOT EXISTS (SELECT 1 FROM schedule_reminder_event e WHERE e.schedule_id=s.id AND e.biz_key='MSG_SCHEDULE_REMINDER' AND e.slot=` + reminderSlotSQL + `)`

const dueReminderIDs = `SELECT s.id FROM schedule_reminder_quota q JOIN user_schedule s ON s.user_id=q.user_id
 JOIN user u ON u.id=q.user_id AND u.user_status=0
 WHERE q.biz_key=? AND q.remaining>0 AND ` + reminderDue + " AND " + unqueuedReminder
const ScheduleReminderBatchSize = 200

var reminderOrder = ` ORDER BY s.schedule_date,IF(s.all_day=1,'08:00:00',s.schedule_time),s.id LIMIT ` + strconv.Itoa(ScheduleReminderBatchSize)

func (r *ScheduleRepository) DueUserReminders(ctx context.Context, uid int, now string, importedOnly bool) ([]int64, error) {
	query := dueReminderIDs + " AND q.user_id=?"
	if importedOnly {
		query += " AND s.import_key IS NOT NULL"
	}
	var ids []int64
	err := r.db.SelectContext(ctx, &ids, query+reminderOrder,
		ScheduleReminder, now, now, now, now, now, now, uid)
	return ids, err
}

func (r *ScheduleRepository) DueReminders(ctx context.Context, now string) ([]int64, error) {
	// Only definitively failed sends release a grant. Unknown outcomes remain reserved.
	var failed []int64
	if err := r.db.SelectContext(ctx, &failed, `SELECT e.delivery_id FROM schedule_reminder_event e JOIN wx_subscribe_delivery d ON d.id=e.delivery_id WHERE e.refunded=0 AND d.status='FAILED' LIMIT 100`); err != nil {
		return nil, err
	}
	for _, id := range failed {
		if _, err := r.db.ExecContext(ctx, `UPDATE schedule_reminder_event e JOIN wx_subscribe_delivery d ON d.id=e.delivery_id
 JOIN schedule_reminder_quota q ON q.user_id=d.user_id AND q.biz_key=e.biz_key
 SET e.refunded=1,q.remaining=q.remaining+IF(q.rejected_through=0 OR e.grant_id>q.rejected_through,1,0)
 WHERE e.delivery_id=? AND e.refunded=0 AND d.status='FAILED'`, id); err != nil {
			return nil, err
		}
	}
	var ids []int64
	err := r.db.SelectContext(ctx, &ids, dueReminderIDs+reminderOrder, ScheduleReminder, now, now, now, now, now, now)
	return ids, err
}

func (r *ScheduleRepository) QueueDueReminder(ctx context.Context, id int64, now string) (int64, error) {
	tx, err := r.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var row struct {
		models.Schedule
		UserID int `db:"user_id"`
	}
	err = tx.GetContext(ctx, &row, "SELECT user_id,"+scheduleSocialColumns+" FROM user_schedule s WHERE s.id=? AND "+reminderDue+" AND "+unqueuedReminder+" FOR UPDATE", id, now, now, now, now, now, now)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	delivery, err := queueScheduleReminder(ctx, tx, row.UserID, row.Schedule, 0)
	if err != nil {
		return 0, err
	}
	return delivery, tx.Commit()
}

// Release both the grant and the slot only for a confirmed pre-dispatch cancellation.
// Keep the failed delivery for audit. Other failures keep their slot to bound retries.
func (r *ScheduleRepository) CancelUndispatchedReminder(ctx context.Context, id int64, attempt int, templateID, reason string) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE wx_subscribe_delivery d
 JOIN schedule_reminder_event e ON e.delivery_id=d.id AND e.biz_key=d.biz_key
 JOIN schedule_reminder_quota q ON q.user_id=d.user_id AND q.biz_key=d.biz_key
 SET d.status='FAILED',d.template_id=?,d.last_errcode=NULL,d.last_errmsg=?,
 q.remaining=q.remaining+IF(q.rejected_through=0 OR e.grant_id>q.rejected_through,1,0)
 WHERE d.id=? AND d.attempt_count=? AND d.status='PREPARING' AND d.biz_key=? AND e.refunded=0`, templateID, reason, id, attempt, ScheduleReminder)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM schedule_reminder_event WHERE delivery_id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}

func ScheduleNow() string {
	return time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05")
}

// Recheck the slot and reserve against the grants visible to this attempt.
// Never hold database locks while calling WeChat.
func (r *ScheduleRepository) CurrentReminderData(ctx context.Context, id int64, attempt int, key string, queued map[string]string) (map[string]string, int64, error) {
	tx, err := r.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	query := `SELECT s.title,s.notes,s.all_day,TIME_FORMAT(s.schedule_time,'%H:%i') AS time,TIME_FORMAT(s.end_time,'%H:%i') AS end_time,
 s.user_id,e.grant_id,q.remaining
 FROM schedule_reminder_event e JOIN user_schedule s ON s.id=e.schedule_id
 JOIN user u ON u.id=s.user_id AND u.user_status=0
 JOIN schedule_reminder_quota q ON q.user_id=s.user_id AND q.biz_key=e.biz_key
 AND (q.rejected_through=0 OR e.grant_id>q.rejected_through)
 JOIN wx_subscribe_delivery d ON d.id=e.delivery_id AND d.status='PREPARING' AND d.attempt_count=?
 WHERE e.delivery_id=? AND e.biz_key=? AND s.completed=0 AND e.slot=` + reminderSlotSQL
	args := []any{attempt, id, key}
	if key == ScheduleReminder {
		now := ScheduleNow()
		query += " AND " + reminderDue
		args = append(args, now, now, now, now, now, now)
	}
	var item struct {
		models.Schedule
		UserID    int   `db:"user_id"`
		GrantID   int64 `db:"grant_id"`
		Remaining int64
	}
	err = tx.GetContext(ctx, &item, query+" FOR UPDATE OF q,e,d", args...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var latest, unused int64
	err = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(h.id),0),COALESCE(MAX(IF(e.delivery_id IS NULL,h.id,0)),0)"+reminderGrants, item.UserID, key).Scan(&latest, &unused)
	if err != nil {
		return nil, 0, err
	}
	// A retry may use a top-up made after enqueue. Exchange the reservation
	// without charging again so a delayed refusal cannot count it as unspent.
	if item.Remaining > 0 && unused > item.GrantID {
		if _, err := tx.ExecContext(ctx, "UPDATE schedule_reminder_event SET grant_id=? WHERE delivery_id=?", unused, id); err != nil {
			return nil, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	if key == ScheduleBooking {
		return queued, latest, nil
	}
	return reminderData(item.Schedule), latest, nil
}
