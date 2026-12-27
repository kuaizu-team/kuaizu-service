package handler

import (
	"context"
	"errors"
	"github.com/kuaizu-team/kuaizu-service/internal/models"
	"github.com/kuaizu-team/kuaizu-service/internal/service"
	"github.com/kuaizu-team/kuaizu-service/internal/wechat"
	"github.com/labstack/echo/v4"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScheduleSocialRejectsInvalidInputBeforeDatabase(t *testing.T) {
	token := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, method, path, body string
		action                   func(*Server, echo.Context) error
		param, value             string
	}{
		{"invalid create request key", http.MethodPost, "/schedules", `{"requestKey":"short","title":"test","date":"2026-11-17","allDay":true}`, (*Server).saveSchedule, "", ""},
		{"invalid share request key", http.MethodPost, "/shares", `{"requestKey":"short","kind":"calendar"}`, (*Server).scheduleShares, "", ""},
		{"invalid grant request key", http.MethodPost, "/user/subscribe", `{"requestKey":"short","templates":[]}`, (*Server).SyncUserSubscription, "", ""},
		{"empty privacy update", http.MethodPut, "/privacy", `{}`, (*Server).schedulePrivacy, "", ""},
		{"invalid privacy switch", http.MethodPut, "/privacy", `{"teamDetails":"false"}`, (*Server).schedulePrivacy, "", ""},
		{"invalid share kind", http.MethodPost, "/shares", `{"kind":"everyone"}`, (*Server).scheduleShares, "", ""},
		{"invalid day", http.MethodPost, "/shares", `{"kind":"day","date":"2026-02-30"}`, (*Server).scheduleShares, "", ""},
		{"invalid token", http.MethodGet, "/view?date=2026-11-17", "", (*Server).scheduleViewShare, "token", "short"},
		{"invalid view date", http.MethodGet, "/view?date=2026-02-30", "", (*Server).scheduleViewShare, "token", token},
		{"missing source", http.MethodPost, "/joint", `{"requestKey":"stable-request-key","item":{"title":"test","date":"2026-11-17","allDay":true}}`, (*Server).scheduleJointCreate, "", ""},
		{"missing end", http.MethodPost, "/joint", `{"projectId":3,"requestKey":"stable-request-key","item":{"title":"test","date":"2026-11-17","allDay":false,"time":"09:00"}}`, (*Server).scheduleJointCreate, "", ""},
		{"two sources", http.MethodPost, "/joint", `{"projectId":3,"token":"` + token + `","requestKey":"stable-request-key"}`, (*Server).scheduleJointCreate, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			c.Set("userID", 7)
			if tc.param != "" {
				c.SetParamNames(tc.param)
				c.SetParamValues(tc.value)
			}
			if err := tc.action(&Server{}, c); err != nil {
				t.Fatal(err)
			}
			if rec.Code != 400 {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

type scheduleLinkStub struct {
	request wechat.URLLinkRequest
	err     error
}

func (g *scheduleLinkStub) GenerateURLLink(_ context.Context, r wechat.URLLinkRequest) (string, error) {
	g.request = r
	return "https://wxaurl.cn/example", g.err
}

func TestScheduleShareLink(t *testing.T) {
	g := &scheduleLinkStub{}
	s := &Server{svc: &service.Services{ScheduleLink: g}}
	for permanent, days := range map[bool]int{false: 7, true: 30} {
		share := models.ScheduleShare{Token: "chosen", Permanent: permanent}
		s.attachScheduleLink(context.Background(), &share)
		r := g.request
		if r.Path != "pages/schedule/schedule" || r.Query != "share=chosen" || r.ExpireType != 1 || r.ExpireInterval != days || r.EnvVersion != "release" || share.URLLink != "https://wxaurl.cn/example" {
			t.Fatalf("unexpected schedule link: %+v", r)
		}
	}
	g.err = errors.New("offline")
	share := models.ScheduleShare{Token: "native"}
	s.attachScheduleLink(context.Background(), &share)
	if share.URLLink != "" || share.Token != "native" {
		t.Fatal("native share should survive a URL Link failure")
	}
}
