package repository

import (
	"context"
	"errors"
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
	// Partial privacy updates must preserve omitted fields, including explicit false.
	on, off := true, false
	checkPrivacy := func(details, contacts *bool, expected models.SchedulePrivacy) {
		t.Helper()
		check(repo.SavePrivacy(ctx, 1, details, contacts))
		actual, err := repo.Privacy(ctx, 1)
		check(err)
		if actual != expected {
			t.Fatalf("privacy: got %+v, want %+v", actual, expected)
		}
	}
	defaults, err := repo.Privacy(ctx, 1)
	check(err)
	if !defaults.TeamDetails || !defaults.MemberContacts {
		t.Fatal("missing privacy defaults")
	}
	checkPrivacy(nil, &on, models.SchedulePrivacy{TeamDetails: true, MemberContacts: true})
	checkPrivacy(&on, nil, models.SchedulePrivacy{TeamDetails: true, MemberContacts: true})
	checkPrivacy(nil, &off, models.SchedulePrivacy{TeamDetails: true})
	checkPrivacy(&off, nil, models.SchedulePrivacy{})
	checkPrivacy(&on, &off, models.SchedulePrivacy{TeamDetails: true})
	if _, err := repo.Share(ctx, 1, "day", "2026-12-13", 0, "", true); !errors.Is(err, ErrScheduleRule) {
		t.Fatal("permanent day link accepted", err)
	}
	const calendarKey = "permanent-calendar-key"
	link, err := repo.Share(ctx, 1, "calendar", "", 0, calendarKey, true)
	check(err)
	replay, err := repo.Share(ctx, 1, "calendar", "", 0, calendarKey, true)
	check(err)
	list, err := repo.Shares(ctx, 1)
	check(err)
	if len(list) != 1 || !list[0].Permanent || len(list[0].CreatedAt) != 19 || replay.Token != link.Token || !replay.Permanent {
		t.Fatal("permanent link metadata or replay failed")
	}
	_, _, err = repo.ViewShare(ctx, link.Token, "2026-12-14")
	check(err)
	check(repo.Revoke(ctx, 1, link.ID))
	if _, _, err = repo.ViewShare(ctx, link.Token, "2026-12-14"); !errors.Is(err, ErrScheduleAccess) {
		t.Fatal("revoked link accessible", err)
	}
	grant := func(uid int, key string) {
		check(NewSubscribeConfigRepository(db).UpsertWithHistory(ctx, &models.SubscribeConfig{UserID: uid, BizKey: key, Status: models.SubscribeStatusAccept}, "test", "accept", "client_sync"))
	}
	// One authorization delivered twice must add only one grant.
	configs := NewSubscribeConfigRepository(db)
	config := &models.SubscribeConfig{UserID: 1, BizKey: ScheduleBooking, Status: models.SubscribeStatusAccept, RequestKey: "test-grant-key-01"}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- configs.UpsertWithHistory(ctx, config, "test", "accept", "client_sync") }()
	}
	check(<-results)
	check(<-results)
	var histories int
	check(db.Get(&histories, "SELECT COUNT(*) FROM wx_subscribe_status_history WHERE user_id=1 AND biz_key=?", ScheduleBooking))
	if histories != 1 {
		t.Fatalf("unexpected history count %d", histories)
	}
	// Use a date outside the subsequent reminder fixture.
	draft := models.Schedule{Date: "2028-10-01", Title: "同一草稿", AllDay: true, Notes: "私人备注"}
	const key = "test-request-0001"
	created, err := repo.Create(ctx, 1, &draft, key)
	check(err)
	original := draft.ID
	if !created || original == 0 {
		t.Fatal("missing first create")
	}
	created, err = repo.Create(ctx, 1, &draft, key)
	check(err)
	if created || original != draft.ID {
		t.Fatal("create replay changed id")
	}
	draft.Title = "另一条日程"
	if _, err = repo.Create(ctx, 1, &draft, key); !errors.Is(err, ErrScheduleRule) {
		t.Fatal("different payload accepted", err)
	}
	created, err = repo.Create(ctx, 2, &draft, key)
	check(err)
	if !created || draft.ID == original {
		t.Fatal("request not scoped by user")
	}
	// Search spans dates, treats wildcard characters literally and stays private.
	exec("INSERT INTO user_schedule(user_id,title,schedule_date,all_day,location,notes) VALUES(1,'课%_','2024-01-01',1,'',''),(1,'讨论','2029-05-10',1,'课%_',''),(2,'课%_','2027-01-01',1,'',''),(1,'课程','2028-03-01',1,'','')")
	matches, err := repo.Search(ctx, 1, "课%_", 0)
	check(err)
	if len(matches) != 2 || matches[0].Date != "2029-05-10" || matches[1].Date != "2024-01-01" {
		t.Fatal("unexpected cross-date search")
	}
	next, err := repo.Search(ctx, 1, "课%_", matches[0].ID)
	check(err)
	if len(next) != 1 || next[0].ID != matches[1].ID {
		t.Fatal("incorrect search cursor")
	}
	matches, err = repo.Search(ctx, 1, "私人备注", 0)
	check(err)
	if len(matches) != 1 || matches[0].ID != original {
		t.Fatal("notes search returned wrong owner")
	}
	// A failed write must roll back its key so a corrected request can proceed.
	if _, err = repo.Share(ctx, 1, "item", "", draft.ID, key, false); !errors.Is(err, ErrScheduleAccess) {
		t.Fatal("foreign item share should fail", err)
	}
	share, err := repo.Share(ctx, 1, "item", "", original, key, false)
	check(err)
	again, err := repo.Share(ctx, 1, "item", "", original, key, false)
	check(err)
	if again.ID != share.ID || again.Token != share.Token {
		t.Fatal("duplicate share")
	}
	check(repo.Complete(ctx, 1, original, true))
	if _, err = repo.Share(ctx, 1, "item", "", original, key, false); err != nil {
		t.Fatal("completion changed the shared snapshot", err)
	}
	exec("UPDATE user_schedule SET notes='' WHERE id=?", original)
	if _, err = repo.Share(ctx, 1, "item", "", original, key, false); !errors.Is(err, ErrScheduleRule) {
		t.Fatal("stale private notes replayed", err)
	}
	fresh, err := repo.Share(ctx, 1, "item", "", original, "new-share-request-key", false)
	check(err)
	_, visible, err := repo.ViewShare(ctx, fresh.Token, draft.Date)
	check(err)
	if fresh.Token == share.Token || len(visible) != 1 || visible[0].Notes != "" {
		t.Fatal("fresh share exposed old notes")
	}
	check(repo.Revoke(ctx, 1, share.ID))
	if _, err = repo.Share(ctx, 1, "item", "", original, key, false); !errors.Is(err, ErrScheduleAccess) {
		t.Fatal("revoked link re-created", err)
	}
	grant(1, ScheduleReminder)
	grant(1, ScheduleReminder)
	grant(2, ScheduleReminder)
	date, start, end := "2026-12-13", "00:10", "01:00"
	item := models.Schedule{Title: "见面", Date: date, Time: &start, EndDate: &date, EndTime: &end}
	for _, kind := range []string{"day", "calendar"} {
		share, err := repo.Share(ctx, 1, kind, date, 0, "", false)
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
		edited := item
		edited.Title = "改期"
		if _, err = repo.CreateJoint(ctx, 2, 0, share.Token, "same-request-key", nil, edited, true); !errors.Is(err, ErrScheduleRule) {
			t.Fatal("changed joint draft accepted", err)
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

	// Pin the connection for the two temporary team tables.
	db.SetMaxOpenConns(1)
	exec("CREATE TEMPORARY TABLE project (id INT PRIMARY KEY, creator_id INT, status INT, deleted_at DATETIME)")
	exec("CREATE TEMPORARY TABLE project_members (project_id INT, user_id INT)")
	exec("INSERT INTO project VALUES (7,2,1,NULL)")
	exec("INSERT INTO project_members VALUES (7,1)")

	// Restrict live links while the owner is inactive, including permanent calendars.
	calendar, err := repo.Share(ctx, 1, "calendar", "", 0, "", true)
	check(err)
	for _, status := range []int{models.UserStatusBanned, models.UserStatusGraduated} {
		exec("UPDATE user SET user_status=? WHERE id=1", status)
		if _, _, err := repo.ViewShare(ctx, calendar.Token, draft.Date); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: calendar accessible: %v", status, err)
		}
		if _, err := repo.CopyShare(ctx, 2, fresh.Token, true); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: item copy allowed: %v", status, err)
		}
		if _, err := repo.CreateJoint(ctx, 2, 0, calendar.Token, "inactive-owner-key", nil, item, true); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: booking allowed: %v", status, err)
		}
		people, err := repo.TeamPeople(ctx, 2, 7)
		check(err)
		if len(people) != 1 || people[0].ID != 2 {
			t.Errorf("status %d: inactive participant listed", status)
		}
		if _, err := repo.TeamBusy(ctx, 2, 7, []int{1}, draft.Date); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: team schedules accessible: %v", status, err)
		}
		if _, err := repo.CreateJoint(ctx, 2, 7, "", "inactive-team-key", []int{1, 2}, item, true); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: team booking allowed: %v", status, err)
		}
	}
	exec("UPDATE user SET user_status=0 WHERE id=1")
	_, _, err = repo.ViewShare(ctx, calendar.Token, draft.Date)
	check(err)

	day, err := repo.Share(ctx, 1, "day", "2028-12-31", 0, "", false)
	check(err)
	nextDay, finish := "2029-01-01", "00:00"
	meeting := models.Schedule{Title: "跨年", Date: day.Date, Time: &start, EndDate: &nextDay, EndTime: &finish}
	_, err = repo.CreateJoint(ctx, 2, 0, day.Token, "midnight-meeting", nil, meeting, true)
	check(err)
	_, err = repo.CreateJoint(ctx, 2, 0, day.Token, "all-day-meeting", nil, models.Schedule{Title: "全天", Date: day.Date, AllDay: true}, true)
	check(err)
	finish = "00:01"
	if _, err := repo.CreateJoint(ctx, 2, 0, day.Token, "past-midnight-key", nil, meeting, true); !errors.Is(err, ErrScheduleRule) {
		t.Errorf("day link allowed a booking past midnight: %v", err)
	}
	later, err := repo.List(ctx, 1, nextDay, nextDay)
	check(err)
	if len(later) != 0 {
		t.Fatal("day link wrote into the next day")
	}
	_, err = repo.CreateJoint(ctx, 2, 0, calendar.Token, "calendar-overnight", nil, meeting, true)
	check(err)
	_, err = repo.CreateJoint(ctx, 2, 7, "", "team-overnight", []int{1, 2}, meeting, true)
	check(err)
}
