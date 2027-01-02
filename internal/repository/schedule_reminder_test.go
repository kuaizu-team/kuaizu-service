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
	exec("INSERT INTO user(id,nickname,user_status,openid) VALUES(1,'甲',0,'schedule-test-1'),(2,'乙',0,'schedule-test-2')")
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
	// The next periodic scan would be too late. Import is scoped to courses,
	// while a manual grant also covers the same user's non-imported item.
	clock := "10:00"
	for _, uid := range []int{1, 2} {
		_, _, err := repo.Import(ctx, uid, []models.Schedule{{Title: "课程", Date: "2026-12-15", Time: &clock}})
		check(err)
	}
	manual := models.Schedule{Title: "个人安排", Date: "2026-12-15", Time: &clock}
	_, err = repo.Create(ctx, 1, &manual, "")
	check(err)
	imported, err := repo.DueUserReminders(ctx, 1, "2026-12-15 09:59:45", true)
	check(err)
	var course int64
	check(db.Get(&course, "SELECT id FROM user_schedule WHERE user_id=1 AND import_key IS NOT NULL"))
	if len(imported) != 1 || imported[0] != course {
		t.Fatalf("unexpected immediate import reminders: %v", imported)
	}
	due, err := repo.DueUserReminders(ctx, 1, "2026-12-15 09:59:45", false)
	check(err)
	if len(due) != 2 || due[0] != course || due[1] != manual.ID {
		t.Fatalf("unexpected reminders after manual grant: %v", due)
	}
	date, start, end := "2026-12-13", "00:10", "01:00"
	item := models.Schedule{Title: "见面", Date: date, Time: &start, EndDate: &date, EndTime: &end}
	var booking int64
	for _, kind := range []string{"day", "calendar"} {
		share, err := repo.Share(ctx, 1, kind, date, 0, "", false)
		check(err)
		if len(share.Token) != 64 {
			t.Fatal("missing link")
		}
		result, err := repo.CreateJoint(ctx, 2, 0, share.Token, "same-request-key", nil, item, true)
		check(err)
		if kind == "day" {
			booking = result.BookingDelivery
			if booking == 0 {
				t.Fatal("missing booking")
			}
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
	// Suspension can happen after the scan or after a booking was already queued.
	exec("UPDATE wx_subscribe_delivery SET status='PREPARING',attempt_count=1 WHERE id=?", booking)
	var first int64
	check(db.Get(&first, "SELECT id FROM user_schedule WHERE user_id=1 AND joint_id IS NOT NULL"))
	for _, status := range []int{models.UserStatusBanned, models.UserStatusGraduated} {
		exec("UPDATE user SET user_status=? WHERE id=1", status)
		visible, err := repo.DueReminders(ctx, now)
		check(err)
		delivery, err := repo.QueueDueReminder(ctx, first, now)
		check(err)
		remaining, err := repo.ReminderCounts(ctx, 1)
		check(err)
		data, _, err := repo.CurrentReminderData(ctx, booking, 1, ScheduleBooking, map[string]string{"title": item.Title})
		check(err)
		if len(visible) != 1 || visible[0] == first || delivery != 0 || remaining[ScheduleReminder] != 2 || data != nil {
			t.Fatalf("status %d: inactive recipient scanned, charged or sent a reminder", status)
		}
	}
	exec("UPDATE user SET user_status=0 WHERE id=1")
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
	// Only a confirmed cancellation before dispatch releases the original slot.
	var pending int64
	check(db.Get(&pending, "SELECT delivery_id FROM schedule_reminder_event WHERE schedule_id=? AND biz_key=?", first, ScheduleReminder))
	cancelReminder := func(attempt int) {
		check(repo.CancelUndispatchedReminder(ctx, pending, attempt, "template", "schedule no longer due"))
	}
	for _, state := range []string{"UNKNOWN", "SENT", "DISPATCHING", "PREPARING"} {
		exec("UPDATE wx_subscribe_delivery SET status=?,attempt_count=2 WHERE id=?", state, pending)
		if state == "PREPARING" {
			cancelReminder(1)
		} else {
			cancelReminder(2)
		}
		again, err := repo.QueueDueReminder(ctx, first, now)
		check(err)
		if again != 0 {
			t.Fatalf("released a protected occurrence in state %s", state)
		}
	}
	check(repo.Complete(ctx, 1, first, true))
	cancelReminder(2)
	cancelReminder(2)
	check(repo.Complete(ctx, 1, first, false))
	reopened, err := repo.QueueDueReminder(ctx, first, now)
	check(err)
	counts, err = repo.ReminderCounts(ctx, 1)
	check(err)
	if reopened == 0 || reopened == pending || counts[ScheduleReminder] != 1 {
		t.Fatal("invalid slot or quota after reopening", reopened, counts)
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

	// Pin the connection so every query uses the same temporary team fixtures.
	db.SetMaxOpenConns(1)
	exec("CREATE TEMPORARY TABLE user (id INT PRIMARY KEY,nickname VARCHAR(20),user_status INT,phone VARCHAR(20),wechat_id VARCHAR(20),email VARCHAR(40))")
	exec("INSERT INTO user VALUES (1,'甲',0,'phone','wechat','email'),(2,'乙',0,NULL,NULL,NULL)")
	exec("CREATE TEMPORARY TABLE talent_profile (id INT, user_id INT)")
	exec("CREATE TEMPORARY TABLE project (id INT PRIMARY KEY, name VARCHAR(20), creator_id INT, status INT, deleted_at DATETIME)")
	exec("CREATE TEMPORARY TABLE project_members (project_id INT, user_id INT, created_at DATETIME)")
	exec("CREATE TEMPORARY TABLE project_application (project_id INT, user_id INT, status INT, joined_at TIMESTAMP)")
	exec("CREATE TEMPORARY TABLE olive_branch_record (related_project_id INT, receiver_id INT, status INT, admitted_at TIMESTAMP)")
	exec("CREATE TEMPORARY TABLE project_member_removal (project_id INT, user_id INT, removed_at DATETIME)")
	exec("INSERT INTO project VALUES (7,'团队',2,1,NULL)")
	exec("INSERT INTO project_members VALUES (7,1,'2026-11-01')")
	denyTeam := func() {
		t.Helper()
		teams, err := repo.Teams(ctx, 1)
		check(err)
		if len(teams) != 0 {
			t.Error("ineligible team listed")
		}
		if _, err := repo.TeamDay(ctx, 1, 7, nil, ""); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("ineligible viewer listed members: %v", err)
		}
		if _, err := repo.TeamDay(ctx, 2, 7, []int{1}, date); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("ineligible team returned schedules: %v", err)
		}
		if _, err := repo.CreateJoint(ctx, 2, 7, "", "restricted-team-key", []int{1, 2}, item, true); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("ineligible team booking: %v", err)
		}
	}
	denyTeam() // Directly adding a person does not confirm their membership.
	team, err := repo.TeamDay(ctx, 2, 7, nil, "")
	check(err)
	if len(team.People) != 1 || team.People[0].ID != 2 {
		t.Error("unconfirmed member listed")
	}
	exec("INSERT INTO project_application VALUES (7,1,3,'2026-11-01')")
	for _, status := range []int{0, 2, 4, 5} {
		exec("UPDATE project SET status=?", status)
		denyTeam()
	}
	exec("UPDATE project SET status=3")
	teams, err := repo.Teams(ctx, 1)
	check(err)
	if len(teams) != 1 || teams[0].ID != 7 {
		t.Fatal("joined applicant lost access after recruitment closed")
	}
	exec("UPDATE project SET status=1")
	exec("UPDATE project_members SET created_at='2026-11-02'")
	denyTeam() // Admission in a prior membership cannot authorize re-addition.
	exec("INSERT INTO olive_branch_record VALUES (7,1,1,'2026-11-02')")
	exec("INSERT INTO project_member_removal VALUES (7,1,'2026-11-02')")
	denyTeam() // Removal and re-addition can share a second.
	exec("UPDATE project_member_removal SET removed_at='2026-11-02 00:00:01'")
	denyTeam() // The application and database clocks can straddle a second.
	exec("UPDATE olive_branch_record SET admitted_at='2026-11-03'")
	team, err = repo.TeamDay(ctx, 1, 7, nil, "")
	check(err)
	if len(team.People) != 2 {
		t.Fatal("confirmed invitation missing")
	}

	var jointID int64
	check(db.Get(&jointID, "SELECT id FROM schedule_joint WHERE creator_id=2 AND request_key='same-request-key'"))
	checkContacts := func(visible bool) {
		t.Helper()
		people, err := repo.JointPeople(ctx, 2, jointID)
		check(err)
		if len(people) != 2 || people[0].ID != 1 || (people[0].Phone != "") != visible ||
			(people[0].Wechat != "") != visible || (people[0].Email != "") != visible {
			t.Errorf("joint roster or contact visibility incorrect, want visible=%v", visible)
		}
	}
	checkContacts(false) // An active member has opted out.
	check(repo.SavePrivacy(ctx, 1, nil, &on))
	checkContacts(true)

	// Restrict live links while the owner is inactive, including permanent calendars.
	calendar, err := repo.Share(ctx, 1, "calendar", "", 0, "", true)
	check(err)
	for _, status := range []int{models.UserStatusBanned, models.UserStatusGraduated} {
		exec("UPDATE user SET user_status=? WHERE id=1", status)
		checkContacts(false)
		if _, _, err := repo.ViewShare(ctx, calendar.Token, draft.Date); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: calendar accessible: %v", status, err)
		}
		if _, err := repo.CopyShare(ctx, 2, fresh.Token, true); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: item copy allowed: %v", status, err)
		}
		if _, err := repo.CreateJoint(ctx, 2, 0, calendar.Token, "inactive-owner-key", nil, item, true); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: booking allowed: %v", status, err)
		}
		team, err := repo.TeamDay(ctx, 2, 7, nil, "")
		check(err)
		if len(team.People) != 1 || team.People[0].ID != 2 {
			t.Errorf("status %d: inactive participant listed", status)
		}
		if _, err := repo.TeamDay(ctx, 2, 7, []int{1}, draft.Date); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: team schedules accessible: %v", status, err)
		}
		if _, err := repo.CreateJoint(ctx, 2, 7, "", "inactive-team-key", []int{1, 2}, item, true); !errors.Is(err, ErrScheduleAccess) {
			t.Errorf("status %d: team booking allowed: %v", status, err)
		}
	}
	exec("UPDATE user SET user_status=0 WHERE id=1")
	checkContacts(true)
	_, _, err = repo.ViewShare(ctx, calendar.Token, draft.Date)
	check(err)

	// The dispatch snapshot precedes a client grant and a late 43101.
	_, grantID, err := repo.CurrentReminderData(ctx, booking, 1, ScheduleBooking, map[string]string{"title": "meeting"})
	check(err)
	if grantID == 0 {
		t.Fatal("missing dispatch grant snapshot")
	}
	grant(1, ScheduleBooking)
	reject := &models.SubscribeConfig{UserID: 1, BizKey: ScheduleBooking, Status: models.SubscribeStatusReject, GrantID: grantID}
	check(configs.UpsertWithHistory(ctx, reject, "test", "reject", "wechat_send"))
	counts, err = repo.ReminderCounts(ctx, 1)
	check(err)
	latest, err := configs.GetByUserIDAndBizKey(ctx, 1, ScheduleBooking)
	check(err)
	if counts[ScheduleBooking] != 1 || latest == nil || latest.Status != models.SubscribeStatusAccept {
		t.Fatal("late refusal erased new grant", counts, latest)
	}
	book := func(key string) int64 {
		t.Helper()
		result, err := repo.CreateJoint(ctx, 2, 0, calendar.Token, key, nil, item, true)
		check(err)
		if result.BookingDelivery == 0 {
			t.Fatal("missing delivery", key)
		}
		exec("UPDATE wx_subscribe_delivery SET status='PREPARING',attempt_count=1 WHERE id=?", result.BookingDelivery)
		return result.BookingDelivery
	}
	held := book("held-before-refusal")
	grant(1, ScheduleBooking)
	_, reject.GrantID, err = repo.CurrentReminderData(ctx, held, 1, ScheduleBooking, nil)
	check(err)
	check(configs.UpsertWithHistory(ctx, reject, "test", "reject", "wechat_send"))
	counts, err = repo.ReminderCounts(ctx, 1)
	check(err)
	if counts[ScheduleBooking] != 0 {
		t.Fatal("current refusal did not clear stale grants", counts)
	}
	// Two stale grants: A has started dispatch, then B spends a fresh grant.
	// A's delayed rejection must not leave the other stale grant available.
	grant(1, ScheduleBooking)
	grant(1, ScheduleBooking)
	a := book("late-refusal-first")
	_, reject.GrantID, err = repo.CurrentReminderData(ctx, a, 1, ScheduleBooking, nil)
	check(err)
	grant(1, ScheduleBooking)
	b := book("late-refusal-second")
	exec("UPDATE wx_subscribe_delivery SET status='SENT' WHERE id=?", b)
	check(configs.UpsertWithHistory(ctx, reject, "test", "reject", "wechat_send"))
	counts, err = repo.ReminderCounts(ctx, 1)
	check(err)
	if counts[ScheduleBooking] != 0 {
		t.Fatal("late refusal counted a spent grant", counts)
	}
	// A failure of an older reservation must not restore a revoked grant.
	grant(1, ScheduleBooking)
	check(configs.UpsertWithHistory(ctx, reject, "test", "reject", "wechat_send"))
	counts, err = repo.ReminderCounts(ctx, 1)
	check(err)
	if counts[ScheduleBooking] != 1 {
		t.Fatal("repeated old refusal lost a later grant", counts)
	}
	data, _, err := repo.CurrentReminderData(ctx, held, 1, ScheduleBooking, map[string]string{"title": "old"})
	check(err)
	if data != nil {
		t.Fatal("revoked pending reminder could spend a new grant")
	}
	exec("UPDATE wx_subscribe_delivery SET status='FAILED' WHERE id=?", held)
	_, err = repo.DueReminders(ctx, now)
	check(err)
	counts, err = repo.ReminderCounts(ctx, 1)
	check(err)
	if counts[ScheduleBooking] != 1 {
		t.Fatal("revoked grant refunded", counts)
	}
	// Both deliveries were queued before a top-up. The second dispatch retries
	// after the top-up, before the first delivery's refusal reaches us.
	grant(1, ScheduleBooking)
	a = book("queued-before-topup-a")
	b = book("queued-before-topup-b")
	_, reject.GrantID, err = repo.CurrentReminderData(ctx, a, 1, ScheduleBooking, nil)
	check(err)
	grant(1, ScheduleBooking)
	exec("UPDATE wx_subscribe_delivery SET status='PREPARING',attempt_count=2 WHERE id=?", b)
	data, _, err = repo.CurrentReminderData(ctx, b, 1, ScheduleBooking, map[string]string{"title": "stale"})
	check(err)
	if data != nil {
		t.Fatal("stale attempt still allowed to dispatch")
	}
	data, _, err = repo.CurrentReminderData(ctx, b, 2, ScheduleBooking, map[string]string{"title": "retry"})
	check(err)
	if data == nil {
		t.Fatal("missing retry data")
	}
	exec("UPDATE wx_subscribe_delivery SET status='SENT' WHERE id=?", b)
	check(configs.UpsertWithHistory(ctx, reject, "test", "reject", "wechat_send"))
	counts, err = repo.ReminderCounts(ctx, 1)
	check(err)
	if counts[ScheduleBooking] != 0 {
		t.Fatal("late refusal missed a grant spent on retry", counts)
	}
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
