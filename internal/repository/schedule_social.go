package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/jmoiron/sqlx"
	"github.com/kuaizu-team/kuaizu-service/internal/models"
)

var ErrScheduleRule = errors.New("日程操作限制")
var ErrScheduleAccess = errors.New("日程不可用或没有访问权限")

const scheduleSocialColumns = `id,title,DATE_FORMAT(schedule_date,'%Y-%m-%d') AS date,all_day,TIME_FORMAT(schedule_time,'%H:%i') AS time,DATE_FORMAT(end_date,'%Y-%m-%d') AS end_date,TIME_FORMAT(end_time,'%H:%i') AS end_time,completed,location,notes,joint_id`

func (r *ScheduleRepository) Privacy(ctx context.Context, uid int) (models.SchedulePrivacy, error) {
	return schedulePrivacy(ctx, r.db, uid)
}

func schedulePrivacy(ctx context.Context, db sqlx.QueryerContext, uid int) (models.SchedulePrivacy, error) {
	var p models.SchedulePrivacy
	err := sqlx.GetContext(ctx, db, &p, `SELECT team_details,member_contacts FROM schedule_privacy WHERE user_id=?`, uid)
	if err == sql.ErrNoRows {
		return models.SchedulePrivacy{TeamDetails: true, MemberContacts: true}, nil
	}
	return p, err
}
func (r *ScheduleRepository) SavePrivacy(ctx context.Context, uid int, details, contacts *bool) error {
	// An omitted switch defaults to enabled on insert and stays unchanged on update.
	_, err := r.db.ExecContext(ctx, `INSERT INTO schedule_privacy(user_id,team_details,member_contacts)
		VALUES(?,COALESCE(?,1),COALESCE(?,1)) ON DUPLICATE KEY UPDATE
		team_details=COALESCE(?,team_details),member_contacts=COALESCE(?,member_contacts)`, uid, details, contacts, details, contacts)
	return err
}

// Only compare content shared by all copies. Completion and membership are private.
func scheduleSnapshot(item models.Schedule) string {
	item.JointID = nil
	item.CreatedBy = nil
	item.ParticipantCount = 0
	item.Completed = false
	item.ID = 0
	payload, _ := json.Marshal(item)
	return string(payload)
}

