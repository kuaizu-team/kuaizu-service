package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
	"github.com/kuaizu-team/kuaizu-service/internal/repository"
	"github.com/kuaizu-team/kuaizu-service/internal/service"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// No periodic scanner runs here. Each successful write must trigger its own due check.
func TestScheduleImmediateReminderAfterWrite(t *testing.T) {
	for _, source := range []string{"import", "copy", "reopen"} {
		t.Run(source, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db, m, err := sqlmock.New()
				require.NoError(t, err)
				defer db.Close()
				repo := repository.New(sqlx.NewDb(db, "sqlmock"))
				srv := NewServer(repo, &service.Services{Message: service.NewMessageService(repo, nil)})
				item := `{"title":"课程","date":"2028-11-16","time":"10:00"}`
				body, param, value := "{}", "id", "11"
				handler := srv.completeSchedule
				switch source {
				case "import":
					handler, body = srv.importSchedules, `{"items":[`+item+`]}`
					m.ExpectBegin()
					m.ExpectExec("INSERT INTO user_schedule").WillReturnResult(sqlmock.NewResult(11, 1))
					m.ExpectCommit()
					m.ExpectQuery("SELECT s.id FROM schedule_reminder_quota.*q.user_id=.*s.import_key IS NOT NULL.*LIMIT 200").
						WithArgs(repository.ScheduleReminder, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), 7).
						WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(11))
				case "copy":
					handler, param, value = srv.scheduleCopyShare, "token", strings.Repeat("a", 64)
					m.ExpectBegin()
					m.ExpectQuery("SELECT id FROM.*user_status=0 FOR UPDATE").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(7))
					m.ExpectQuery("SELECT .* FROM schedule_share .*FOR UPDATE").WillReturnRows(sqlmock.NewRows([]string{"id", "kind", "payload"}).AddRow(1, "item", item))
					m.ExpectQuery("SELECT schedule_id FROM schedule_share_copy").WillReturnRows(sqlmock.NewRows([]string{"schedule_id"}))
					m.ExpectQuery("SELECT .* FROM user_schedule WHERE user_id=").WillReturnRows(sqlmock.NewRows([]string{"id"}))
					m.ExpectExec("INSERT INTO user_schedule").WillReturnResult(sqlmock.NewResult(11, 1))
					m.ExpectExec("INSERT INTO schedule_share_copy").WillReturnResult(sqlmock.NewResult(0, 1))
					m.ExpectCommit()
				case "reopen":
					body = `{"completed":false}`
					m.ExpectExec("UPDATE user_schedule SET completed=").WithArgs(false, 11, 7).WillReturnResult(sqlmock.NewResult(0, 1))
					m.ExpectQuery("SELECT id FROM user_schedule").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(11))
				}
				m.ExpectBegin()
				m.ExpectQuery("SELECT user_id,.*FROM user_schedule s WHERE s.id=.*FOR UPDATE").
					WithArgs(11, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
					WillReturnRows(sqlmock.NewRows([]string{"user_id"}))
				m.ExpectRollback()
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
				req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
				rec := httptest.NewRecorder()
				c := echo.New().NewContext(req, rec)
				c.Set("userID", 7)
				c.SetParamNames(param)
				c.SetParamValues(value)
				require.NoError(t, handler(c))
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				synctest.Wait()
				require.NoError(t, m.ExpectationsWereMet())
			})
		})
	}
}

func TestScheduleImportRejectsWholeInvalidBatchBeforeDatabase(t *testing.T) {
	for _, body := range []string{
		`{"items":[]}`,
		`{"items":[{"title":"数学","date":"2026-11-16","allDay":true},{"title":"英语","date":"2026-02-30","allDay":true}]}`,
		`{"items":[{"title":"数学","date":"2026-11-16","allDay":false,"time":"24:00"}]}`,
	} {
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/users/me/schedules/import", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		recorder := httptest.NewRecorder()
		ctx := e.NewContext(req, recorder)
		ctx.Set("userID", 7)
		// No repository: touching the DB before validating every item would panic.
		if err := (&Server{}).importSchedules(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
}
