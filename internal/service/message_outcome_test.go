package service

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
	"github.com/kuaizu-team/kuaizu-service/internal/models"
	"github.com/kuaizu-team/kuaizu-service/internal/repository"
	"github.com/kuaizu-team/kuaizu-service/internal/wechat"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type outcomeRepo struct {
	repository.WxSubscribeDeliveryRepo
	unknown, retry, skipped, sent, failed int
	attempt                               int
}

type deliveryPolicyTransport func(*http.Request) (*http.Response, error)

func (f deliveryPolicyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type deliveryPolicyUserRepo struct{ repository.UserRepo }

func (*deliveryPolicyUserRepo) GetByID(context.Context, int) (*models.User, error) {
	return &models.User{ID: 7, OpenID: "test-user"}, nil
}

type deliveryPolicyTemplateRepo struct {
	repository.MsgTemplateConfigRepo
}

func (*deliveryPolicyTemplateRepo) GetByBizKey(context.Context, string) (*models.MsgTemplateConfig, error) {
	return &models.MsgTemplateConfig{TemplateID: "test-template", ContentJSON: `{"remark":"thing1"}`}, nil
}

type deliveryPolicyRepo struct {
	outcomeRepo
	dispatches int
}

func (r *deliveryPolicyRepo) BeginDispatch(context.Context, int64, int) (bool, error) {
	r.dispatches++
	return true, nil
}

func TestScheduleReminderScanDrainsPeakAndReturnsToNormal(t *testing.T) {
	remaining := 2201
	for elapsed := 10 * time.Second; elapsed <= 5*time.Minute && remaining > 0; {
		n := min(repository.ScheduleReminderBatchSize, remaining)
		remaining -= n
		elapsed += scheduleScanDelay(n)
	}
	require.Zero(t, remaining)
	require.Equal(t, 30*time.Second, scheduleScanDelay(repository.ScheduleReminderBatchSize-1))
	require.Positive(t, scheduleScanDelay(repository.ScheduleReminderBatchSize))
}

func TestScheduleReminderDispatchUsesCurrentContent(t *testing.T) {
	raw, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer raw.Close()
	dispatch := &deliveryPolicyRepo{}
	repo := repository.New(sqlx.NewDb(raw, "sqlmock"))
	repo.User, repo.WxSubscribeDelivery = &deliveryPolicyUserRepo{}, dispatch
	s := NewMessageService(repo, wechat.NewClientWithConfig("test-app", "test-secret"))
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	var sent []wechat.SubscribeMessageRequest
	refuse := false
	http.DefaultTransport = deliveryPolicyTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"access_token":"test-token","expires_in":7200}`
		if req.URL.Path == "/cgi-bin/message/subscribe/send" {
			var msg wechat.SubscribeMessageRequest
			require.NoError(t, json.NewDecoder(req.Body).Decode(&msg))
			sent = append(sent, msg)
			body = `{"errcode":0}`
			if refuse {
				body = `{"errcode":43101,"errmsg":"refused"}`
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})

	queued := map[string]string{"title": "旧标题", "remark": "旧备注", "start": "09:00", "end": "10:00"}
	columns := []string{"title", "notes", "all_day", "time", "end_time"}
	send := func(key string, attempt int, rows *sqlmock.Rows) error {
		missing := rows == nil
		if missing {
			rows = sqlmock.NewRows(columns)
		}
		mock.ExpectQuery("FROM msg_template_config").WithArgs(key).WillReturnRows(sqlmock.NewRows([]string{"template_id", "content_json"}).
			AddRow("test-template", `{"title":"thing1","remark":"thing2","start":"time3","end":"time4"}`))
		mock.ExpectBegin()
		mock.ExpectQuery("FROM schedule_reminder_event e JOIN user_schedule s.*JOIN user u ON u.id=s.user_id AND u.user_status=0.*s.completed=0 AND e.slot=").WillReturnRows(rows)
		if missing {
			mock.ExpectRollback()
		} else {
			mock.ExpectQuery("SELECT COALESCE.*FROM wx_subscribe_status_history").WillReturnRows(sqlmock.NewRows([]string{"latest", "unused"}).AddRow(1, 0))
			mock.ExpectCommit()
		}
		_, err := s.deliverSubscribeMsg(t.Context(), 7, key, queued, "", &models.WxSubscribeDelivery{ID: 12, UserID: 7, AttemptCount: attempt})
		return err
	}
	require.NoError(t, send(repository.ScheduleReminder, 2, sqlmock.NewRows(columns).AddRow("新标题", "  新备注 ", false, "09:00", "10:30")))
	require.NoError(t, send(repository.ScheduleReminder, 1, sqlmock.NewRows(columns).AddRow("全天", "", true, nil, nil)))
	require.NoError(t, send(repository.ScheduleBooking, 1, sqlmock.NewRows(columns).AddRow("预约", "", false, "09:00", "10:30")))
	for _, key := range []string{repository.ScheduleReminder, repository.ScheduleBooking} {
		err := send(key, 2, nil)
		require.ErrorAs(t, err, &permanentSubscribeDeliveryError{})
		if key == repository.ScheduleReminder {
			mock.ExpectBegin()
			mock.ExpectExec("UPDATE wx_subscribe_delivery d .*d.status='PREPARING'").WithArgs("test-template", err.Error(), 12, 2, key).WillReturnResult(sqlmock.NewResult(0, 2))
			mock.ExpectExec("DELETE FROM schedule_reminder_event WHERE delivery_id=").WithArgs(12).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()
			s.finishSubscribeDelivery(&models.WxSubscribeDelivery{ID: 12, BizKey: key, AttemptCount: 2}, "test-template", err)
		}
	}
	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, 3, dispatch.dispatches)
	require.Len(t, sent, 3)
	require.Equal(t, "新标题", sent[0].Data["thing1"].Value)
	require.Equal(t, "新备注", sent[0].Data["thing2"].Value)
	require.Equal(t, "09:00", sent[0].Data["time3"].Value)
	require.Equal(t, "10:30", sent[0].Data["time4"].Value)
	require.Equal(t, "点击查看日程", sent[1].Data["thing2"].Value)
	require.Equal(t, "23:59", sent[1].Data["time4"].Value)
	require.Equal(t, "旧备注", sent[2].Data["thing2"].Value)

	// The grant accepted while WeChat was processing the old delivery must survive.
	refuse = true
	mock.ExpectQuery("FROM msg_template_config").WithArgs(repository.ScheduleReminder).WillReturnRows(sqlmock.NewRows([]string{"template_id", "content_json"}).AddRow("test-template", `{"title":"thing1"}`))
	mock.ExpectBegin()
	mock.ExpectQuery("FROM schedule_reminder_event e JOIN user_schedule").WillReturnRows(sqlmock.NewRows(append(columns, "user_id", "grant_id", "remaining")).AddRow("会议", "", false, "09:00", "10:00", 7, 49, 1))
	mock.ExpectQuery("SELECT COALESCE.*FROM wx_subscribe_status_history").WithArgs(7, repository.ScheduleReminder).WillReturnRows(sqlmock.NewRows([]string{"latest", "unused"}).AddRow(51, 50))
	mock.ExpectExec("UPDATE schedule_reminder_event SET grant_id=").WithArgs(50, 12).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT id FROM subscribe .*FOR UPDATE").WithArgs(7, repository.ScheduleReminder).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(4))
	mock.ExpectQuery("SELECT rejected_through .*FOR UPDATE").WithArgs(7, repository.ScheduleReminder).WillReturnRows(sqlmock.NewRows([]string{"rejected_through"}).AddRow(0))
	mock.ExpectQuery("SELECT COUNT.*FROM wx_subscribe_status_history .*id>").WithArgs(7, repository.ScheduleReminder, 51).WillReturnRows(sqlmock.NewRows([]string{"newer", "available"}).AddRow(2, 1))
	mock.ExpectExec("INSERT INTO wx_subscribe_status_history").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE schedule_reminder_quota SET remaining=LEAST").WithArgs(1, 51, 7, repository.ScheduleReminder).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	_, err = s.deliverSubscribeMsg(t.Context(), 7, repository.ScheduleReminder, queued, "", &models.WxSubscribeDelivery{ID: 12, UserID: 7, AttemptCount: 3})
	require.ErrorAs(t, err, &wechat.SubscribeMessageResponse{})
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRealSubscribeClientPreservesDeliveryOutcomeBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
		err              error
	}{
		{"success", `{"errcode":0}`, "sent", 200, nil},
		{"response lost after acceptance", "", "unknown", 0, errors.New("response lost")},
		{"HTTP 503", "", "unknown", 503, nil},
		{"missing result code", `{}`, "unknown", 200, nil},
		{"explicit busy", `{"errcode":-1,"errmsg":"busy"}`, "retry", 200, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			originalTransport := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = originalTransport })
			http.DefaultTransport = deliveryPolicyTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/cgi-bin/stable_token" {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"access_token":"test-token","expires_in":7200}`)), Header: make(http.Header)}, nil
				}
				if req.URL.Path != "/cgi-bin/message/subscribe/send" {
					t.Fatalf("unexpected provider path: %s", req.URL.Path)
				}
				calls++
				if tc.err != nil {
					return nil, tc.err
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header)}, nil
			})
			r := &deliveryPolicyRepo{}
			s := NewMessageService(&repository.Repository{
				User: &deliveryPolicyUserRepo{}, MsgTemplate: &deliveryPolicyTemplateRepo{}, WxSubscribeDelivery: r,
			}, wechat.NewClientWithConfig("test-app", "test-secret"))
			delivery := &models.WxSubscribeDelivery{ID: 1, UserID: 7, AttemptCount: 1}
			template, err := s.deliverSubscribeMsg(context.Background(), 7, "test-biz", map[string]string{"remark": "test"}, "", delivery)
			s.finishSubscribeDelivery(delivery, template, err)
			if calls != 1 || r.dispatches != 1 || r.attempt != 1 {
				t.Fatalf("provider calls=%d dispatches=%d attempt=%d", calls, r.dispatches, r.attempt)
			}
			for name, count := range map[string]int{"sent": r.sent, "unknown": r.unknown, "retry": r.retry, "failed": r.failed, "skipped": r.skipped} {
				want := 0
				if name == tc.want {
					want = 1
				}
				if count != want {
					t.Fatalf("%s=%d, want %d", name, count, want)
				}
			}
		})
	}
}