func savedScheduleSnapshot(ctx context.Context, tx *sqlx.Tx, uid int, id int64) (string, error) {
	var item models.Schedule
	err := tx.GetContext(ctx, &item, `SELECT `+scheduleSocialColumns+` FROM user_schedule WHERE id=? AND user_id=? FOR SHARE`, id, uid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrScheduleAccess
	}
	return scheduleSnapshot(item), err
}
func (r *ScheduleRepository) Share(ctx context.Context, uid int, kind, date string, id int64, key string, permanent bool) (models.ScheduleShare, error) {
	if permanent && kind != "calendar" {
		return models.ScheduleShare{}, fmt.Errorf("%w: 仅全部日程支持永远有效", ErrScheduleRule)
	}
	share := models.ScheduleShare{Permanent: permanent, OwnerID: uid, Kind: kind, Date: date, Payload: "{}"}
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return share, err
	}
	defer tx.Rollback()
	if err = scheduleLockUsers(ctx, tx, []int{uid}); err != nil {
		return share, err
	}
	req := scheduleRequest{uid, "share", key}
	params := []any{kind, date, id}
	if permanent {
		params = append(params, permanent)
	}
	previous, replay, err := req.reserve(ctx, tx, params)
	if err != nil {
		return share, err
	}
	if replay {
		err = tx.GetContext(ctx, &share, "SELECT id,token,owner_id,kind,share_date,payload FROM schedule_share WHERE id=? AND owner_id=? AND revoked=0 AND (expires_at>NOW() OR expires_at IS NULL) FOR SHARE", previous, uid)
		if errors.Is(err, sql.ErrNoRows) {
			return share, ErrScheduleAccess
		}
		if err == nil && kind == "item" {
			current, e := savedScheduleSnapshot(ctx, tx, uid, id)
			if e != nil {
				return share, e
			}
			if current != share.Payload {
				return share, fmt.Errorf("%w: 日程内容已变化，请重新分享", ErrScheduleRule)
			}
		}
		return share, err
	}
	var count int
	if err = tx.GetContext(ctx, &count, `SELECT COUNT(*) FROM schedule_share WHERE owner_id=? AND revoked=0 AND (expires_at>NOW() OR expires_at IS NULL)`, uid); err != nil {
		return share, err
	}
	if count >= 100 {
		return share, fmt.Errorf("%w: 最多保留100条有效分享，请先撤销旧链接", ErrScheduleRule)
	}
	if kind == "item" {
		share.Payload, err = savedScheduleSnapshot(ctx, tx, uid, id)
		if err != nil {
			return share, err
		}
	}
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return share, err
	}
	share.Token = hex.EncodeToString(bytes)
	res, err := tx.ExecContext(ctx, `INSERT INTO schedule_share(token,owner_id,kind,share_date,payload,expires_at) VALUES(?,?,?,?,?,IF(?,NULL,DATE_ADD(NOW(),INTERVAL 7 DAY)))`, share.Token, uid, kind, date, share.Payload, permanent)
	if err == nil {
		share.ID, err = res.LastInsertId()
	}
	if err != nil {
		return share, err
	}
	return share, req.finish(ctx, tx, share.ID)
}
func (r *ScheduleRepository) Shares(ctx context.Context, uid int) ([]models.ScheduleShare, error) {
	items := []models.ScheduleShare{}
	err := r.db.SelectContext(ctx, &items, `SELECT id,token,owner_id,kind,share_date,expires_at IS NULL AS permanent,DATE_FORMAT(created_at,'%Y-%m-%d %H:%i:%s') AS created_at FROM schedule_share WHERE owner_id=? AND revoked=0 AND (expires_at>NOW() OR expires_at IS NULL) ORDER BY id DESC LIMIT 100`, uid)
	return items, err
}
func (r *ScheduleRepository) Revoke(ctx context.Context, uid int, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE schedule_share SET revoked=1 WHERE id=? AND owner_id=?`, id, uid)
	return err
}
func scheduleShare(ctx context.Context, db sqlx.ExtContext, token string, lock bool) (models.ScheduleShare, error) {
	var s models.ScheduleShare
	query := `SELECT id,token,owner_id,kind,share_date,payload FROM schedule_share WHERE token=? AND revoked=0 AND (expires_at>NOW() OR expires_at IS NULL)
		AND EXISTS (SELECT 1 FROM user u WHERE u.id=schedule_share.owner_id AND u.user_status=0)`
	if lock {
		query += ` FOR UPDATE`
	}
	err := sqlx.GetContext(ctx, db, &s, query, token)
	return s, scheduleAccessError(err)
}

func scheduleAccessError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrScheduleAccess
	}
	return err
}
func (r *ScheduleRepository) ViewShare(ctx context.Context, token, date string) (models.ScheduleShare, []models.Schedule, error) {
	// A revoked link must never reveal calendar entries added after revocation.
	tx, err := r.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return models.ScheduleShare{}, nil, err
	}
	defer tx.Rollback()
	share, err := scheduleShare(ctx, tx, token, false)
	if err != nil {
		return share, nil, err
	}
	items := []models.Schedule{}
	if share.Kind == "item" {
		var item models.Schedule
		if err := json.Unmarshal([]byte(share.Payload), &item); err != nil {
			return share, nil, err
		}
		items = append(items, item)
	} else {
		if share.Kind == "day" {
			date = share.Date
		}
		items, err = listSchedules(ctx, tx, share.OwnerID, date, date)
		if err != nil {
			return share, nil, err
		}
		if len(items) > 2000 {
			return share, nil, fmt.Errorf("%w: 当天日程过多，暂无法分享查看", ErrScheduleRule)
		}
		// Do not expose participants, completion or internal IDs through a calendar link.
		for i := range items {
			if items[i].JointID != nil {
				items[i].Title = "共同日程（忙碌）"
				items[i].Location = ""
				items[i].Notes = ""
			}
			items[i].ID = 0
			items[i].JointID = nil
			items[i].CreatedBy = nil
			items[i].ParticipantCount = 0
			items[i].Completed = false
		}
	}
	if err := tx.Commit(); err != nil {
		return share, nil, err
	}
	return share, items, nil
}

type ScheduleTeam struct {
	ID   int    `db:"id" json:"id"`
	Name string `db:"name" json:"name"`
}

// Only active projects and confirmed admissions for this membership can share schedules.
// An admission must also be newer than any removal, even for same-second re-additions.
const scheduleTeamScope = ` FROM project p
	LEFT JOIN project_members m ON m.project_id=p.id
	JOIN user u ON u.user_status=0 AND (u.id=p.creator_id OR u.id=m.user_id)
	LEFT JOIN project_application a ON a.project_id=m.project_id AND a.user_id=m.user_id
		AND a.status=3 AND a.joined_at>=m.created_at
	LEFT JOIN olive_branch_record o ON o.related_project_id=m.project_id AND o.receiver_id=m.user_id
		AND o.status=1 AND o.admitted_at>=m.created_at
	WHERE p.deleted_at IS NULL AND p.status IN (1,3) AND (p.creator_id=u.id OR (
		(a.joined_at IS NOT NULL OR o.admitted_at IS NOT NULL) AND NOT EXISTS (
			SELECT 1 FROM project_member_removal r WHERE r.project_id=m.project_id AND r.user_id=m.user_id
			AND (a.joined_at IS NULL OR r.removed_at>=a.joined_at)
			AND (o.admitted_at IS NULL OR r.removed_at>=o.admitted_at))))`

func (r *ScheduleRepository) Teams(ctx context.Context, uid int) ([]ScheduleTeam, error) {
	items := []ScheduleTeam{}
	err := r.db.SelectContext(ctx, &items, "SELECT DISTINCT p.id,p.name"+scheduleTeamScope+" AND u.id=? ORDER BY p.id DESC LIMIT 100", uid)
	return items, err
}

func scheduleTeamAllowed(ctx context.Context, db *sqlx.Tx, pid, uid int, booking bool) error {
	var exists bool
	query := "SELECT 1" + scheduleTeamScope + " AND u.id=? AND p.id=?"
	if booking {
		// Keep the project and current membership valid until the joint write commits.
		query += " FOR SHARE OF p,m"
	}
	err := sqlx.GetContext(ctx, db, &exists, "SELECT EXISTS("+query+")", uid, pid)
	if err == nil && !exists {
		return ErrScheduleAccess
	}
	return err
}

type ScheduleBusy struct {
	UserID  int               `json:"userId"`
	Items   []models.Schedule `json:"items"`
	Details bool              `json:"details"`
}

type ScheduleTeamDay struct {
	People []models.SchedulePerson `json:"people"`
	Busy   []ScheduleBusy          `json:"busy,omitempty"`
}

// Keep authorization, roster, privacy and schedule data in the same snapshot.
// A locking read here would bypass the snapshot and observe later changes.
func (r *ScheduleRepository) TeamDay(ctx context.Context, uid, pid int, ids []int, date string) (*ScheduleTeamDay, error) {
	tx, err := r.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := scheduleTeamAllowed(ctx, tx, pid, uid, false); err != nil {
		return nil, err
	}
	result := &ScheduleTeamDay{People: []models.SchedulePerson{}}
	err = tx.SelectContext(ctx, &result.People, "SELECT DISTINCT u.id,COALESCE(u.nickname,'快组儿') AS name,0 AS profile_id"+scheduleTeamScope+" AND p.id=? ORDER BY (u.id=?) DESC,u.id LIMIT 200", pid, uid)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := scheduleTeamAllowed(ctx, tx, pid, id, false); err != nil {
			return nil, err
		}
		p, err := schedulePrivacy(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		items, err := listSchedules(ctx, tx, id, date, date)
		if err != nil {
			return nil, err
		}
		if len(items) > 2000 {
			return nil, fmt.Errorf("%w: 日程过多，暂无法计算忙闲", ErrScheduleRule)
		}
		details := id == uid || p.TeamDetails
		for i := range items {
			items[i].ID = 0
			items[i].JointID = nil
			items[i].CreatedBy = nil
			items[i].ParticipantCount = 0
			items[i].Completed = false
			if !details {
				items[i].Title = "忙碌"
				items[i].Location = ""
				items[i].Notes = ""
			}
		}
		result.Busy = append(result.Busy, ScheduleBusy{id, items, details})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// All participant rows are locked in a consistent order. Concurrent creates see
// a current schedule set, and conflict acknowledgement is checked inside commit.
func scheduleLockUsers(ctx context.Context, tx *sqlx.Tx, ids []int) error {
	sort.Ints(ids)
	for _, id := range ids {
		var found int
		err := tx.GetContext(ctx, &found, "SELECT id FROM `user` WHERE id=? AND user_status=0 FOR UPDATE", id)
		if err != nil {
			return scheduleAccessError(err)
		}
	}
	return nil
}
func scheduleConflicts(ctx context.Context, tx *sqlx.Tx, ids []int, item models.Schedule) ([]int, error) {
	conflicts := []int{}
	_, end := models.ScheduleWindow(item)
	for _, id := range ids {
		existing := []models.Schedule{}
		err := tx.SelectContext(ctx, &existing, `SELECT `+scheduleSocialColumns+` FROM user_schedule WHERE user_id=? AND schedule_date<=? AND (schedule_date>=? OR end_date>=?) LIMIT 2001`, id, end.Format("2006-01-02"), item.Date, item.Date)
		if err != nil {
			return nil, err
		}
		if len(existing) > 2000 {
			return nil, fmt.Errorf("%w: 日程过多，请整理后再添加", ErrScheduleRule)
		}
		for _, old := range existing {
			if models.SchedulesOverlap(item, old) {
				conflicts = append(conflicts, id)
				break
			}
		}
	}
	return conflicts, nil
}
func scheduleInsert(ctx context.Context, tx *sqlx.Tx, uid int, item models.Schedule, joint *int64) (int64, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO user_schedule(user_id,title,schedule_date,all_day,schedule_time,end_date,end_time,location,notes,joint_id) VALUES(?,?,?,?,?,?,?,?,?,?)`, uid, item.Title, item.Date, item.AllDay, item.Time, item.EndDate, item.EndTime, item.Location, item.Notes, joint)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

