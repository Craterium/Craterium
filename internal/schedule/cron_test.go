package schedule

import (
	"testing"
	"time"
)

func mustParse(t *testing.T, s string) *Expr {
	t.Helper()
	e, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return e
}

func TestParseErrors(t *testing.T) {
	for _, s := range []string{
		"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8",
		"*/0 * * * *", "5-1 * * * *", "a * * * *", "1,,2 * * * *", "@reboot", "0 0 30 feb *", "0 0 31 4,6,9,11 *",
	} {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) accepted", s)
		}
	}
	for _, s := range []string{"@daily", "0 4 * * *", "*/15 * * * *", "0 */6 * * *", "0 4 * * mon-fri", "0 0 1 jan,jul *", "5/10 * * * 7", "0 0 29 feb *"} {
		mustParse(t, s)
	}
}

func TestNext(t *testing.T) {
	utc := time.UTC
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, utc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct{ expr, from, want string }{
		{"0 4 * * *", "2026-11-29 03:59", "2026-11-29 04:00"},
		{"0 4 * * *", "2026-11-29 04:00", "2026-11-30 04:00"}, // strictly after
		{"0 4 * * *", "2026-11-29 04:00", "2026-11-30 04:00"},
		{"0 */6 * * *", "2026-11-29 06:30", "2026-11-29 12:00"},
		{"*/15 * * * *", "2026-11-29 23:59", "2026-11-30 00:00"},
		{"5/20 * * * *", "2026-11-29 10:26", "2026-11-29 10:45"},
		{"0 0 1 * *", "2026-12-15 00:00", "2027-01-01 00:00"},
		{"0 0 29 2 *", "2026-03-01 00:00", "2028-02-29 00:00"},
		{"30 3 * * sun", "2026-11-29 03:30", "2026-12-06 03:30"}, // 2026-11-29 is a Sunday
		{"0 12 * * 7", "2026-11-28 13:00", "2026-11-29 12:00"},
		{"0 4 * * mon-fri", "2026-11-27 05:00", "2026-11-30 04:00"}, // Friday -> Monday
		// both day fields restricted: either matches (the 1st, or any Monday)
		{"0 0 1 * mon", "2026-11-25 00:00", "2026-11-30 00:00"},
		{"0 0 1 * mon", "2026-11-30 00:00", "2026-12-01 00:00"},
		{"@hourly", "2026-11-29 10:00", "2026-11-29 11:00"},
	}
	for _, c := range cases {
		got := mustParse(t, c.expr).Next(at(c.from))
		if !got.Equal(at(c.want)) {
			t.Errorf("%q after %s: got %s, want %s", c.expr, c.from, got.Format("2006-01-02 15:04 Mon"), c.want)
		}
	}
}

func TestNextDaylightSaving(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-03-29: 02:00 -> 03:00 does not exist; a 02:30 job skips that day
	e := mustParse(t, "30 2 * * *")
	got := e.Next(time.Date(2026, 3, 28, 12, 0, 0, 0, berlin))
	if want := time.Date(2026, 3, 30, 2, 30, 0, 0, berlin); !got.Equal(want) {
		t.Errorf("spring forward: got %s, want %s", got, want)
	}
	// 2026-10-25: 02:00-03:00 happens twice; the job runs once
	first := e.Next(time.Date(2026, 10, 24, 12, 0, 0, 0, berlin))
	if want := time.Date(2026, 10, 25, 2, 30, 0, 0, berlin); !first.Equal(want) {
		t.Fatalf("fall back: got %s, want %s", first, want)
	}
	second := e.Next(first)
	if want := time.Date(2026, 10, 26, 2, 30, 0, 0, berlin); !second.Equal(want) {
		t.Errorf("after the first 02:30 on the fall-back day: got %s, want %s", second, want)
	}
	// hourly runs every real hour across the change, 25 runs that day
	h := mustParse(t, "0 * * * *")
	n := 0
	for x := time.Date(2026, 10, 25, 0, 0, 0, 0, berlin).Add(-time.Second); ; n++ {
		x = h.Next(x)
		if x.Day() != 25 {
			break
		}
	}
	if n != 24 {
		// the repeated 02:00 runs once: 24 runs on a 25-hour day
		t.Errorf("hourly on the fall-back day: %d runs, want 24", n)
	}
}

func TestMissed(t *testing.T) {
	daily := mustParse(t, "0 4 * * *")
	planned := time.Date(2026, 11, 29, 4, 0, 0, 0, time.UTC)
	if !Missed(daily, planned, planned.Add(6*time.Hour)) {
		t.Error("6 h late for a daily run should run once")
	}
	if Missed(daily, planned, planned.Add(25*time.Hour)) {
		t.Error("25 h late for a daily run should be skipped")
	}
	sixHourly := mustParse(t, "0 */6 * * *")
	planned = planned.Add(2 * time.Hour) // 06:00
	if Missed(sixHourly, planned, planned.Add(7*time.Hour)) {
		t.Error("7 h late for a 6-hourly run should be skipped")
	}
	if !Missed(sixHourly, planned, planned.Add(5*time.Hour)) {
		t.Error("5 h late for a 6-hourly run should run")
	}
}

func TestRestartMessage(t *testing.T) {
	for m, want := range map[int]string{
		300: "Server restarts in 5 minutes.", 60: "Server restarts in 1 minute.", 90: "Server restarts in 90 seconds.",
		30: "Server restarts in 30 seconds.", 1: "Server restarts in 1 second.",
	} {
		if got := RestartMessage(m); got != want {
			t.Errorf("%d: %q", m, got)
		}
	}
}