func (r *outcomeRepo) MarkUnknown(_ context.Context, _ int64, a int, _, _ string) error {
	r.unknown++
	r.attempt = a
	return nil
}
func (r *outcomeRepo) MarkSent(_ context.Context, _ int64, a int, _ string) error {
	r.sent++
	r.attempt = a
	return nil
}
func (r *outcomeRepo) MarkFailed(_ context.Context, _ int64, a int, _ string, _ *int, _ string) error {
	r.failed++
	r.attempt = a
	return nil
}
func (r *outcomeRepo) MarkSkipped(_ context.Context, _ int64, a int, _ string, _ int, _ string) error {
	r.skipped++
	r.attempt = a
	return nil
}
func (r *outcomeRepo) ScheduleRetry(_ context.Context, _ int64, a int, _ string, _ *int, _ string, _ time.Time) error {
	r.retry++
	r.attempt = a
	return nil
}
func TestSubscribeOutcomePolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"success", nil, "sent"},
		{"transport unknown", uncertainSubscribeDeliveryError{err: context.DeadlineExceeded}, "unknown"},
		{"explicit transient", wechat.SubscribeMessageResponse{ErrCode: -1, ErrMsg: "busy"}, "retry"},
		{"user refused", wechat.SubscribeMessageResponse{ErrCode: 43101, ErrMsg: "refused"}, "skipped"},
		{"invalid template", wechat.SubscribeMessageResponse{ErrCode: 40037, ErrMsg: "invalid"}, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &outcomeRepo{}
			s := NewMessageService(&repository.Repository{WxSubscribeDelivery: r}, nil)
			s.finishSubscribeDelivery(&models.WxSubscribeDelivery{ID: 1, AttemptCount: 1}, "tpl", tc.err)
			counters := map[string]int{"sent": r.sent, "unknown": r.unknown, "retry": r.retry, "skipped": r.skipped, "failed": r.failed}
			for name, n := range counters {
				want := 0
				if name == tc.want {
					want = 1
				}
				if n != want {
					t.Fatalf("%s=%d", name, n)
				}
			}
			if r.attempt != 1 {
				t.Fatal("attempt fence missing")
			}
		})
	}
}
