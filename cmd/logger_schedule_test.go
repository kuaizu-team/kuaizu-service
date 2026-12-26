package cmd

import "testing"

func TestScheduleLogRedaction(t *testing.T) {
	for _, action := range []string{"view", "copy"} {
		path := "/api/v2/users/me/schedule-social/" + action + "/"
		if got := logRequestURI(path + "private?date=2026-12-21"); got != path+"[redacted]?date=2026-12-21" {
			t.Fatal(got)
		}
	}
	if logRequestURI("/api/v2/users/me/schedule-social/teams/42") != "/api/v2/users/me/schedule-social/teams/42" {
		t.Fatal("unrelated route matched")
	}
}