type ScheduleAddResult struct {
	BookingDelivery   int64   `json:"-"`
	ReminderIDs       []int64 `json:"-"`
	ID                int64   `json:"id"`
	NeedsConfirmation bool    `json:"needsConfirmation"`
	Conflicts         []int   `json:"conflicts"`
	Existing          bool    `json:"existing"`
}

func (r *ScheduleRepository) CopyShare(ctx context.Context, uid int, token string, allow bool) (ScheduleAddResult, error) {
	result := ScheduleAddResult{Conflicts: []int{}}
	tx, err := r.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if err = scheduleLockUsers(ctx, tx, []int{uid}); err != nil {
		return result, err
	}
	share, err := scheduleShare(ctx, tx, token, true)
	if err != nil {
		return result, err
	}
	if share.Kind != "item" {
		return result, ErrScheduleAccess
	}
	var previous int64
	err = tx.GetContext(ctx, &previous, `SELECT schedule_id FROM schedule_share_copy WHERE share_id=? AND user_id=?`, share.ID, uid)
	if err == nil {
		var count int
		if err = tx.GetContext(ctx, &count, `SELECT COUNT(*) FROM user_schedule WHERE id=? AND user_id=?`, previous, uid); err != nil {
			return result, err
		}
		if count > 0 {
			result.ID = previous
			result.Existing = true
			return result, nil
		}
	}
	if err != nil && err != sql.ErrNoRows {
		return result, err
	}
	var item models.Schedule
	if err = json.Unmarshal([]byte(share.Payload), &item); err != nil {
		return result, err
	}
	if err = item.Validate(); err != nil {
		return result, err
	}
	result.Conflicts, err = scheduleConflicts(ctx, tx, []int{uid}, item)
	if err != nil {
		return result, err
	}
	if len(result.Conflicts) > 0 && !allow {
		result.NeedsConfirmation = true
		return result, nil
	}
	result.ID, err = scheduleInsert(ctx, tx, uid, item, nil)
	if err != nil {
		return result, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO schedule_share_copy(share_id,user_id,schedule_id) VALUES(?,?,?) ON DUPLICATE KEY UPDATE schedule_id=VALUES(schedule_id)`, share.ID, uid, result.ID)
	if err != nil {
		return result, err
	}
	return result, tx.Commit()
}
func (r *ScheduleRepository) CreateJoint(ctx context.Context, uid, pid int, token, key string, ids []int, item models.Schedule, allow bool) (ScheduleAddResult, error) {
	result := ScheduleAddResult{Conflicts: []int{}}
	tx, err := r.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	// Personal calendar links authorize exactly the owner + sender. Clients never choose arbitrary recipients.
	if token != "" {
		share, e := scheduleShare(ctx, tx, token, false)
		if e != nil {
			return result, e
		}
		if share.Kind == "item" || share.OwnerID == uid {
			return result, ErrScheduleAccess
		}
		if share.Kind == "day" {
			_, end := models.ScheduleWindow(item)
			_, limit := models.ScheduleWindow(models.Schedule{Date: share.Date, AllDay: true})
			if item.Date != share.Date || end.After(limit) {
				return result, fmt.Errorf("%w: 共同日程须在分享当天开始，最晚于次日 00:00 结束", ErrScheduleRule)
			}
		}
		ids = []int{uid, share.OwnerID}
	} else {
		if err = scheduleTeamAllowed(ctx, tx, pid, uid, true); err != nil {
			return result, err
		}
		found := false
		unique := map[int]bool{}
		for _, id := range ids {
			if unique[id] {
				return result, fmt.Errorf("%w: 参与人重复", ErrScheduleRule)
			}
			unique[id] = true
			if id == uid {
				found = true
			}
			if err = scheduleTeamAllowed(ctx, tx, pid, id, true); err != nil {
				return result, err
			}
		}
		if !found {
			return result, fmt.Errorf("%w: 创建者须参与日程", ErrScheduleRule)
		}
	}
	if len(ids) < 2 || len(ids) > 20 {
		return result, fmt.Errorf("%w: 共同日程需为 2—20 人", ErrScheduleRule)
	}
	if err = scheduleLockUsers(ctx, tx, ids); err != nil {
		return result, err
	}
	// Lock the share again before writing so revocation cannot race with booking.
	if token != "" {
		if _, err = scheduleShare(ctx, tx, token, true); err != nil {
			return result, err
		}
	}
	err = tx.GetContext(ctx, &result.ID, `SELECT id FROM schedule_joint WHERE creator_id=? AND request_key=?`, uid, key)
	if err == nil {
		// A timeout may leave the draft editable after the original transaction committed.
		var copies []struct {
			UserID int `db:"user_id"`
			models.Schedule
		}
		if err := tx.SelectContext(ctx, &copies, `SELECT user_id,`+scheduleSocialColumns+` FROM user_schedule WHERE joint_id=? ORDER BY user_id`, result.ID); err != nil {
			return result, err
		}
		mismatch := fmt.Errorf("%w: 原共同日程已创建，内容或参与人已变化，本次修改未保存，请核对原日程", ErrScheduleRule)
		if len(copies) != len(ids) {
			return result, mismatch
		}
		expected := scheduleSnapshot(item)
		for i, copy := range copies {
			if copy.UserID != ids[i] || scheduleSnapshot(copy.Schedule) != expected {
				return result, mismatch
			}
		}
		result.Existing = true
		return result, nil
	}
	if err != sql.ErrNoRows {
		return result, err
	}
	var count int
	if err = tx.GetContext(ctx, &count, `SELECT COUNT(*) FROM schedule_joint WHERE creator_id=? AND created_at>=DATE_SUB(NOW(),INTERVAL 1 DAY)`, uid); err != nil {
		return result, err
	}
	if count >= 50 {
		return result, fmt.Errorf("%w: 今日共同日程创建次数已达上限", ErrScheduleRule)
	}
	result.Conflicts, err = scheduleConflicts(ctx, tx, ids, item)
	if err != nil {
		return result, err
	}
	if len(result.Conflicts) > 0 && !allow {
		result.NeedsConfirmation = true
		return result, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO schedule_joint(creator_id,request_key) VALUES(?,?)`, uid, key)
	if err != nil {
		return result, err
	}
	result.ID, err = res.LastInsertId()
	if err != nil {
		return result, err
	}
	for _, id := range ids {
		item.ID, err = scheduleInsert(ctx, tx, id, item, &result.ID)
		if err != nil {
			return result, err
		}
		result.ReminderIDs = append(result.ReminderIDs, item.ID)
		if id != uid {
			if token != "" {
				result.BookingDelivery, err = queueScheduleReminder(ctx, tx, id, item, uid)
				if err != nil {
					return result, err
				}
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO schedule_notice(user_id,joint_id,message) VALUES(?,?,?)`, id, result.ID, "你被加入共同日程："+item.Title); err != nil {
				return result, err
			}
		}
	}
	return result, tx.Commit()
}
func (r *ScheduleRepository) JointPeople(ctx context.Context, uid int, jid int64) ([]models.SchedulePerson, error) {
	people := []models.SchedulePerson{}
	err := r.db.SelectContext(ctx, &people, `SELECT u.id,COALESCE(u.nickname,'快组儿') AS name,
		COALESCE((SELECT id FROM talent_profile WHERE user_id=u.id LIMIT 1),0) AS profile_id,
		CASE WHEN u.user_status=0 AND COALESCE(p.member_contacts,1)=1 THEN COALESCE(u.phone,'') ELSE '' END AS phone,
		CASE WHEN u.user_status=0 AND COALESCE(p.member_contacts,1)=1 THEN COALESCE(u.wechat_id,'') ELSE '' END AS wechat,
		CASE WHEN u.user_status=0 AND COALESCE(p.member_contacts,1)=1 THEN COALESCE(u.email,'') ELSE '' END AS email
		FROM user_schedule s JOIN user u ON u.id=s.user_id LEFT JOIN schedule_privacy p ON p.user_id=u.id
		WHERE s.joint_id=? AND EXISTS (SELECT 1 FROM user_schedule mine WHERE mine.joint_id=s.joint_id AND mine.user_id=?)
		ORDER BY u.id`, jid, uid)
	if err != nil {
		return nil, err
	}
	if len(people) == 0 {
		return nil, ErrScheduleAccess
	}
	return people, nil
}

// Creator cancellation removes all copies atomically; another participant only leaves their own copy.
func (r *ScheduleRepository) LeaveJoint(ctx context.Context, uid int, jid int64, action string) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var creator int
	if err = tx.GetContext(ctx, &creator, `SELECT creator_id FROM schedule_joint WHERE id=? FOR UPDATE`, jid); err != nil {
		return scheduleAccessError(err)
	}
	if action != "" && ((creator == uid && action != "cancel") || (creator != uid && action != "leave")) {
		return fmt.Errorf("%w: 操作与参与身份不符，请刷新日程", ErrScheduleRule)
	}
	var own int64
	if err = tx.GetContext(ctx, &own, `SELECT id FROM user_schedule WHERE joint_id=? AND user_id=?`, jid, uid); err != nil {
		return scheduleAccessError(err)
	}
	people := []int{}
	if err = tx.SelectContext(ctx, &people, `SELECT user_id FROM user_schedule WHERE joint_id=? ORDER BY user_id`, jid); err != nil {
		return err
	}
	if creator == uid {
		_, err = tx.ExecContext(ctx, `DELETE FROM user_schedule WHERE joint_id=?`, jid)
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM user_schedule WHERE joint_id=? AND user_id=?`, jid, uid)
	}
	if err != nil {
		return err
	}
	message := "共同日程有成员退出"
	if creator == uid {
		message = "创建者已取消共同日程"
	}
	for _, id := range people {
		if id != uid {
			if _, err = tx.ExecContext(ctx, `INSERT INTO schedule_notice(user_id,joint_id,message) VALUES(?,?,?)`, id, jid, message); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
func (r *ScheduleRepository) Notices(ctx context.Context, uid int) ([]models.ScheduleNotice, error) {
	notices := []models.ScheduleNotice{}
	err := r.db.SelectContext(ctx, &notices, `SELECT id,joint_id,message,is_read FROM schedule_notice WHERE user_id=? ORDER BY id DESC LIMIT 100`, uid)
	return notices, err
}
func (r *ScheduleRepository) ReadNotices(ctx context.Context, uid int, through int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE schedule_notice SET is_read=1 WHERE user_id=? AND id<=?`, uid, through)
	return err
}
