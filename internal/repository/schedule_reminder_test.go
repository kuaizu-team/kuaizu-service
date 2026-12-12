package repository

import (
	"context"
	"os"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"
	"github.com/kuaizu-team/kuaizu-service/internal/models"
)

// Only run on a fresh disposable schema with schedule and reminder migrations.
func TestScheduleReminderMySQL(t *testing.T) {
	dsn := os.Getenv("KUAIZU_SCHEDULE_TEST_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL fixture")
	}
	db, err := sqlx.Connect("mysql", dsn)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(err)
	defer db.Close()
	var schema string
	check(db.Get(&schema, "SELECT DATABASE()"))
	if schema != "kuaizu_reminder_test" {
		t.Fatal("unexpected test schema")
	}
	ctx := context.Background()
	repo := NewScheduleRepository(db)
	exec := func(q string, args ...any) { t.Helper(); _, err := db.Exec(q, args...); check(err) }
	exec("INSERT INTO user(id,nickname,user_status) VALUES(1,'甲',0),(2,'乙',0)")
	grant := func(uid int, key string) {
		check(NewSubscribeConfigRepository(db).UpsertWithHistory(ctx, &models.SubscribeConfig{UserID: uid, BizKey: key, Status: models.SubscribeStatusAccept}, "test", "accept", "client_sync"))
	}
	grant(1, ScheduleBooking)
	grant(1, ScheduleReminder)
	grant(1, ScheduleReminder)
	grant(2, ScheduleReminder)
	date, start, end := "2026-12-13", "00:10", "01:00"
	item := models.Schedule{Title: "见面", Date: date, Time: &start, EndDate: &date, EndTime: &end}
	for _, kind := range []string{"day", "calendar"} {
		share, err := repo.Share(ctx, 1, kind, date, 0)
		check(err)
		if len(share.Token) != 64 {
			t.Fatal("missing link")
		}
		result, err := repo.CreateJoint(ctx, 2, 0, share.Token, "same-request-key", nil, item, true)
		check(err)
		if kind == "day" && result.BookingDelivery == 0 {
			t.Fatal("missing booking")
		}
		if kind == "calendar" && !result.Existing {
			t.Fatal("duplicate joint")
		}
	}
	counts, err := repo.ReminderCounts(ctx, 1)
	check(err)
	if counts[ScheduleBooking] != 0 || counts[ScheduleReminder] != 2 {
		t.Fatal(counts)
	}
	now := "2026-12-12 23:40:00"
	ids, err := repo.DueReminders(ctx, "2026-12-12 23:39:59")
	check(err)
	if len(ids) != 0 {
		t.Fatal("early")
	}
	ids, err = repo.DueReminders(ctx, now)
	check(err)
	if len(ids) != 2 {
		t.Fatal(ids)
	}
	for _, id := range ids {
		delivery, err := repo.QueueDueReminder(ctx, id, now)
		check(err)
		if delivery == 0 {
			t.Fatal("not queued")
		}
		again, err := repo.QueueDueReminder(ctx, id, now)
		check(err)
		if again != 0 {
			t.Fatal("duplicate")
		}
	}
	exec("UPDATE wx_subscribe_delivery SET status='FAILED' WHERE user_id=1 AND biz_key=?", ScheduleReminder)
	exec("INSERT INTO user_schedule(user_id,title,schedule_date,all_day,notes,completed) VALUES(1,'全天',?,1,'',0),(1,'完成',?,1,'',1)", date, date)
	ids, err = repo.DueReminders(ctx, date+" 08:00:00")
	check(err)
	if len(ids) != 1 {
		t.Fatal(ids)
	}
	counts, err = repo.ReminderCounts(ctx, 1)
	check(err)
	if counts[ScheduleReminder] != 2 {
		t.Fatal(counts)
	}
	exec("DELETE FROM user_schedule WHERE id=?", ids[0])
	id, err := repo.QueueDueReminder(ctx, ids[0], date+" 08:00:00")
	check(err)
	if id != 0 {
		t.Fatal("deleted schedule")
	}
}
