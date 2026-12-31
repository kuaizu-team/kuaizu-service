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

func TestScheduleSearchLogRedaction(t *testing.T) {
	const path = "/api/v2/users/me/schedules"
	for _, tc := range []struct{ uri, want string }{
		{path + "?keyword=%E8%AF%BE%E7%A8%8B&beforeId=51", path + "?beforeId=51&keyword=REDACTED"},
		{path + "?key%77ord=one%26two&keyword=three", path + "?keyword=REDACTED"},
		{path + "?keyword=private%zz", path + "?[redacted]"},
		{path + "?from=2026-12-01&to=2026-12-31", path + "?from=2026-12-01&to=2026-12-31"},
		{"/api/v2/events?keyword=public", "/api/v2/events?keyword=public"},
	} {
		if got := logRequestURI(tc.uri); got != tc.want {
			t.Errorf("logRequestURI(%q) = %q, want %q", tc.uri, got, tc.want)
		}
	}
}
