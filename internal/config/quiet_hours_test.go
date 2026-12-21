package config

import (
	"testing"
	"time"
)

func TestParseQuietHours(t *testing.T) {
	valid := []struct {
		raw        string
		start, end int
	}{
		{"23:00-07:00", 23 * 60, 7 * 60},
		{" 09:30-12:15 ", 9*60 + 30, 12*60 + 15},
		{"00:00-00:00", 0, 0},
	}
	for _, c := range valid {
		q, err := ParseQuietHours(c.raw)
		if err != nil {
			t.Errorf("%q: %v", c.raw, err)
			continue
		}
		if q.StartMinute != c.start || q.EndMinute != c.end {
			t.Errorf("%q: got %d-%d, want %d-%d", c.raw, q.StartMinute, q.EndMinute, c.start, c.end)
		}
	}
	for _, raw := range []string{"", "23-07", "23:00", "24:00-07:00", "23:60-07:00", "23:00-07:00-08:00", "aa:bb-cc:dd"} {
		if _, err := ParseQuietHours(raw); err == nil {
			t.Errorf("%q: want an error", raw)
		}
	}
}

func TestQuietHoursContains(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 1, 2, h, m, 0, 0, time.Local) }
	overnight, _ := ParseQuietHours("23:00-07:00")
	sameDay, _ := ParseQuietHours("12:00-14:00")
	empty, _ := ParseQuietHours("00:00-00:00")
	cases := []struct {
		name string
		q    QuietHours
		t    time.Time
		want bool
	}{
		{"overnight, late", overnight, at(23, 0), true},
		{"overnight, after midnight", overnight, at(3, 30), true},
		{"overnight, end is exclusive", overnight, at(7, 0), false},
		{"overnight, daytime", overnight, at(15, 0), false},
		{"same day, start is inclusive", sameDay, at(12, 0), true},
		{"same day, end is exclusive", sameDay, at(14, 0), false},
		{"same day, before", sameDay, at(11, 59), false},
		{"empty window is never quiet", empty, at(0, 0), false},
	}
	for _, c := range cases {
		if got := c.q.Contains(c.t); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestQuietHoursEnds(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2026, 1, d, h, m, 0, 0, time.Local) }
	overnight, _ := ParseQuietHours("23:00-07:00")
	sameDay, _ := ParseQuietHours("12:00-14:00")
	cases := []struct {
		name string
		q    QuietHours
		t    time.Time
		want time.Time
	}{
		{"overnight, before midnight", overnight, at(2, 23, 30), at(3, 7, 0)},
		{"overnight, after midnight", overnight, at(3, 2, 0), at(3, 7, 0)},
		{"same day", sameDay, at(2, 13, 10), at(2, 14, 0)},
		{"outside the window", overnight, at(2, 15, 0), at(2, 15, 0)},
	}
	for _, c := range cases {
		if got := c.q.Ends(c.t); !got.Equal(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
