package cronx

import (
	"testing"
	"time"
)

func TestParseAndNext(t *testing.T) {
	shanghai, err := LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}

	s, err := Parse("0 9 * * 1-5")
	if err != nil {
		t.Fatalf("parse weekdays: %v", err)
	}
	fri := time.Date(2026, 12, 4, 9, 0, 0, 0, shanghai)
	got := s.Next(fri, shanghai)
	want := time.Date(2026, 12, 7, 9, 0, 0, 0, shanghai)
	if !got.Equal(want) {
		t.Fatalf("Next = %v, want %v", got, want)
	}

	sun, err := Parse("30 10 * * 7")
	if err != nil {
		t.Fatalf("parse dow 7: %v", err)
	}
	gotSun := sun.Next(fri, shanghai)
	wantSun := time.Date(2026, 12, 6, 10, 30, 0, 0, shanghai)
	if !gotSun.Equal(wantSun) {
		t.Fatalf("Next sunday = %v, want %v", gotSun, wantSun)
	}

	q, err := Parse("*/15 * * * *")
	if err != nil {
		t.Fatalf("parse step: %v", err)
	}
	gotQ := q.Next(time.Date(2026, 12, 4, 10, 14, 59, 0, shanghai), shanghai)
	wantQ := time.Date(2026, 12, 4, 10, 15, 0, 0, shanghai)
	if !gotQ.Equal(wantQ) {
		t.Fatalf("Next step = %v, want %v", gotQ, wantQ)
	}
}

func TestHalfHourAndQuarterHourTimezonesAndDST(t *testing.T) {
	// P0-3 回归：半小时偏移 Asia/Kolkata 与 45 分钟偏移 Asia/Kathmandu 绝不能死循环
	for _, tc := range []struct {
		tz   string
		expr string
		from time.Time
		h, m int
	}{
		{"Asia/Kolkata", "0 9 * * *", time.Date(2026, 12, 4, 7, 59, 0, 0, time.UTC), 9, 0},
		{"Asia/Kathmandu", "15 10 * * *", time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC), 10, 15},
		// America/Havana 2026-03-08 00:00 午夜春令时跳变
		{"America/Havana", "0 9 * * *", time.Date(2026, 3, 7, 23, 30, 0, 0, time.UTC), 9, 0},
		// America/New_York 秋令时回拨
		{"America/New_York", "30 1 * * *", time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC), 1, 30},
	} {
		loc, err := LoadLocation(tc.tz)
		if err != nil {
			t.Skipf("tz %s unavailable: %v", tc.tz, err)
		}
		s, err := Parse(tc.expr)
		if err != nil {
			t.Fatalf("parse %s: %v", tc.expr, err)
		}
		base := tc.from.In(loc)
		got := s.Next(base, loc)
		if got.IsZero() || !got.After(base) {
			t.Fatalf("%s Next(%v) = %v, want strictly after base", tc.tz, base, got)
		}
		if got.In(loc).Hour() != tc.h || got.In(loc).Minute() != tc.m {
			t.Fatalf("%s Next = %v, want %02d:%02d", tc.tz, got.In(loc), tc.h, tc.m)
		}
	}

	// 永不匹配的 2 月 31 日必须快速返回零值而非死循环
	s, err := Parse("0 9 31 2 *")
	if err != nil {
		t.Fatalf("parse Feb 31: %v", err)
	}
	if got := s.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.UTC); !got.IsZero() {
		t.Fatalf("expected zero time for Feb 31, got %v", got)
	}
}

func TestBetweenAndPresets(t *testing.T) {
	s, loc, err := Validate("hourly", "UTC")
	if err != nil {
		t.Fatalf("validate preset: %v", err)
	}
	from := time.Date(2026, 12, 4, 1, 0, 0, 0, loc)
	to := time.Date(2026, 12, 4, 4, 30, 0, 0, loc)
	slots := s.Between(from, to, loc, 10)
	if len(slots) != 4 {
		t.Fatalf("got %d slots (%v), want 4", len(slots), slots)
	}
	if !slots[0].Equal(from) || slots[3].Hour() != 4 {
		t.Fatalf("unexpected slots: %v", slots)
	}
}

func TestInvalidCron(t *testing.T) {
	for _, expr := range []string{"", "* * *", "60 * * * *", "*/0 * * * *", "10-5 * * * *", "* * * 13 *"} {
		if _, err := Parse(expr); err == nil {
			t.Errorf("expected error for %q", expr)
		}
	}
	if _, _, err := Validate("0 9 * * *", "Mars/Phobos"); err == nil {
		t.Errorf("expected invalid timezone error")
	}
}
