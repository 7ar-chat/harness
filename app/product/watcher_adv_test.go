package product

import (
	"testing"
	"time"
)

func TestQuietHoursBoundaries(t *testing.T) {
	cases := []struct {
		from, to, h int
		want        bool
	}{
		{22, 7, 21, false}, {22, 7, 22, true}, {22, 7, 23, true}, {22, 7, 0, true}, {22, 7, 6, true}, {22, 7, 7, false},
		{9, 17, 8, false}, {9, 17, 9, true}, {9, 17, 16, true}, {9, 17, 17, false},
		{0, 0, 3, false}, {5, 5, 5, false}, {0, 23, 23, false}, {23, 0, 23, true}, {23, 0, 0, false},
	}
	for _, c := range cases {
		if got := quiet(supervisorSettings{QuietFrom: c.from, QuietTo: c.to}, c.h); got != c.want {
			t.Errorf("quiet %d-%d at %d = %v, want %v", c.from, c.to, c.h, got, c.want)
		}
	}
}

// Quiet hours and the digest hour are read in the person's time zone, across a DST change and for a half-hour zone.
func TestDigestDueTimeZones(t *testing.T) {
	set := supervisorSettings{Digest: digestImmediate, QuietFrom: 22, QuietTo: 7, Timezone: "Europe/Paris"}
	due := func(now time.Time) bool {
		return digestDue(set, now.Add(-time.Hour), now.Add(-time.Hour), now, time.Second)
	}
	if due(time.Date(2026, 1, 15, 21, 30, 0, 0, time.UTC)) { // 22:30 in Paris
		t.Error("22:30 Paris (winter) is quiet")
	}
	if !due(time.Date(2026, 1, 15, 20, 59, 0, 0, time.UTC)) { // 21:59 in Paris
		t.Error("21:59 Paris (winter) is not quiet")
	}
	if due(time.Date(2026, 7, 15, 20, 30, 0, 0, time.UTC)) { // 22:30 in Paris (summer)
		t.Error("22:30 Paris (summer) is quiet")
	}
	if !due(time.Date(2026, 7, 15, 5, 30, 0, 0, time.UTC)) { // 07:30 in Paris (summer)
		t.Error("07:30 Paris (summer) is not quiet")
	}

	// Daily at 02:30-ish hour on the spring-forward day (02:00 does not exist in Paris on 2026-03-29).
	daily := supervisorSettings{Digest: digestDaily, DigestHour: 2, Timezone: "Europe/Paris"}
	oldest := time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC)
	after := time.Date(2026, 3, 29, 5, 0, 0, 0, time.UTC) // 07:00 Paris, well past
	if !digestDue(daily, oldest, oldest, after, time.Second) {
		t.Error("a daily digest at 02:00 is skipped on the day the clock jumps over 02:00")
	}
	// Not twice: after a batch went at 03:00 local, nothing queued after it is due until the next day.
	sent := time.Date(2026, 3, 29, 1, 5, 0, 0, time.UTC)
	queued := time.Date(2026, 3, 29, 4, 0, 0, 0, time.UTC)
	if digestDue(daily, queued, sent, time.Date(2026, 3, 29, 20, 0, 0, 0, time.UTC), time.Second) {
		t.Error("a daily digest goes again the same day")
	}

	// Half-hour zone and hourly: the hour of the user, not of UTC.
	ist := supervisorSettings{Digest: digestHourly, QuietFrom: 23, QuietTo: 6, Timezone: "Asia/Kolkata"}
	now := time.Date(2026, 5, 1, 18, 10, 0, 0, time.UTC) // 23:40 IST: quiet
	if digestDue(ist, now.Add(-2*time.Hour), now.Add(-2*time.Hour), now, time.Second) {
		t.Error("23:40 IST is quiet")
	}
	now = time.Date(2026, 5, 1, 0, 40, 0, 0, time.UTC) // 06:10 IST
	if !digestDue(ist, now.Add(-30*time.Minute), now.Add(-time.Hour), now, time.Second) {
		t.Error("06:10 IST, an event queued 30 min ago across the hour boundary, is due")
	}
}
